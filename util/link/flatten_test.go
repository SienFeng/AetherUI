package link

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"
)

func decodeOutbound(t *testing.T, raw string) map[string]any {
	t.Helper()
	var ob map[string]any
	if err := json.Unmarshal([]byte(raw), &ob); err != nil {
		t.Fatalf("bad fixture: %v", err)
	}
	return ob
}

func TestFlattenOutbound(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{
			"vmess",
			`{"protocol":"vmess","tag":"x","settings":{"vnext":[{"address":"192.0.2.1","port":443,"users":[{"id":"u","security":"auto","level":1}]}]},"streamSettings":{"network":"ws"}}`,
			`{"protocol":"vmess","tag":"x","settings":{"address":"192.0.2.1","port":443,"id":"u","security":"auto","level":1},"streamSettings":{"network":"ws"}}`,
		},
		{
			"vless",
			`{"protocol":"vless","settings":{"vnext":[{"address":"192.0.2.1","port":443,"users":[{"id":"u","flow":"f","encryption":"none"}]}]}}`,
			`{"protocol":"vless","settings":{"address":"192.0.2.1","port":443,"id":"u","flow":"f","encryption":"none"}}`,
		},
		{
			"trojan",
			`{"protocol":"trojan","settings":{"servers":[{"address":"192.0.2.1","port":443,"password":"p"}]}}`,
			`{"protocol":"trojan","settings":{"address":"192.0.2.1","port":443,"password":"p"}}`,
		},
		{
			"shadowsocks",
			`{"protocol":"shadowsocks","settings":{"servers":[{"address":"192.0.2.1","port":443,"password":"p","method":"m"}]}}`,
			`{"protocol":"shadowsocks","settings":{"address":"192.0.2.1","port":443,"password":"p","method":"m"}}`,
		},
		{
			"socks 带凭据",
			`{"protocol":"socks","settings":{"servers":[{"address":"192.0.2.1","port":1080,"users":[{"user":"a","pass":"b"}]}]}}`,
			`{"protocol":"socks","settings":{"address":"192.0.2.1","port":1080,"user":"a","pass":"b"}}`,
		},
		{
			"socks 无凭据",
			`{"protocol":"socks","settings":{"servers":[{"address":"192.0.2.1","port":1080}]}}`,
			`{"protocol":"socks","settings":{"address":"192.0.2.1","port":1080}}`,
		},
		{
			"http 保留 headers",
			`{"protocol":"http","settings":{"headers":{"X-A":"1"},"servers":[{"address":"192.0.2.1","port":80,"users":[]}]}}`,
			`{"protocol":"http","settings":{"headers":{"X-A":"1"},"address":"192.0.2.1","port":80}}`,
		},
		{
			// xray 按小写匹配协议名，大写写法同样有效，也同样会被新核心拒绝。
			"协议名大写",
			`{"protocol":"SOCKS","settings":{"servers":[{"address":"192.0.2.1","port":1080}]}}`,
			`{"protocol":"SOCKS","settings":{"address":"192.0.2.1","port":1080}}`,
		},
		{
			// encoding/json 匹配键名不分大小写，这些写法对 xray 同样有效。
			"键名大小写混用",
			`{"protocol":"socks","Settings":{"Servers":[{"address":"192.0.2.1","port":1080,"Users":[{"user":"a","pass":"b"}]}]}}`,
			`{"protocol":"socks","settings":{"address":"192.0.2.1","port":1080,"user":"a","pass":"b"}}`,
		},
		{
			"vNext 大小写",
			`{"protocol":"vmess","settings":{"vNext":[{"address":"192.0.2.1","port":443,"users":[{"id":"u"}]}]}}`,
			`{"protocol":"vmess","settings":{"address":"192.0.2.1","port":443,"id":"u"}}`,
		},
		{
			"Address 与旧写法并存",
			`{"protocol":"socks","settings":{"Address":"192.0.2.9","port":9,"servers":[{"address":"192.0.2.1","port":1080}]}}`,
			`{"protocol":"socks","settings":{"address":"192.0.2.9","port":9}}`,
		},
		{
			// 旧核心在两种写法并存时只看扁平字段，转换不能让旧字段反过来覆盖它。
			"两种写法并存时以扁平为准",
			`{"protocol":"socks","settings":{"address":"192.0.2.9","port":9,"servers":[{"address":"192.0.2.1","port":1080}]}}`,
			`{"protocol":"socks","settings":{"address":"192.0.2.9","port":9}}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := decodeOutbound(t, c.in)
			want := decodeOutbound(t, c.want)
			FlattenOutbound(got)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got  %v\nwant %v", got, want)
			}
			FlattenOutbound(got)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("not idempotent: %v", got)
			}
		})
	}
}

// 无法等价转换的一律原样留给 xray 判定：擅自取第一项会静默丢掉管理员配置的其余服务器。
func TestFlattenOutboundLeavesOtherShapesAlone(t *testing.T) {
	for _, raw := range []string{
		`{"protocol":"socks","settings":{"servers":[{"address":"192.0.2.1","port":1},{"address":"192.0.2.2","port":2}]}}`,
		`{"protocol":"socks","settings":{"servers":[{"address":"192.0.2.1","port":1,"users":[{"user":"a"},{"user":"b"}]}]}}`,
		`{"protocol":"vmess","settings":{"vnext":[{"address":"192.0.2.1","port":1,"users":[]}]}}`,
		`{"protocol":"vmess","settings":{"vnext":[{"address":"192.0.2.1","port":1,"users":["bad"]}]}}`,
		`{"protocol":"socks","settings":{"servers":[]}}`,
		`{"protocol":"socks","settings":{"servers":[{"address":"192.0.2.1"}],"Servers":[{"address":"192.0.2.2"}]}}`,
		`{"protocol":"socks","settings":{"servers":["bad"]}}`,
		`{"protocol":"socks","settings":{"servers":"bad"}}`,
		`{"protocol":"wireguard","settings":{"address":["10.0.0.2/32"],"peers":[{"endpoint":"192.0.2.1:1"}]}}`,
		`{"protocol":"freedom","settings":{"servers":[{"address":"192.0.2.1"}]}}`,
		`{"protocol":"socks","settings":null}`,
		`{"protocol":"socks"}`,
		`{"settings":{"servers":[{"address":"192.0.2.1"}]}}`,
		`null`,
	} {
		got, want := decodeOutbound(t, raw), decodeOutbound(t, raw)
		FlattenOutbound(got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s\nchanged to %v", raw, got)
		}
	}
}

// xray v26.12.22 见到 settings.vnext / settings.servers 就拒绝整份配置。
func TestParseLinkEmitsFlatSettings(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	links := map[string]string{
		"vmess":     "vmess://" + b64([]byte(`{"add":"example.com","port":"443","id":"11111111-1111-4111-8111-111111111111","net":"tcp","ps":"n"}`)),
		"trojan":    "trojan://pw@example.com:443#n",
		"ss":        "ss://" + b64([]byte("aes-256-gcm:pw")) + "@example.com:443#n",
		"ss legacy": "ss://" + b64([]byte("aes-256-gcm:pw@example.com:443")) + "#n",
		"socks":     "socks://" + b64([]byte("a:b")) + "@example.com:443#n",
	}
	for name, l := range links {
		t.Run(name, func(t *testing.T) {
			res, err := ParseLink(l)
			if err != nil {
				t.Fatal(err)
			}
			st := res.Outbound["settings"].(map[string]any)
			for _, k := range []string{"vnext", "servers", "users"} {
				if _, ok := st[k]; ok {
					t.Errorf("legacy key %q present: %v", k, st)
				}
			}
			if st["address"] != "example.com" || st["port"] != 443 {
				t.Errorf("address/port = %v/%v", st["address"], st["port"])
			}
			if name == "vmess" && (st["id"] != "11111111-1111-4111-8111-111111111111" || st["security"] != "auto") {
				t.Errorf("vmess credentials = %v", st)
			}
		})
	}
}
