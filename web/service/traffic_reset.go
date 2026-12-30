package service

import (
	"time"

	"a-ui/database"
	"a-ui/database/model"
	"a-ui/logger"
	"a-ui/util/common"
)

// checkTrafficResetMode 校验重置模式与到期时间的组合。
//
// 「按订阅周期」+ 无到期时间必须在保存时就拒绝，而不是存下来静默地永不生效：
// 管理员选了它、界面上也显示着它，实际却什么都不做，没有任何一层会提示。
func checkTrafficResetMode(in *model.Inbound) error {
	switch in.TrafficResetMode {
	case model.TrafficResetOff, model.TrafficResetMonthly:
		return nil
	case model.TrafficResetBillCycle:
		if in.ExpiryTime <= 0 {
			return common.NewError("按订阅周期重置流量需要先设置到期时间，" +
				"否则没有订阅周期可依据；也可以改选每月 1 号重置或不重置")
		}
		return nil
	default:
		return common.NewErrorf("未知的流量重置周期: %v", in.TrafficResetMode)
	}
}

// resetSchedule 是每月重置的日号与钟面时间（面板时区）。
type resetSchedule struct {
	day, hour, min, sec int
}

// resetScheduleFor 算出这个入站每月什么时候重置。第二个返回值为 false 表示它这一轮
// 不参与重置——关闭、模式是脏数据、或按订阅周期却没有到期时间。
//
// 按订阅周期时连时分一起取自到期时间：4 月 10 日 15:30 付款、续 3 个月，就在 5 月 10 日、
// 6 月 10 日的 15:30 重置，每份流量都是完整的一个月。
//
// 在运行时从到期时间推导，不存快照：续期可能挪动到期日，存了快照的话重置日不会跟着变，
// 而「订阅周期」这个名字要求它跟着变。
func resetScheduleFor(in *model.Inbound, loc *time.Location) (resetSchedule, bool) {
	switch in.TrafficResetMode {
	case model.TrafficResetMonthly:
		return resetSchedule{day: 1}, true
	case model.TrafficResetBillCycle:
		if in.ExpiryTime <= 0 {
			return resetSchedule{}, false
		}
		e := time.UnixMilli(in.ExpiryTime).In(loc)
		return resetSchedule{e.Day(), e.Hour(), e.Minute(), e.Second()}, true
	default:
		return resetSchedule{}, false
	}
}

// dueResetInstant 返回这个入站最近一次应当发生的重置时刻。第二个返回值同 resetScheduleFor。
//
// 按订阅周期时，与到期重合的那一次不算：服务已经结束，没有下一份流量可给。续期之后到期时间
// 挪走，它随即恢复成普通的重置时刻，新买的第一个周期从它开始。
func dueResetInstant(in *model.Inbound, now time.Time, loc *time.Location) (int64, bool) {
	sched, ok := resetScheduleFor(in, loc)
	if !ok {
		return 0, false
	}
	instant := resetInstantFor(now, sched, loc)
	if atExpiry(in, instant, loc) {
		at := time.UnixMilli(instant).In(loc)
		year, month := previousMonth(at.Year(), at.Month())
		instant = sched.in(year, month, loc).UnixMilli()
	}
	return instant, true
}

// atExpiry 判断某个重置时刻是不是按订阅周期入站的到期那一次。按日期比而不是按毫秒比：
// 到期时间落在夏令时切换的重复或跳过的那一小时里，由钟面算回来的时刻可能差一小时。
func atExpiry(in *model.Inbound, instant int64, loc *time.Location) bool {
	return in.TrafficResetMode == model.TrafficResetBillCycle && dateOf(instant, loc) == dateOf(in.ExpiryTime, loc)
}

func dateOf(ms int64, loc *time.Location) string {
	return time.UnixMilli(ms).In(loc).Format(time.DateOnly)
}

// resetDone 判断 instant 这一次重置是否已经做过：上次清零在它之后，或就在同一天。
//
// 同一天也算，是因为一天之内不会有两个周期：旧版本按订阅周期的重置固定在 00:00，升级后
// 同一天的 15:30 不能再清一次；当天付款时已经清过、或当天改了到期的时分，同理。
func resetDone(last, instant int64, loc *time.Location) bool {
	return last >= instant || last > 0 && dateOf(last, loc) == dateOf(instant, loc)
}

// raisedResetFloor 返回重置日程从 orig（在 origLoc 下）改成 next（在 nextLoc 下）之后 LastResetAt 应有的值。
//
// 改日程（订阅周期的日号随到期时间变了、续期挪了日号、面板时区换了）不能凭空造出一次清零：新日程下「本周期」
// 的时刻多半已经过去、又晚于上次清零的时刻，任务下一轮就会马上清一次。所以旧日程下本周期已经清过时，顶到
// 新日程的本周期时刻，表示这个周期算清过，下一次按新日程的下一个时刻来。
//
// 只在日程真的变了时顶；旧日程下本周期的重置已经到期、任务还没跑（每分钟一轮，或面板刚停过机）时也不顶
// ——那次是该清的，顶掉了这个月就不清了。同一日号只改时分也不顶：同一天只算一次（见 resetDone），
// 不会多清，顶了反而可能吞掉本周期那次。
//
// 已到期的按订阅周期入站被延期，返回 0，即「本周期还没清过」：新周期的第一份流量由任务下一轮给出。
// 不能沿用旧值——上个周期不足一个月（新建、续 7 天）时，它可能晚于新日程的本周期时刻，会被当成已清过。
func raisedResetFloor(orig *model.Inbound, origLoc *time.Location, next *model.Inbound, nextLoc *time.Location, now time.Time) int64 {
	last := orig.LastResetAt
	if next.TrafficResetMode == model.TrafficResetBillCycle && expiredAt(orig, now) && !expiredAt(next, now) {
		return 0
	}
	oldSched, okOld := resetScheduleFor(orig, origLoc)
	newSched, okNew := resetScheduleFor(next, nextLoc)
	if !okOld || !okNew || (oldSched.day == newSched.day && origLoc.String() == nextLoc.String()) {
		return last
	}
	if due, _ := dueResetInstant(orig, now, origLoc); !resetDone(last, due, origLoc) {
		return last
	}
	due, _ := dueResetInstant(next, now, nextLoc)
	return max(last, due)
}

// RaiseResetFloorsForTimeZone 在面板时区从 oldLoc 改成 newLoc 之后给按周期重置的入站顶一下 LastResetAt
// （见 raisedResetFloor）。
func (s *InboundService) RaiseResetFloorsForTimeZone(now time.Time, oldLoc, newLoc *time.Location) error {
	db := database.GetDB()
	var inbounds []*model.Inbound
	if err := db.Model(model.Inbound{}).Where("traffic_reset_mode > 0").Find(&inbounds).Error; err != nil {
		return err
	}
	for _, in := range inbounds {
		if floor := raisedResetFloor(in, oldLoc, in, newLoc, now); floor > in.LastResetAt {
			if err := db.Model(model.Inbound{}).Where("id = ?", in.Id).
				UpdateColumn("last_reset_at", floor).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// resetInstantFor 返回 now 之前（含当刻）最近的一次重置的毫秒时间戳，
// 按 loc 对齐。日号超过当月天数时取当月最后一天。
//
// 用「上次重置时刻 vs 本周期重置时刻」比较，而不是判断「今天是不是重置日」，
// 一并解决两件事：任务每分钟跑一次，重置日当天不会重复清零；面板停机几天后
// 重启，第一次跑会把漏掉的那一次补上。
func resetInstantFor(now time.Time, sched resetSchedule, loc *time.Location) int64 {
	n := now.In(loc)
	candidate := sched.in(n.Year(), n.Month(), loc)
	if candidate.After(n) {
		year, month := previousMonth(n.Year(), n.Month())
		candidate = sched.in(year, month, loc)
	}
	return candidate.UnixMilli()
}

// in 返回 year 年 month 月的那一次重置时刻，日号超过当月天数时取当月最后一天。
//
// 这道钳制不能省，也不能靠 time.Date 自己去归一：31 号订阅的用户在二月会被
// time.Date 归一成 3 月 3 日，重置时刻悄悄跑到下个月去，表征只是「某几个月
// 不清零」，没有任何一层会报错。
func (r resetSchedule) in(year int, month time.Month, loc *time.Location) time.Time {
	day := min(r.day, daysInMonth(year, month))
	return time.Date(year, month, day, r.hour, r.min, r.sec, 0, loc)
}

// daysInMonth 用「下个月 0 号」拿当月天数，闰年由标准库自己算。
func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// previousMonth 显式回退一个月。不能用 AddDate(0, -1, 0)：它作用在已经钳制
// 过的日期上（比如 2 月 28 日）会回到 1 月 28 日，而正确答案是 1 月 31 日。
func previousMonth(year int, month time.Month) (int, time.Month) {
	if month == time.January {
		return year - 1, time.December
	}
	return year, month - 1
}

// ResetDueTraffic 把所有已经越过本周期重置时刻的入站清零，返回清零条数与
// 重新启用条数。
//
// 逐条独立更新而不是一条 UPDATE：每个入站的重置日不同，本周期时刻也就不同，
// 没有一个能写进 SQL 的统一条件。入站数量是几十的量级，不值得为此造一条
// 按 traffic_reset_day 分组的复杂语句。
//
// 写入只更新实际要改的列，不用 Save 写整行：整行写入会把读出来那一刻捕获的
// 快照原样写回，把期间 XrayTrafficJob 刚累加上去的流量静默回滚掉。
func (s *InboundService) ResetDueTraffic(now time.Time, loc *time.Location) (int, int, error) {
	db := database.GetDB()
	var inbounds []*model.Inbound
	if err := db.Model(model.Inbound{}).
		Where("traffic_reset_mode > 0").Find(&inbounds).Error; err != nil {
		return 0, 0, err
	}

	reset, reEnabled := 0, 0
	for _, in := range inbounds {
		// 写入路径已经挡住非法组合，这里再拦一道是为了直接改库、或将来某条
		// 新的写入路径漏掉校验留下的脏数据：宁可不重置让管理员察觉，也不能
		// 猜一个日号去清零。
		instant, ok := dueResetInstant(in, now, loc)
		if !ok {
			logger.Warning("跳过入站", in.Tag,
				"的流量重置：重置周期无法确定（模式", in.TrafficResetMode, "）")
			continue
		}
		if resetDone(in.LastResetAt, instant, loc) {
			continue
		}
		// 从没清过的（老入站、到期后被延期的）从此刻起算：记成周期时刻的话，今天稍后到点又会清一次。
		stamp := instant
		if in.LastResetAt == 0 {
			stamp = now.UnixMilli()
		}
		fields := map[string]any{"up": 0, "down": 0, "last_reset_at": stamp}
		// 只把「因超流量被自动停用、且还没到期」的那一批拉回来。已过期的
		// 不动，也不清标记：管理员续期时 RenewInbound 会一并处理。
		reviving := in.DisabledByTraffic && !in.Enable && !expiredAt(in, now)
		if reviving {
			// 拉回来之前过一遍保存时的校验（checkRevivable）：停用期间核心可能升级过、不再认这份配置，
			// 拉回来就是全员断网。没过就只清零、不拉回、保留标记，管理员修好后启用或续期照常。
			if err := s.checkRevivable(in); err != nil {
				logger.Warning("周期重置：入站", in.Tag, "的配置当前核心不接受，只清零不重新启用:", err)
				reviving = false
			}
		}
		if reviving {
			fields["enable"] = true
			fields["disabled_by_traffic"] = false
		}
		if err := db.Model(model.Inbound{}).
			Where("id = ?", in.Id).UpdateColumns(fields).Error; err != nil {
			return reset, reEnabled, err
		}
		reset++
		if reviving {
			reEnabled++
		}
	}
	return reset, reEnabled, nil
}

// expiredAt 与 DisableInvalidInbounds 的到期判定同口径：0 表示无限期。
func expiredAt(in *model.Inbound, now time.Time) bool {
	return in.ExpiryTime > 0 && in.ExpiryTime <= now.UnixMilli()
}
