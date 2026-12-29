package service

import (
	"encoding/json"
	"fmt"

	"a-ui/database"
	"a-ui/database/model"
	"a-ui/util/common"
	"a-ui/util/link"
)

type OutboundNodeService struct {
}

func (s *OutboundNodeService) GetAll() ([]*model.OutboundNode, error) {
	db := database.GetDB()
	nodes := make([]*model.OutboundNode, 0)
	err := db.Model(model.OutboundNode{}).Order("id asc").Find(&nodes).Error
	if err != nil {
		return nil, err
	}
	return nodes, nil
}

// GetEnabled 按 Id 升序返回启用的节点。顺序固定是配置生成确定性的前提。
func (s *OutboundNodeService) GetEnabled() ([]*model.OutboundNode, error) {
	db := database.GetDB()
	nodes := make([]*model.OutboundNode, 0)
	err := db.Model(model.OutboundNode{}).Where("enable = ?", true).Order("id asc").Find(&nodes).Error
	if err != nil {
		return nil, err
	}
	return nodes, nil
}

func (s *OutboundNodeService) Get(id int) (*model.OutboundNode, error) {
	db := database.GetDB()
	node := &model.OutboundNode{}
	err := db.Model(model.OutboundNode{}).First(node, id).Error
	if err != nil {
		return nil, err
	}
	return node, nil
}

// allocTag 生成一个未被占用的、带 a-ui- 前缀的 tag。
//
// 不能用自增 Id 拼 tag：Tag 有唯一约束，必须在 INSERT 之前就确定，
// 而那一刻 Id 尚未分配。
//
// 注意 link.SuggestTag 只在 remark 为空时才拿 idx 兜底；remark 非空时
// 它对任何 idx 都返回同一个值，所以重名必须靠这里自己追加序号。
// 又，link.SlugRemark 的正则是 [^\p{L}\p{N}]+，会保留中文，生成的 tag
// 形如 a-ui-香港-b-节点 —— 已实测 xray 接受非 ASCII tag，无需转写。
func (s *OutboundNodeService) allocTag(remark string) (string, error) {
	db := database.GetDB()
	base := link.SuggestTag(model.OutboundTagPrefix, remark, 1)
	for idx := 1; idx < 1000; idx++ {
		candidate := base
		if idx > 1 {
			candidate = fmt.Sprintf("%s-%d", base, idx)
		}
		// 保留 tag 是注入器自己发出的，不在本表里，下面的唯一性查询看不见它们。
		if model.IsReservedTag(candidate) {
			continue
		}
		var count int64
		if err := db.Model(model.OutboundNode{}).Where("tag = ?", candidate).Count(&count).Error; err != nil {
			return "", err
		}
		if count == 0 {
			return candidate, nil
		}
	}
	return "", common.NewError("无法为该备注分配唯一 tag，请更换备注")
}

// persist 把解析好的 outbound 写库，并把 tag 强制改写成本表分配的值。
func (s *OutboundNodeService) persist(ob map[string]any, protocol, remark string) (*model.OutboundNode, error) {
	// 顺序要紧：必须先把 tag 定下来再校验。tag 正是组合冲突的核心，带着解析器
	// 给的旧 tag 去校验，完整配置校验就看不见真正会写进配置的那一个——
	// 与模板里手写出站撞名这类问题会整个漏掉。allocTag 只读不写，放前面无副作用。
	tag, err := s.allocTag(remark)
	if err != nil {
		return nil, err
	}
	ob["tag"] = tag
	link.FlattenOutbound(ob)
	if err := ValidateOutbound(ob); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(ob)
	if err != nil {
		return nil, err
	}
	node := &model.OutboundNode{
		Tag:      tag,
		Remark:   remark,
		Protocol: protocol,
		Config:   string(encoded),
		Enable:   true,
	}
	db := database.GetDB()
	if err := db.Save(node).Error; err != nil {
		return nil, err
	}
	return node, nil
}

// AddFromLink 解析分享链接并落库。
func (s *OutboundNodeService) AddFromLink(rawLink string, remark string) (*model.OutboundNode, error) {
	result, err := link.ParseLink(rawLink)
	if err != nil {
		return nil, common.NewError("解析分享链接失败:", err)
	}
	protocol, _ := result.Outbound["protocol"].(string)
	if protocol == "" {
		return nil, common.NewError("解析结果缺少 protocol 字段")
	}
	return s.persist(map[string]any(result.Outbound), protocol, remark)
}

// AddFromJSON 直接接收一段 xray outbound JSON（高级模式）。
func (s *OutboundNodeService) AddFromJSON(cfg string, remark string) (*model.OutboundNode, error) {
	var ob map[string]any
	if err := json.Unmarshal([]byte(cfg), &ob); err != nil {
		return nil, common.NewError("outbound JSON 格式错误:", err)
	}
	protocol, _ := ob["protocol"].(string)
	if protocol == "" {
		return nil, common.NewError("outbound JSON 缺少 protocol 字段")
	}
	return s.persist(ob, protocol, remark)
}

// Update 只允许改备注、启用状态和配置内容，Tag 一经分配不可变——
// 改 tag 会让所有引用它的规则悬空，而 xray 对此不报错。
func (s *OutboundNodeService) Update(node *model.OutboundNode) error {
	old, err := s.Get(node.Id)
	if err != nil {
		return err
	}
	if node.Config != "" && node.Config != old.Config {
		var ob map[string]any
		if err := json.Unmarshal([]byte(node.Config), &ob); err != nil {
			return common.NewError("outbound JSON 格式错误:", err)
		}
		// "null" 能通过 Unmarshal，却留下一个 nil map，下面那行赋值直接 panic。
		if ob == nil {
			return common.NewError("outbound JSON 不能为 null")
		}
		ob["tag"] = old.Tag
		link.FlattenOutbound(ob)
		// 编辑路径与新增路径一样要过真实 xray 校验：否则用户可以先建一个
		// 合法节点、再把它编辑成坏配置，同样会让整份配置作废、全员断网。
		// 走 Replacing 版本，把完整配置里那份旧的同 tag 出站先摘掉，
		// 否则候选对象会和它自己撞名而被误拒。
		if err := ValidateOutboundReplacing(ob, old.Tag); err != nil {
			return err
		}
		encoded, err := json.Marshal(ob)
		if err != nil {
			return err
		}
		old.Config = string(encoded)
		if p, ok := ob["protocol"].(string); ok && p != "" {
			old.Protocol = p
		}
		// 出口国家同理：换了落地服务器，旧国旗就是错的，等下一次探测重新测。
		old.ExitCountry = ""
		old.Remark = node.Remark
		old.Enable = node.Enable
		if err := database.GetDB().Save(old).Error; err != nil {
			return err
		}
		// 配置换了，上一次的探测结果就不再是对当前配置的判断了。留着它，
		// 一个刚被改错的节点会继续顶着上一次的绿灯。只改备注时不必丢弃。
		//
		// 必须在落库【之后】：一次进行中的探测收尾时会重读节点、只在配置没变时
		// 写缓存（见 Probe）。先 Forget 后落库的话，它恰好在两步之间重读到旧配置，
		// 迟到的旧结果就会在 Forget 之后写进去。
		(&ProbeService{}).Forget(old.Id)
		return nil
	}
	old.Remark = node.Remark
	old.Enable = node.Enable
	// 配置没变时不写 exit_country：从 Get 到 Save 之间可能刚好有一次探测
	// 写入了新的出口国家，整行写回会把它覆盖成 Get 那一刻的旧值。
	return database.GetDB().Omit("exit_country").Save(old).Error
}

// SetExitCountry 记录一次成功探测测到的出口国家。带 tag 条件：探测期间
// 节点可能被删掉、id 又被新节点复用（SQLite 会复用自增 id），不能把旧节点
// 的结果写到新节点头上。
//
// 同样带 config 条件（被测的那份配置）：探测期间节点可能被编辑，Update 已经把
// 出口国家清空，换了落地服务器的节点不能被写回旧配置测出的国旗。
func (s *OutboundNodeService) SetExitCountry(id int, tag string, config string, country string) error {
	return database.GetDB().Model(&model.OutboundNode{}).
		Where("id = ? AND tag = ? AND config = ?", id, tag, config).
		Update("exit_country", country).Error
}

func (s *OutboundNodeService) Del(id int) error {
	ruleService := RoutingRuleService{}
	if err := ruleService.CheckOutboundRefs(id); err != nil {
		return err
	}
	db := database.GetDB()
	if err := db.Delete(model.OutboundNode{}, id).Error; err != nil {
		return err
	}
	// 连带丢弃探测结果。SQLite 会复用自增 id，残留条目会占着内存直到过期，
	// 而缓存里那份 tag 校验只在「新节点恰好拿到同一个 id」时才用得上。
	(&ProbeService{}).Forget(id)
	return nil
}
