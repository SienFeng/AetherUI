package link

import (
	"maps"
	"strings"
)

// FlattenOutbound 把出站 settings 里的旧式嵌套写法（vmess / vless 的 vnext，
// trojan / shadowsocks / socks / http 的 servers）原地改成扁平写法。
//
// xray v26.12.22 删掉了嵌套写法，见到这两个键就拒绝整份配置；扁平写法从
// v25.10.15 起六种协议都支持。
//
// 只转换单服务器的形状：恰好一个服务器，vmess / vless 恰好一个用户，其余
// 至多一个用户。别的一律原样保留，由 xray 自己报错——在这里挑第一项会静默
// 丢掉其余服务器。settings 里的其他键（如 http 的 headers）不动。
//
// 不等价的情形：socks / http 的 users 里用户名为空的项。扁平写法只在用户名非空时
// 才发送凭据，新核心已没有能表达它的写法。
func FlattenOutbound(ob map[string]any) {
	var key string
	needUser := false
	protocol, _ := ob["protocol"].(string)
	// xray 自己也按小写匹配协议名。
	switch strings.ToLower(protocol) {
	case "vmess", "vless":
		key, needUser = "vnext", true
	case "trojan", "shadowsocks", "socks", "http":
		key = "servers"
	default:
		return
	}
	if !foldKey(ob, "settings") {
		return
	}
	settings, _ := ob["settings"].(map[string]any)
	if !foldKey(settings, key) || !foldKey(settings, "address") {
		return
	}
	legacy, ok := settings[key]
	if !ok {
		return
	}
	// 两种写法并存时，仍支持嵌套写法的核心也只认扁平字段。
	if settings["address"] != nil {
		delete(settings, key)
		return
	}

	servers, _ := legacy.([]any)
	if len(servers) != 1 {
		return
	}
	server, _ := servers[0].(map[string]any)
	if server == nil || !foldKey(server, "users") {
		return
	}
	var user map[string]any
	if raw, exists := server["users"]; exists && raw != nil {
		users, isList := raw.([]any)
		if !isList || len(users) > 1 {
			return
		}
		if len(users) == 1 {
			if user, _ = users[0].(map[string]any); user == nil {
				return
			}
		}
	}
	if needUser && user == nil {
		return
	}

	delete(settings, key)
	maps.Copy(settings, server)
	delete(settings, "users")
	maps.Copy(settings, user)
}

// foldKey 把 m 里与 name 只差大小写的键改名成 name：xray 用 encoding/json 解析，
// 键名不分大小写。同一个键有多种写法时哪个生效取决于书写顺序，解码成 map 后已无从
// 判断，返回 false 且不改动。
func foldKey(m map[string]any, name string) bool {
	found := ""
	for k := range m {
		if !strings.EqualFold(k, name) {
			continue
		}
		if found != "" {
			return false
		}
		found = k
	}
	if found != "" && found != name {
		m[name] = m[found]
		delete(m, found)
	}
	return true
}
