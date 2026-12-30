package service

import (
	"testing"
	"time"

	"a-ui/database"
	"a-ui/database/model"
)

func TestDisabledReasonOf(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, loc)
	at := func(y int, m time.Month, d, h int) int64 { return time.Date(y, m, d, h, 0, 0, 0, loc).UnixMilli() }
	cases := []struct {
		name        string
		in          model.Inbound
		wantReason  string
		wantRestore int64
	}{
		{"已到期优先", model.Inbound{ExpiryTime: at(2026, 11, 1, 0), DisabledByTraffic: true, TrafficResetMode: model.TrafficResetMonthly},
			disabledReasonExpired, 0},
		{"手动停用", model.Inbound{ExpiryTime: at(2026, 12, 1, 0)}, disabledReasonManual, 0},
		{"超额·每月 1 号恢复", model.Inbound{DisabledByTraffic: true, TrafficResetMode: model.TrafficResetMonthly},
			disabledReasonTraffic, at(2026, 12, 1, 0)},
		{"超额·订阅周期恢复", model.Inbound{DisabledByTraffic: true, TrafficResetMode: model.TrafficResetBillCycle, ExpiryTime: at(2026, 12, 24, 20)},
			disabledReasonTraffic, at(2026, 11, 24, 20)},
		// 最后一次与到期重合：最后一个周期里用完就等续期。
		{"超额·最后一个周期", model.Inbound{DisabledByTraffic: true, TrafficResetMode: model.TrafficResetBillCycle, ExpiryTime: at(2026, 11, 24, 20)},
			disabledReasonTraffic, 0},
		// 今天已经清过（旧版本固定在 00:00），今天 20:00 不会再清，下一次在下个月。
		{"超额·今天已清过", model.Inbound{DisabledByTraffic: true, TrafficResetMode: model.TrafficResetBillCycle, ExpiryTime: at(2027, 1, 5, 20), LastResetAt: at(2026, 11, 5, 0)},
			disabledReasonTraffic, at(2026, 12, 5, 20)},
		{"超额·没开重置", model.Inbound{DisabledByTraffic: true}, disabledReasonTraffic, 0},
		// 每月 1 号重置，但 11-20 就到期：重置任务不会拉回已到期的。
		{"超额·重置前已到期", model.Inbound{DisabledByTraffic: true, TrafficResetMode: model.TrafficResetMonthly, ExpiryTime: at(2026, 11, 20, 0)},
			disabledReasonTraffic, 0},
	}
	for _, c := range cases {
		reason, restore := disabledReasonOf(&c.in, now, loc)
		if reason != c.wantReason || restore != c.wantRestore {
			t.Errorf("%s：得到 (%s, %d)，期望 (%s, %d)", c.name, reason, restore, c.wantReason, c.wantRestore)
		}
	}
}

func TestNextResetInstantForRollsOverYearAndClamps(t *testing.T) {
	loc := time.UTC
	if got := nextResetInstantFor(time.Date(2026, 12, 20, 0, 0, 0, 0, loc), resetSchedule{day: 1}, loc); got != time.Date(2027, 1, 1, 0, 0, 0, 0, loc).UnixMilli() {
		t.Errorf("跨年：%v", time.UnixMilli(got).UTC())
	}
	// 31 号的周期在二月钳到月末。
	if got := nextResetInstantFor(time.Date(2027, 2, 1, 0, 0, 0, 0, loc), resetSchedule{day: 31}, loc); got != time.Date(2027, 2, 28, 0, 0, 0, 0, loc).UnixMilli() {
		t.Errorf("钳制：%v", time.UnixMilli(got).UTC())
	}
	// 恰好是重置时刻那一刻：已经发生过，下一次在下个月。
	if got := nextResetInstantFor(time.Date(2026, 11, 1, 0, 0, 0, 0, loc), resetSchedule{day: 1}, loc); got != time.Date(2026, 12, 1, 0, 0, 0, 0, loc).UnixMilli() {
		t.Errorf("当刻：%v", time.UnixMilli(got).UTC())
	}
}

// 列表上的地区拦截提醒：只统计配了地区限制、来源在允许集外、确实进了黑洞的连接。
func TestInboundAttentionGeoBlocked(t *testing.T) {
	setupAccessLogDB(t)
	setAccessLog(t, true)
	regions := writeTestGeoDat(t, []string{"198.51.100.0/24"})
	limited := mkInbound(t, 50031)
	if err := database.GetDB().Model(limited).Update("regions", regions).Error; err != nil {
		t.Fatal(err)
	}
	open := mkInbound(t, 50032)
	now := time.Now()
	add := func(inboundId int, src, route string, ago time.Duration, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if err := database.GetAccessLogDB().Create(&model.AccessLog{Time: now.Add(-ago).UnixMilli(), InboundId: inboundId,
				SourceIP: src, Target: "api.openai.com:443", Route: route, Accepted: true}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	add(limited.Id, "203.0.113.81", model.BlockOutboundTag, time.Hour, 3)
	add(limited.Id, "203.0.113.93", model.BlockOutboundTag, 2*time.Hour, 5)
	add(limited.Id, "198.51.100.77", model.BlockOutboundTag, time.Hour, 4)   // 允许集内：分流规则封的
	add(limited.Id, "203.0.113.81", model.BlockOutboundTag, 30*time.Hour, 9) // 窗口外
	add(open.Id, "203.0.113.81", model.BlockOutboundTag, time.Hour, 2)       // 没配地区限制

	got, err := (&InboundAttentionService{}).Summary(now)
	if err != nil {
		t.Fatal(err)
	}
	g := got[limited.Id]
	if g == nil || g.GeoBlocked == nil {
		t.Fatalf("应有地区拦截统计：%+v", got)
	}
	if g.GeoBlocked.Count != 8 || len(g.GeoBlocked.IPs) != 2 || g.GeoBlocked.IPs[0].IP != "203.0.113.93" {
		t.Errorf("GeoBlocked = %+v，期望共 8 次、2 个来源、按次数降序", g.GeoBlocked)
	}
	if a := got[open.Id]; a != nil && a.GeoBlocked != nil {
		t.Errorf("没配地区限制的入站不应有地区拦截：%+v", a.GeoBlocked)
	}
	if g.DisabledReason != "" {
		t.Errorf("启用中的入站不应有停用原因：%q", g.DisabledReason)
	}
}

func TestInboundAttentionExpiresSoonAndDisabled(t *testing.T) {
	setupAccessLogDB(t)
	now := time.Now()
	soon := mkInbound(t, 50041)
	later := mkInbound(t, 50042)
	off := mkInbound(t, 50043)
	db := database.GetDB()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.Model(soon).Update("expiry_time", now.Add(3*24*time.Hour).UnixMilli()).Error)
	must(db.Model(later).Update("expiry_time", now.Add(15*24*time.Hour).UnixMilli()).Error)
	must(db.Model(off).Updates(map[string]any{"enable": false, "expiry_time": now.Add(3 * 24 * time.Hour).UnixMilli()}).Error)

	got, err := (&InboundAttentionService{}).Summary(now)
	if err != nil {
		t.Fatal(err)
	}
	if a := got[soon.Id]; a == nil || !a.ExpiresSoon {
		t.Errorf("3 天后到期应提醒：%+v", a)
	}
	if a := got[later.Id]; a != nil {
		t.Errorf("15 天后到期不提醒：%+v", a)
	}
	if a := got[off.Id]; a == nil || a.ExpiresSoon || a.DisabledReason != disabledReasonManual {
		t.Errorf("停用入站只给停用原因、不提醒到期：%+v", a)
	}
}

func TestClassifyBlocked(t *testing.T) {
	const mb = 1 << 20
	home := newCIDRSet([]string{"192.0.2.0/24"})
	hour := int64(1_800_000_000 / 3600 * 3600)
	lastAt := (hour + 1800) * 1000 // 这一小时的中间，毫秒
	row := func(ip string, h int64, bytes int64) model.InboundIPHour {
		return model.InboundIPHour{IP: ip, HourStart: h, ActiveBytes: bytes}
	}
	cases := []struct {
		name string
		rows []model.InboundIPHour
		want string
	}{
		{"同小时家里有实质流量", []model.InboundIPHour{row("192.0.2.9", hour, 2 * mb)}, geoBlockedCoexist},
		{"家里流量不足 1MB", []model.InboundIPHour{row("192.0.2.9", hour, 500 << 10)}, geoBlockedTravel},
		{"前一小时家里在用", []model.InboundIPHour{row("192.0.2.9", hour-3600, 2 * mb)}, geoBlockedCoexist},
		{"两小时前家里在用", []model.InboundIPHour{row("192.0.2.9", hour-7200, 2 * mb)}, geoBlockedTravel},
		{"只有外地来源", []model.InboundIPHour{row("198.51.100.1", hour, 9 * mb)}, geoBlockedTravel},
	}
	for _, c := range cases {
		if got := classifyBlocked(lastAt, c.rows, home); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// 附属部分读不出来（这里删表模拟库出错）时，其余部分照常给出：到期提醒、停用原因和
// 侧栏提醒点，不能因为自动设置、通行证或地区拦截某一块的故障一起消失。
func TestInboundAttentionDegradesWhenOptionalPartsFail(t *testing.T) {
	setupAccessLogDB(t)
	now := time.Now()
	soon := mkInbound(t, 50044)
	mkRegionInbound(t, 50045, true, []string{"江苏省"})
	db := database.GetDB()
	if err := db.Model(soon).Update("expiry_time", now.Add(3*24*time.Hour).UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&SettingService{}).SetAccessLogEnable(true); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"inbound_auto_regions", "inbound_region_passes"} {
		if err := db.Exec("DROP TABLE " + table).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := database.GetAccessLogDB().Exec("DROP TABLE access_logs").Error; err != nil {
		t.Fatal(err)
	}
	got, err := (&InboundAttentionService{}).Summary(now)
	if err != nil {
		t.Fatalf("附属部分读不出来时不该整体失败: %v", err)
	}
	if a := got[soon.Id]; a == nil || !a.ExpiresSoon {
		t.Errorf("到期提醒应照常给出: %+v", a)
	}
}
