package service

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"a-ui/database"
	"a-ui/database/model"
)

// xray v26.12.22 删除了出站的 settings.vnext / settings.servers，见到就拒绝整份配置。
// 这里只断言形状、不靠核心报错：更老的核心两种写法都收，拿它跑不出区别。

const (
	legacyVmessNode = `{"protocol":"vmess","settings":{"vnext":[{"address":"192.0.2.1","port":443,` +
		`"users":[{"id":"11111111-1111-4111-8111-111111111111","security":"auto"}]}]}}`
	legacySocksNode     = `{"protocol":"socks","settings":{"servers":[{"address":"192.0.2.2","port":1080,"users":[{"user":"a","pass":"b"}]}]}}`
	legacySocksOpenNode = `{"protocol":"socks","settings":{"servers":[{"address":"192.0.2.3","port":1080}]}}`
)

func assertFlatOutbound(t *testing.T, ob map[string]any, want map[string]any) {
	t.Helper()
	st, ok := ob["settings"].(map[string]any)
	if !ok {
		t.Fatalf("settings missing: %v", ob)
	}
	for _, k := range []string{"vnext", "servers", "users"} {
		if _, ok := st[k]; ok {
			t.Errorf("legacy key %q present: %v", k, st)
		}
	}
	for k, v := range want {
		if st[k] != v {
			t.Errorf("settings[%q] = %v, want %v", k, st[k], v)
		}
	}
}

func assertFlatConfig(t *testing.T, config string, want map[string]any) {
	t.Helper()
	var ob map[string]any
	if err := json.Unmarshal([]byte(config), &ob); err != nil {
		t.Fatal(err)
	}
	assertFlatOutbound(t, ob, want)
}

// 存量节点不迁移数据库，在生成配置时转换。
func TestGetXrayConfigFlattensStoredLegacyOutbounds(t *testing.T) {
	setupDB(t)
	want := map[string]map[string]any{
		"a-ui-vm": {"address": "192.0.2.1", "port": float64(443),
			"id": "11111111-1111-4111-8111-111111111111", "security": "auto"},
		"a-ui-socks": {"address": "192.0.2.2", "port": float64(1080), "user": "a", "pass": "b"},
		"a-ui-open":  {"address": "192.0.2.3", "port": float64(1080)},
	}
	for _, n := range []model.OutboundNode{
		{Tag: "a-ui-vm", Remark: "vm", Protocol: "vmess", Enable: true, Config: legacyVmessNode},
		{Tag: "a-ui-socks", Remark: "socks", Protocol: "socks", Enable: true, Config: legacySocksNode},
		{Tag: "a-ui-open", Remark: "open", Protocol: "socks", Enable: true, Config: legacySocksOpenNode},
	} {
		if err := database.GetDB().Save(&n).Error; err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, ob := range decodeOutbounds(t, cfg) {
		tag, _ := ob["tag"].(string)
		if w, ok := want[tag]; ok {
			found++
			assertFlatOutbound(t, ob, w)
		}
	}
	if found != len(want) {
		t.Fatalf("found %d nodes in config, want %d", found, len(want))
	}

	// 生成必须逐字节确定，否则每一轮比较都会判成「配置变了」而重启核心。
	again, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cfg.OutboundConfigs, again.OutboundConfigs) {
		t.Error("outbounds differ between two generations")
	}
}

// 模板里手写的旧写法出站也要转换：热应用能把它加进运行中的新核心，直到下一次
// 整进程重启才会被拒绝，那时全员断网。
func TestGetXrayConfigFlattensTemplateLegacyOutbounds(t *testing.T) {
	setupDB(t)
	template := `{"outbounds":[{"tag":"mine","protocol":"socks","settings":{"servers":[{"address":"192.0.2.2","port":1080}]}},` +
		`{"tag":"second","protocol":"socks","settings":{"servers":[{"address":"192.0.2.3","port":1080}]}}]}`
	if err := (&SettingService{}).setString("xrayTemplateConfig", template); err != nil {
		t.Fatal(err)
	}
	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	obs := decodeOutbounds(t, cfg)
	first := obs[0]
	if first["tag"] != "mine" {
		t.Fatalf("template outbound must stay first, got %v", first)
	}
	assertFlatOutbound(t, first, map[string]any{"address": "192.0.2.2", "port": float64(1080)})
	assertFlatOutbound(t, obs[1], map[string]any{"address": "192.0.2.3", "port": float64(1080)})
}

func TestProbeConfigFlattensLegacyOutbound(t *testing.T) {
	var ob map[string]any
	if err := json.Unmarshal([]byte(legacyVmessNode), &ob); err != nil {
		t.Fatal(err)
	}
	path, err := writeProbeConfig(ob, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	assertFlatOutbound(t, cfg.Outbounds[0], map[string]any{"address": "192.0.2.1"})
}

func TestSavingLegacyOutboundJSONStoresFlat(t *testing.T) {
	setupDB(t)
	s := OutboundNodeService{}
	node, err := s.AddFromJSON(legacySocksNode, "hk")
	if err != nil {
		t.Fatal(err)
	}
	assertFlatConfig(t, node.Config, map[string]any{"address": "192.0.2.2", "user": "a", "pass": "b"})

	if err := s.Update(&model.OutboundNode{
		Id: node.Id, Remark: "hk", Enable: true, Config: legacySocksOpenNode,
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := s.Get(node.Id)
	if err != nil {
		t.Fatal(err)
	}
	assertFlatConfig(t, reloaded.Config, map[string]any{"address": "192.0.2.3"})
}

// 升级前导出的文件里是旧写法，换核心之后仍要能导入。
func TestImportFlattensLegacyOutbound(t *testing.T) {
	setupDB(t)
	report := &ImportReport{}
	(&RoutingPortableService{}).importOutbounds([]PortableOutbound{{
		Tag: "a-ui-hk", Remark: "hk", Protocol: "vmess", Enable: true, Config: legacyVmessNode,
	}}, report)
	if report.Outbounds.Created != 1 {
		t.Fatalf("report = %+v", report)
	}
	node := &model.OutboundNode{}
	if err := database.GetDB().Where("tag = ?", "a-ui-hk").First(node).Error; err != nil {
		t.Fatal(err)
	}
	assertFlatConfig(t, node.Config, map[string]any{"address": "192.0.2.1", "security": "auto"})
}
