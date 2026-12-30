package service

import (
	"slices"
	"testing"
	"time"

	"a-ui/database"
	"a-ui/database/model"
)

// 按订阅周期重置 + 续期：买几个月就给几份流量，不多不少。

const cyclePort = 10071

// billCycleInbound 落一条按订阅周期重置、用了一部分流量的入站。
func billCycleInbound(t *testing.T, expiry, lastReset time.Time, mutate func(*model.Inbound)) *model.Inbound {
	t.Helper()
	return makeInboundFor(t, cyclePort, func(in *model.Inbound) {
		in.TrafficResetMode = model.TrafficResetBillCycle
		in.ExpiryTime = expiry.UnixMilli()
		in.LastResetAt = lastReset.UnixMilli()
		in.Settings = vlessSettings()
		in.Total, in.Up, in.Down = 1000, 100, 200
		if mutate != nil {
			mutate(in)
		}
	})
}

func renewAt(t *testing.T, id int, term RenewTerm, now time.Time) *model.Inbound {
	t.Helper()
	if err := (&InboundService{}).RenewInbound(id, term, now); err != nil {
		t.Fatalf("RenewInbound: %v", err)
	}
	return reloadInbound(t, id)
}

// resetsUntilExpiry 从 from 起每半小时跑一次重置任务直到到期，返回发生清零的时刻。
func resetsUntilExpiry(t *testing.T, id int, from time.Time, loc *time.Location) []string {
	t.Helper()
	var out []string
	expiry := time.UnixMilli(reloadInbound(t, id).ExpiryTime)
	for now := from; now.Before(expiry); now = now.Add(30 * time.Minute) {
		n, _, err := (&InboundService{}).ResetDueTraffic(now, loc)
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			out = append(out, now.In(loc).Format("01-02 15:04"))
		}
	}
	return out
}

// 4 月 10 日 15:30 付款、一次续 3 个月：付款时一份，5/10、6/10 的 15:30 各一份，7/10 15:30 到期。
func TestRenewThreeMonthsGivesThreeQuotas(t *testing.T) {
	setupDB(t)
	loc := panelLoc(t)
	paid := time.Date(2026, 4, 10, 15, 30, 0, 0, loc)
	in := billCycleInbound(t, paid.Add(-time.Hour), time.Date(2026, 3, 10, 15, 30, 0, 0, loc), nil)

	got := renewAt(t, in.Id, RenewTerm{Months: 3}, paid)
	if want := time.Date(2026, 7, 10, 15, 30, 0, 0, loc); got.ExpiryTime != want.UnixMilli() {
		t.Errorf("到期 = %v, want %v", time.UnixMilli(got.ExpiryTime).In(loc), want)
	}
	if got.Up != 0 || got.Down != 0 {
		t.Errorf("到期后续费没有清零: %d/%d", got.Up, got.Down)
	}
	resets := resetsUntilExpiry(t, in.Id, paid, loc)
	if want := []string{"05-10 15:30", "06-10 15:30"}; !slices.Equal(resets, want) {
		t.Errorf("重置时刻 = %v, want %v", resets, want)
	}
	// 与到期重合的那一次不给。
	n, _, err := (&InboundService{}).ResetDueTraffic(time.Date(2026, 7, 10, 15, 31, 0, 0, loc), loc)
	if err != nil || n != 0 {
		t.Errorf("到期那一刻又清零了 %d 次, err=%v", n, err)
	}
}

// 一年里任何一天、到期后 / 提前 5 天 / 到期当天续，新买 N 个月都恰好多出 N 次清零（含续期当场那次）。
func TestRenewMonthsAlwaysGivesExactQuotas(t *testing.T) {
	setupDB(t)
	loc := panelLoc(t)
	cases := []struct {
		name   string
		expiry func(now time.Time) time.Time
	}{
		{"到期后", func(now time.Time) time.Time { return now.Add(-time.Hour) }},
		{"到期当天", func(now time.Time) time.Time { return now.Add(time.Hour) }},
		{"提前5天", func(now time.Time) time.Time { return now.AddDate(0, 0, 5) }},
	}
	for _, tc := range cases {
		for _, months := range []int{1, 3} {
			for d := 0; d < 365; d++ {
				now := time.Date(2026, 1, 1, 20, 0, 0, 0, loc).AddDate(0, 0, d)
				expiry := tc.expiry(now)
				in := model.Inbound{TrafficResetMode: model.TrafficResetBillCycle, ExpiryTime: expiry.UnixMilli()}
				in.LastResetAt, _ = dueResetInstant(&in, now, loc)
				plan := planRenewal(&in, RenewTerm{Months: months}, now.UnixMilli(), loc)
				count := 0
				if plan.zero {
					count++
				}
				in.ExpiryTime, in.LastResetAt = plan.expiry, plan.lastResetAt
				for at := now; at.UnixMilli() < plan.expiry; at = at.Add(4 * time.Hour) {
					if instant, ok := dueResetInstant(&in, at, loc); ok && !resetDone(in.LastResetAt, instant, loc) {
						in.LastResetAt = instant
						count++
					}
				}
				if count != months {
					t.Errorf("%s %s 续 %d 个月：给了 %d 份流量", now.Format("01-02"), tc.name, months, count)
				}
			}
		}
	}
}

// 提前续费：保留当前用量，等原来的重置日再清，不当场多给一份。
func TestEarlyRenewKeepsUsageUntilResetDay(t *testing.T) {
	setupDB(t)
	loc := panelLoc(t)
	now := time.Date(2026, 4, 5, 20, 0, 0, 0, loc)
	in := billCycleInbound(t, time.Date(2026, 4, 10, 15, 30, 0, 0, loc), time.Date(2026, 3, 10, 15, 30, 0, 0, loc), nil)

	got := renewAt(t, in.Id, RenewTerm{Months: 1}, now)
	if got.Up != 100 || got.Down != 200 || !got.Enable {
		t.Errorf("提前续费应保留用量并保持启用: up/down=%d/%d enable=%v", got.Up, got.Down, got.Enable)
	}
	if resets := resetsUntilExpiry(t, in.Id, now, loc); !slices.Equal(resets, []string{"04-10 15:30"}) {
		t.Errorf("重置时刻 = %v, want 只有 04-10 15:30", resets)
	}
}

// 流量已用完、被停用的入站提前续费：不能只启用不清零（30 秒后又被停），保持停用并在重置日自动恢复。
func TestEarlyRenewOfExhaustedInboundRecoversOnResetDay(t *testing.T) {
	setupDB(t)
	loc := panelLoc(t)
	now := time.Date(2026, 4, 5, 20, 0, 0, 0, loc)
	in := billCycleInbound(t, time.Date(2026, 4, 10, 15, 30, 0, 0, loc), time.Date(2026, 3, 10, 15, 30, 0, 0, loc),
		func(in *model.Inbound) { in.Up, in.Down, in.DisabledByTraffic = 600, 400, true })
	if err := database.GetDB().Model(in).UpdateColumn("enable", false).Error; err != nil {
		t.Fatal(err)
	}

	got := renewAt(t, in.Id, RenewTerm{Months: 1}, now)
	if got.Enable || !got.DisabledByTraffic {
		t.Fatalf("用量未清零时不该启用: enable=%v disabledByTraffic=%v", got.Enable, got.DisabledByTraffic)
	}
	if reason, at := disabledReasonOf(got, now, loc); reason != disabledReasonTraffic ||
		at != time.Date(2026, 4, 10, 15, 30, 0, 0, loc).UnixMilli() {
		t.Errorf("恢复时刻 = %s %v, want 4 月 10 日 15:30", reason, time.UnixMilli(at).In(loc))
	}
	if _, _, err := (&InboundService{}).ResetDueTraffic(time.Date(2026, 4, 10, 15, 31, 0, 0, loc), loc); err != nil {
		t.Fatal(err)
	}
	if got := reloadInbound(t, in.Id); !got.Enable || got.Up != 0 {
		t.Errorf("重置日没有恢复: enable=%v up=%d", got.Enable, got.Up)
	}
}

// 其余模式的续期照旧当场清零：不重置模式下，续期是唯一的清零时机。
func TestEarlyRenewStillZeroesInOtherModes(t *testing.T) {
	setupDB(t)
	loc := panelLoc(t)
	now := time.Date(2026, 4, 5, 20, 0, 0, 0, loc)
	for i, mode := range []int{model.TrafficResetOff, model.TrafficResetMonthly} {
		in := makeInboundFor(t, cyclePort+1+i, func(in *model.Inbound) {
			in.TrafficResetMode, in.ExpiryTime = mode, now.AddDate(0, 0, 5).UnixMilli()
			in.Up, in.Down = 100, 200
		})
		if got := renewAt(t, in.Id, RenewTerm{Months: 1}, now); got.Up != 0 || got.Down != 0 {
			t.Errorf("模式 %d：续期没有清零 %d/%d", mode, got.Up, got.Down)
		}
	}
}

func TestAddMonthsClampsAndKeepsClock(t *testing.T) {
	loc := mustLoad(t, "Asia/Shanghai")
	at := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 15, 30, 5, 0, loc) }
	for _, tc := range []struct {
		from time.Time
		n    int
		want time.Time
	}{
		{at(2026, 4, 10), 3, at(2026, 7, 10)},
		{at(2026, 1, 31), 1, at(2026, 2, 28)},
		{at(2027, 11, 30), 3, at(2028, 2, 29)},
		{at(2026, 12, 31), 12, at(2027, 12, 31)},
	} {
		if got := addMonths(tc.from, tc.n); !got.Equal(tc.want) {
			t.Errorf("%v + %d 个月 = %v, want %v", tc.from, tc.n, got, tc.want)
		}
	}
}

// 升级：旧版本今天 00:00 已经清过，新版本的重置时刻是今天 15:30，不能再清一次；下个月照常。
func TestUpgradeFromMidnightResetDoesNotResetTwice(t *testing.T) {
	setupDB(t)
	loc := panelLoc(t)
	in := billCycleInbound(t, time.Date(2026, 7, 10, 15, 30, 0, 0, loc), time.Date(2026, 5, 10, 0, 0, 0, 0, loc), nil)
	from := time.Date(2026, 5, 10, 9, 0, 0, 0, loc)
	if resets := resetsUntilExpiry(t, in.Id, from, loc); !slices.Equal(resets, []string{"06-10 15:30"}) {
		t.Errorf("重置时刻 = %v, want 只有 06-10 15:30", resets)
	}
}

// 换成按订阅周期的那天稍后就是重置时刻：当场不清，到点照常清，不能跳过一个月。
func TestSwitchToBillCycleKeepsResetLaterToday(t *testing.T) {
	setupDB(t)
	loc, now := panelLoc(t), time.Now()
	later := now.Add(2 * time.Minute)
	if later.In(loc).Day() != now.In(loc).Day() {
		t.Skip("跨零点")
	}
	in := makeInboundFor(t, cyclePort, func(in *model.Inbound) {
		in.ExpiryTime = addMonths(later.In(loc), 48).UnixMilli()
		in.Up, in.Down = 100, 200
	})
	edit := *in
	edit.TrafficResetMode = model.TrafficResetBillCycle
	if err := (&InboundService{}).UpdateInbound(&edit); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		at   time.Time
		want int
	}{{now.Add(time.Second), 0}, {later.Add(time.Minute), 1}, {later.Add(2 * time.Minute), 0}} {
		n, _, err := (&InboundService{}).ResetDueTraffic(step.at, loc)
		if err != nil {
			t.Fatal(err)
		}
		if n != step.want {
			t.Errorf("%v：清零 %d 次, want %d", step.at.In(loc), n, step.want)
		}
	}
}

// 已到期的入站在编辑表单里延期：新周期必须有一份完整流量，到期时欠着的那次清零不能被顶掉。
// 第二个用例的旧到期带毫秒（新建时选择器给的是 moment()），新到期只到秒，日程不算变了。
func TestEditExtendingExpiredInboundResets(t *testing.T) {
	setupDB(t)
	loc, now := panelLoc(t), time.Now()
	for i, tc := range []struct {
		name     string
		old, new time.Time
	}{
		{"换了日号", now.Add(-48 * time.Hour), addMonths(now.Add(time.Hour).In(loc), 1)},
		{"只差毫秒", now.Add(-48 * time.Hour).Truncate(time.Second).Add(345 * time.Millisecond),
			addMonths(now.Add(-48*time.Hour).Truncate(time.Second).In(loc), 1)},
	} {
		in := makeInboundFor(t, cyclePort+10+i, func(in *model.Inbound) {
			in.TrafficResetMode = model.TrafficResetBillCycle
			in.ExpiryTime = tc.old.UnixMilli()
			in.Total, in.Up = 1000, 900
		})
		// 上个周期只有几天：旧值晚于新日程的本周期时刻，必须真的落库成 0 才会清。
		last := now.Add(-9 * 24 * time.Hour).UnixMilli()
		if err := database.GetDB().Model(in).UpdateColumn("last_reset_at", last).Error; err != nil {
			t.Fatal(err)
		}
		edit := *in
		edit.ExpiryTime = tc.new.UnixMilli()
		if err := (&InboundService{}).UpdateInbound(&edit); err != nil {
			t.Fatal(err)
		}
		if _, _, err := (&InboundService{}).ResetDueTraffic(now.Add(time.Minute), loc); err != nil {
			t.Fatal(err)
		}
		if got := reloadInbound(t, in.Id); got.Up != 0 {
			t.Errorf("%s：延期后没有清零, up=%d", tc.name, got.Up)
		}
	}
}

// 新建当天稍后就是「重置时刻」：第一份流量从新建算起，当天不再清一次。
func TestNewInboundDoesNotResetOnFirstDay(t *testing.T) {
	setupDB(t)
	loc, now := panelLoc(t), time.Now()
	later := now.Add(2 * time.Minute)
	if later.In(loc).Day() != now.In(loc).Day() {
		t.Skip("跨零点")
	}
	in := &model.Inbound{UserId: 1, Port: cyclePort, Protocol: model.VLESS, Tag: "inbound-10071", Enable: true,
		Settings: vlessSettings(), StreamSettings: `{"network":"tcp"}`, Sniffing: `{"enabled":true}`,
		TrafficResetMode: model.TrafficResetBillCycle, ExpiryTime: addMonths(later.In(loc), 48).UnixMilli()}
	if err := (&InboundService{}).AddInbound(in); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{now.Add(time.Second), later.Add(time.Minute)} {
		if n, _, err := (&InboundService{}).ResetDueTraffic(at, loc); err != nil || n != 0 {
			t.Errorf("%v：清零 %d 次, err=%v", at.In(loc), n, err)
		}
	}
}

// 提前续费的其余分支：用量已满但还没被停用的保持启用（停用与打标记留给 CheckInboundJob）；
// 按天数或自定义日期续，日号不变保留用量，日号变了当场清零。
func TestEarlyRenewBranches(t *testing.T) {
	setupDB(t)
	loc := panelLoc(t)
	now := time.Date(2026, 4, 5, 20, 0, 0, 0, loc)
	expiry := time.Date(2026, 4, 10, 15, 30, 0, 0, loc)
	for i, tc := range []struct {
		name   string
		up     int64
		term   RenewTerm
		wantUp int64
	}{
		{"用量已满仍启用", 1000, RenewTerm{Months: 1}, 1000},
		{"自定义日期同日号", 300, RenewTerm{ExpiryTime: time.Date(2026, 6, 10, 0, 0, 0, 0, loc).UnixMilli()}, 300},
		{"自定义日期换日号", 300, RenewTerm{ExpiryTime: time.Date(2026, 6, 20, 0, 0, 0, 0, loc).UnixMilli()}, 0},
		{"按天数换日号", 300, RenewTerm{Days: 7}, 0},
	} {
		in := makeInboundFor(t, cyclePort+20+i, func(in *model.Inbound) {
			in.TrafficResetMode, in.ExpiryTime = model.TrafficResetBillCycle, expiry.UnixMilli()
			in.LastResetAt = time.Date(2026, 3, 10, 15, 30, 0, 0, loc).UnixMilli()
			in.Total, in.Up = 1000, tc.up
		})
		if got := renewAt(t, in.Id, tc.term, now); got.Up != tc.wantUp || !got.Enable || got.DisabledByTraffic {
			t.Errorf("%s：up=%d enable=%v disabledByTraffic=%v", tc.name, got.Up, got.Enable, got.DisabledByTraffic)
		}
	}
}

// 编辑表单改到期时间之后，任务从改完那一刻跑到新到期为止：欠着的那份流量当场给出，之后只按新日程重置。
func TestEditedExpiryGivesOwedReset(t *testing.T) {
	setupDB(t)
	loc := panelLoc(t)
	at := func(m time.Month, d, h, min int) time.Time { return time.Date(2026, m, d, h, min, 0, 0, loc) }
	for i, tc := range []struct {
		name                string
		last, old, now, new time.Time
		want                []string
	}{
		{"上个周期只有 7 天", at(4, 3, 10, 0), at(4, 10, 10, 0), at(4, 12, 14, 0), at(5, 20, 10, 0), []string{"04-12 14:00", "04-20 10:00"}},
		{"新建当天就到期，日程没变", at(4, 10, 10, 0), at(4, 10, 22, 0), at(4, 11, 9, 0), at(5, 10, 22, 0), []string{"04-11 09:00"}},
		{"延期当天稍后就是重置时刻", at(3, 10, 15, 30), at(4, 10, 15, 30), at(4, 12, 10, 0), at(5, 12, 15, 30), []string{"04-12 10:00"}},
		{"未到期、只改时分", at(3, 10, 20, 0), at(4, 10, 20, 0), at(4, 10, 16, 0), at(5, 10, 15, 30), []string{"04-10 16:00"}},
	} {
		in := billCycleInbound(t, tc.old, tc.last, func(in *model.Inbound) {
			in.Port, in.Tag = cyclePort+40+i, "inbound-edit-"+tc.name
		})
		next := *in
		next.ExpiryTime = tc.new.UnixMilli()
		next.LastResetAt = raisedResetFloor(in, loc, &next, loc, tc.now)
		if err := database.GetDB().Model(in).UpdateColumns(map[string]any{
			"expiry_time": next.ExpiryTime, "last_reset_at": next.LastResetAt}).Error; err != nil {
			t.Fatal(err)
		}
		if got := resetsUntilExpiry(t, in.Id, tc.now, loc); !slices.Equal(got, tc.want) {
			t.Errorf("%s：重置时刻 = %v, want %v", tc.name, got, tc.want)
		}
		if err := database.GetDB().Delete(in).Error; err != nil { // 每个用例只留自己那一条
			t.Fatal(err)
		}
	}
}
