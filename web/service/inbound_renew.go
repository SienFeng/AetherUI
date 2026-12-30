package service

import (
	"time"

	"a-ui/database"
	"a-ui/database/model"
	"a-ui/util/common"
)

const dayMillis int64 = 24 * 60 * 60 * 1000

// maxRenewDays 挡住手误输入的量级错误（比如把 30 敲成 3000000）。
// 预设按钮最长一年，自定义日期走 expiryTime 参数，正常路径都碰不到这个上限。
const maxRenewDays = 3650

// maxRenewMonths 与 maxRenewDays 同一个量级（十年）。
const maxRenewMonths = 120

// RenewTerm 是一次续期的时长，三个字段必须恰好给一个。
type RenewTerm struct {
	Days       int
	Months     int   // 自然月：4 月 10 日续 3 个月到 7 月 10 日，日号与时分不变
	ExpiryTime int64 // 直接指定到期时间（毫秒）
}

func (r RenewTerm) check() error {
	given := 0
	for _, set := range []bool{r.Days != 0, r.Months != 0, r.ExpiryTime != 0} {
		if set {
			given++
		}
	}
	if given == 0 {
		return common.NewError("续期参数为空: 需要指定续期月数、天数或到期时间")
	}
	if given > 1 {
		return common.NewError("续期参数冲突: 续期月数、天数与到期时间只能给一个")
	}
	if r.Days < 0 || r.Days > maxRenewDays {
		return common.NewErrorf("续期天数不合法: %v（应在 1 ~ %v 之间）", r.Days, maxRenewDays)
	}
	if r.Months < 0 || r.Months > maxRenewMonths {
		return common.NewErrorf("续期月数不合法: %v（应在 1 ~ %v 之间）", r.Months, maxRenewMonths)
	}
	if r.ExpiryTime < 0 {
		return common.NewError("到期时间不合法:", r.ExpiryTime)
	}
	return nil
}

// newExpiry 计算续期后的到期时间。
//
// 未到期则在原到期时间上叠加，保证提前续费不吃亏；已过期或本就无限期
// （old == 0）则从当前时刻起算，避免续了 30 天之后仍然是过期状态。
func (r RenewTerm) newExpiry(old, now int64, loc *time.Location) int64 {
	if r.ExpiryTime > 0 {
		return r.ExpiryTime
	}
	base := max(old, now)
	if r.Months > 0 {
		return addMonths(time.UnixMilli(base).In(loc), r.Months).UnixMilli()
	}
	return base + int64(r.Days)*dayMillis
}

// addMonths 往后推 n 个自然月，日号超过当月天数时取当月最后一天。不能用 AddDate：
// 它会把 1 月 31 日加一个月归一成 3 月 3 日（见 resetSchedule.in）。
func addMonths(t time.Time, n int) time.Time {
	first := time.Date(t.Year(), t.Month()+time.Month(n), 1, 0, 0, 0, 0, time.UTC)
	day := min(t.Day(), daysInMonth(first.Year(), first.Month()))
	return time.Date(first.Year(), first.Month(), day,
		t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
}

// RenewInbound 给入站续期，时长见 RenewTerm。
//
// 写入只更新实际要改的列，不用 Save 写整行：整行写入会把 GetInbound 那一刻
// 捕获的快照原样写回，把期间 XrayTrafficJob 刚累加上去的流量静默回滚掉。
func (s *InboundService) RenewInbound(id int, term RenewTerm, at time.Time) error {
	if err := term.check(); err != nil {
		return err
	}

	inbound, err := s.GetInbound(id)
	if err != nil {
		return err
	}

	loc, err := (&SettingService{}).GetTimeLocation()
	if err != nil {
		return err
	}

	now := at.Unix() * 1000
	plan := planRenewal(inbound, term, now, loc)

	// 与 UpdateInbound 同一条规则：管理员手工碰过这条记录，「因超流量被自动
	// 停用」的理由就不再成立。续到过去（等价于立即停用）也要清——否则这条
	// 规则要靠 ResetDueTraffic 里的「已过期」再兜一层，而两者说的是同一件事。
	fields := map[string]any{"expiry_time": plan.expiry, "disabled_by_traffic": false}
	// 只有确实续到了未来才重新启用。把到期时间手动设到过去等价于「立即停用」，
	// 此时重新启用毫无意义：CheckInboundJob 30 秒后会再把它停用，中间还白白
	// 触发一次 xray 重启。
	if plan.expiry > now {
		exhausted := !plan.zero && inbound.Total > 0 && inbound.Up+inbound.Down >= inbound.Total
		switch {
		case !exhausted || inbound.Enable:
			// 还启用着的照写：读写之间被停用任务抢先停掉的，30 秒后会带着标记再停一次。
			if !inbound.Enable {
				if err := s.checkRevivable(inbound); err != nil {
					return err
				}
			}
			fields["enable"] = true
		default:
			// 用量保留又已经用完：现在启用，30 秒后就会再被停掉。标成超流量停用，
			// 到重置日由 ResetDueTraffic 清零并拉回来。
			fields["disabled_by_traffic"] = true
		}
	}
	if plan.zero {
		fields["up"] = 0
		fields["down"] = 0
	}
	if plan.lastResetAt > inbound.LastResetAt {
		fields["last_reset_at"] = plan.lastResetAt
	}

	return database.GetDB().Model(model.Inbound{}).
		Where("id = ?", id).
		UpdateColumns(fields).Error
}

// renewalPlan 是一次续期对到期时间与流量周期的影响。
type renewalPlan struct {
	expiry      int64
	zero        bool // 当场清零已用流量
	lastResetAt int64
}

// planRenewal 决定续期要不要当场清零。
//
// 按订阅周期重置的入站，提前续费时保留用量、等原来的重置日再清：当场清一次、几天后的重置日
// 又清一次，等于多送一份。但本周期的重置已经到点、任务还没跑的，当场就清。续期把日号改掉的
// （按天数续、自定义日期）没有「原来的重置日」可等，与已到期的一样当场清零。
//
// 其余模式一律当场清零：「不重置」模式下，续期是唯一的清零时机。
func planRenewal(in *model.Inbound, term RenewTerm, now int64, loc *time.Location) renewalPlan {
	next := *in
	next.ExpiryTime = term.newExpiry(in.ExpiryTime, now, loc)
	at := time.UnixMilli(now)
	plan := renewalPlan{expiry: next.ExpiryTime, zero: next.ExpiryTime > now,
		lastResetAt: raisedResetFloor(in, loc, &next, loc, at)}
	if !plan.zero || in.TrafficResetMode != model.TrafficResetBillCycle {
		return plan
	}
	if in.ExpiryTime > now {
		oldSched, _ := resetScheduleFor(in, loc)
		newSched, _ := resetScheduleFor(&next, loc)
		due, _ := dueResetInstant(&next, at, loc)
		// 按月续时日号只会因月末钳制变小（31 → 28），仍算同一个日程。
		if (term.Months > 0 || oldSched.day == newSched.day) && resetDone(in.LastResetAt, due, loc) {
			plan.zero, plan.lastResetAt = false, in.LastResetAt
			return plan
		}
	}
	plan.lastResetAt = max(plan.lastResetAt, now)
	return plan
}
