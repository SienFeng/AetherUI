package controller

import (
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"strconv"
	"time"
	"a-ui/database/model"
	"a-ui/logger"
	"a-ui/util/common"
	"a-ui/web/global"
	"a-ui/web/service"
	"a-ui/web/session"
)

type InboundController struct {
	inboundService        service.InboundService
	xrayService           service.XrayService
	onlineService         service.OnlineService
	accessLogService      service.AccessLogService
	domainStatService     service.DomainStatService
	geoService            service.GeoService
	trafficHistoryService service.TrafficHistoryService
	sharingService        service.SharingService
	sharingRiskService    service.SharingRiskService
	ipUsageService        service.IPUsageService
	settingService        service.SettingService
	routingRuleService    service.RoutingRuleService
	attentionService      service.InboundAttentionService
	regionPassService     service.RegionPassService
	regionPreviewService  service.RegionPreviewService
	autoRegionService     service.AutoRegionService
}

func NewInboundController(g *gin.RouterGroup) *InboundController {
	a := &InboundController{}
	a.initRouter(g)
	a.startTask()
	return a
}

func (a *InboundController) initRouter(g *gin.RouterGroup) {
	g = g.Group("/inbound")

	g.POST("/list", a.getInbounds)
	g.POST("/add", a.addInbound)
	g.POST("/del/:id", a.delInbound)
	g.POST("/delPreview/:id", a.delPreviewInbound)
	g.POST("/update/:id", a.updateInbound)
	g.POST("/enable/:id", a.setInboundEnable)
	g.POST("/resetTraffic/:id", a.resetInboundTraffic)
	g.POST("/renew/:id", a.renewInbound)
	g.POST("/onlines/:id", a.getOnlines)
	g.POST("/onlineCounts", a.getOnlineCounts)
	g.POST("/kick/:id", a.kick)
	g.POST("/unban/:id", a.unban)
	g.POST("/accessLogs/:id", a.getAccessLogs)
	g.POST("/topDomains/:id", a.getTopDomains)
	g.POST("/recentSources/:id", a.getRecentSources)
	g.POST("/traffic/history/:id", a.getTrafficHistory)
	g.POST("/traffic/overview", a.getTrafficOverview)
	g.POST("/ipUsage/:id", a.getIPUsage)
	g.POST("/sharing/summary", a.getSharingSummary)
	g.POST("/sharing/detail/:id", a.getSharingDetail)
	g.POST("/sharing/risk/summary", a.getSharingRiskSummary)
	g.POST("/attention/summary", a.getAttentionSummary)
	g.POST("/sharing/risk/detail/:id", a.getSharingRiskDetail)
	g.POST("/provinces", a.getProvinces)
	g.POST("/regions/preview/:id", a.previewRegions)
	g.POST("/autoRegion/undo/:id", a.undoAutoRegion)
	g.POST("/regions/pass/grant/:id", a.grantRegionPass)
	g.POST("/regions/pass/revoke/:id", a.revokeRegionPass)
	g.POST("/regions/pass/list/:id", a.listRegionPasses)
}

func (a *InboundController) startTask() {
	webServer := global.GetWebServer()
	c := webServer.GetCron()
	c.AddFunc("@every 10s", a.applyPendingXrayChange)
}

// restartFailureLog 限制下发失败的 Error 日志：失败后每 10 秒重试一次，同一个错误 5 分钟只记一条。
var restartFailureLog = service.NewLogThrottle(5 * time.Minute)

// applyPendingXrayChange 消费重启标志，把库里的改动下发到核心。
func (a *InboundController) applyPendingXrayChange() {
	if !a.xrayService.IsNeedRestartAndSetFalse() {
		return
	}
	err := a.xrayService.RestartXray(false)
	if err == nil {
		restartFailureLog.Reset()
		return
	}
	// 标志在调用前已被 CAS 清掉。不放回去的话，这次改动要等下一次别的改动才会再被尝试：
	// 核心一直跑着旧配置（停用的入站照常能用），面板却显示已保存。
	a.xrayService.SetToNeedRestart()
	if restartFailureLog.Allow(err.Error()) {
		logger.Error("restart xray failed, will retry in 10s:", err)
	} else {
		logger.Debug("restart xray failed again:", err)
	}
}

func (a *InboundController) getInbounds(c *gin.Context) {
	user := session.GetLoginUser(c)
	inbounds, err := a.inboundService.GetInbounds(user.Id)
	if err != nil {
		jsonMsg(c, "获取", err)
		return
	}
	jsonObj(c, inbounds, nil)
}

func (a *InboundController) addInbound(c *gin.Context) {
	inbound := &model.Inbound{}
	err := c.ShouldBind(inbound)
	if err != nil {
		jsonMsg(c, "添加", err)
		return
	}
	user := session.GetLoginUser(c)
	inbound.UserId = user.Id
	inbound.Enable = true
	inbound.Tag = fmt.Sprintf("inbound-%v", inbound.Port)
	err = a.inboundService.AddInbound(inbound)
	jsonMsg(c, "添加", err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

// delPreviewInbound 告诉前端「删掉这个入站会顺带动到哪些分流规则」，供删除
// 确认框如实点名。只读，不改任何东西；真正的判定仍以 DelInbound 那一次为准。
func (a *InboundController) delPreviewInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "删除预检", err)
		return
	}
	plan, err := a.routingRuleService.PlanInboundDetach(id)
	if err != nil {
		jsonMsg(c, "删除预检", err)
		return
	}
	jsonObj(c, plan, nil)
}

func (a *InboundController) delInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "删除", err)
		return
	}
	err = a.inboundService.DelInbound(id)
	jsonMsg(c, "删除", err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

func (a *InboundController) updateInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "修改", err)
		return
	}
	inbound := &model.Inbound{
		Id: id,
	}
	err = c.ShouldBind(inbound)
	if err != nil {
		jsonMsg(c, "修改", err)
		return
	}
	// 页面打开时看到的 enable / autoTravel（见 service.InboundEditBase）。前端是 urlencoded，
	// 表单在第一次绑定时已经解析并缓存，这里按 form 再取一次。
	var base inboundEditBaseForm
	if err := c.ShouldBindWith(&base, binding.Form); err != nil {
		jsonMsg(c, "修改", err)
		return
	}
	err = a.inboundService.UpdateInboundFrom(inbound, service.InboundEditBase{
		Enable: base.EnableBase, AutoTravel: base.AutoTravelBase,
	})
	jsonMsg(c, "修改", err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

type inboundEditBaseForm struct {
	EnableBase     *bool `form:"enableBase"`
	AutoTravelBase *bool `form:"autoTravelBase"`
}

// setInboundEnable 只改启用状态（列表上的开关）。
func (a *InboundController) setInboundEnable(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "修改", err)
		return
	}
	form := struct {
		Enable *bool `form:"enable"`
	}{}
	if err := c.ShouldBind(&form); err != nil || form.Enable == nil {
		jsonMsg(c, "修改", common.NewError("缺少 enable 参数"))
		return
	}
	err = a.inboundService.SetInboundEnable(id, *form.Enable)
	jsonMsg(c, "修改", err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

// resetInboundTraffic 清零已用流量；只因超流量被停、还没到期的随之拉回来，这时要重新下发配置。
func (a *InboundController) resetInboundTraffic(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "重置流量", err)
		return
	}
	revived, err := a.inboundService.ResetInboundTraffic(id, time.Now())
	jsonMsg(c, "重置流量", err)
	if err == nil && revived {
		a.xrayService.SetToNeedRestart()
	}
}

func (a *InboundController) renewInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "续期", err)
		return
	}
	// 前端的 axios 拦截器用 Qs.stringify 把请求体转成了 urlencoded，
	// 所以这里必须用 form 标签而不是 json 标签。
	form := struct {
		Days       int   `form:"days"`
		Months     int   `form:"months"`
		ExpiryTime int64 `form:"expiryTime"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, "续期", err)
		return
	}
	err = a.inboundService.RenewInbound(id, service.RenewTerm{
		Days: form.Days, Months: form.Months, ExpiryTime: form.ExpiryTime,
	}, time.Now())
	jsonMsg(c, "续期", err)
	if err == nil {
		// 被停用的入站不在 xray 配置里，重新启用后必须让它重新出现。
		// enable 没变化时 RestartXray(false) 会用 Config.Equals 判定无需重启。
		a.xrayService.SetToNeedRestart()
	}
}

func (a *InboundController) getOnlines(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取在线明细", err)
		return
	}
	result, err := a.onlineService.GetOnlines(id)
	if err != nil {
		jsonMsg(c, "获取在线明细", err)
		return
	}
	jsonObj(c, result, nil)
}

// getOnlineCounts 一次性给出列表页每一行的在线设备数。
//
// 不让前端对每个入站各调一次 getOnlines：那边一次采样就更新了所有端口，
// 逐个请求只是把同一份快照切开来取。
func (a *InboundController) getOnlineCounts(c *gin.Context) {
	user := session.GetLoginUser(c)
	counts, err := a.onlineService.CountAll(user.Id)
	if err != nil {
		jsonMsg(c, "获取在线设备数", err)
		return
	}
	jsonObj(c, counts, nil)
}

func (a *InboundController) kick(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "踢下线", err)
		return
	}
	// 同续期接口：前端 axios 拦截器发的是 urlencoded，必须用 form 标签。
	// banSeconds：0 只断开当前连接，> 0 封禁该秒数，< 0 永久封禁。
	form := struct {
		IP         string `form:"ip"`
		BanSeconds int    `form:"banSeconds"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, "踢下线", err)
		return
	}
	killed, err := a.onlineService.KickAndBan(id, form.IP, form.BanSeconds)
	if err != nil {
		jsonMsg(c, "踢下线", err)
		return
	}
	jsonObj(c, killed, nil)
}

func (a *InboundController) unban(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "解除封禁", err)
		return
	}
	form := struct {
		IP string `form:"ip"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, "解除封禁", err)
		return
	}
	if err := a.onlineService.Unban(id, form.IP); err != nil {
		jsonMsg(c, "解除封禁", err)
		return
	}
	jsonMsg(c, "解除封禁", nil)
}

// getRecentSources 回答「谁来过」。在线明细是瞬时视图，人一断开那行就消失，
// 挂在行上的访问日志入口也跟着没了；日志一直在库里，缺的只是入口。
func (a *InboundController) getRecentSources(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取近期来源", err)
		return
	}
	list, err := a.accessLogService.RecentSources(id, 0)
	if err != nil {
		jsonMsg(c, "获取近期来源", err)
		return
	}
	jsonObj(c, list, nil)
}

func (a *InboundController) getAccessLogs(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取访问日志", err)
		return
	}
	// 同其它接口：前端发的是 urlencoded，绑定标签必须是 form。
	form := struct {
		IP       string `form:"ip"`
		Key      string `form:"key"`
		Page     int    `form:"page"`
		PageSize int    `form:"pageSize"`
		// 自动刷新走这条路径，跳过昂贵的总数统计，见 AccessLogQuery.SkipTotal。
		SkipTotal bool `form:"skipTotal"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, "获取访问日志", err)
		return
	}
	result, err := a.accessLogService.GetAccessLogs(service.AccessLogQuery{
		InboundId: id,
		SourceIP:  form.IP,
		Keyword:   form.Key,
		Page:      form.Page,
		PageSize:  form.PageSize,
		SkipTotal: form.SkipTotal,
	})
	if err != nil {
		jsonMsg(c, "获取访问日志", err)
		return
	}
	jsonObj(c, result, nil)
}

// getTopDomains 返回某入站在给定周期内访问次数最多的域名。
//
// 访问日志明细回答「他访问过什么」，这个接口回答「他主要在访问什么」——
// 一屏几十条同一个站的记录，翻页是看不出比重的。
func (a *InboundController) getTopDomains(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取域名榜单", err)
		return
	}
	// 与 getTrafficHistory 一样，前端 axios 实际发的是 JSON，走的是 Gin 的
	// JSON 绑定而不是 form 绑定；range/limit 能绑上是因为 struct 字段没写
	// json tag 时 encoding/json 按大小写不敏感匹配字段名（详细机制见
	// getTrafficHistory 上方的注释）。form tag 留着只是与既有接口保持一致，
	// 并不是它在起作用。
	form := struct {
		Range   string `form:"range"`
		OrderBy string `form:"orderBy"`
		Limit   int    `form:"limit"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, "获取域名榜单", err)
		return
	}
	// 上界在 controller 钳住——controller 是不可信输入的边界，请求体里一个
	// 失控的数字不该让服务端拉出远超所需的行。与 getTrafficOverview 对 top
	// 的钳制同源。
	if form.Limit <= 0 || form.Limit > 50 {
		form.Limit = 10
	}
	// orderBy 的非法值由 service 的 normalizeTopOrder 回落，这里不重复一层
	// 校验——回落规则只有一处，界面回显的也是 service 给出的实际生效值。
	result, err := a.domainStatService.TopDomains(id, service.TopDomainRange(form.Range),
		service.TopDomainOrder(form.OrderBy), form.Limit, time.Now())
	if err != nil {
		jsonMsg(c, "获取域名榜单", err)
		return
	}
	jsonObj(c, result, nil)
}

func (a *InboundController) getProvinces(c *gin.Context) {
	jsonObj(c, a.geoService.Regions(), nil)
}

func (a *InboundController) getTrafficHistory(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取用量历史", err)
		return
	}
	// 这里实际收到的是 JSON，不是字面意义上的 urlencoded：追踪本项目自带的
	// axios v0.18.0 可知 dispatchRequest 在扁平化 headers 之前先跑
	// transformRequest，那时 headers['Content-Type'] 还是 undefined，于是
	// setContentTypeIfUnset 打上 application/json;charset=utf-8，随后的
	// merge 里胜过 axios-init.js 给 post 设的 urlencoded。Gin 因此走的是
	// JSON 绑定，range/start/end 能绑上是因为 struct 字段没写 json tag 时
	// encoding/json 按大小写不敏感匹配字段名——这不是缺陷，与 getAccessLogs
	// 等既有接口完全一致。form tag 留着是为了与既有接口保持一致，且在真的
	// urlencoded 场景下同样能绑定；不改成 json tag（会改变绑定行为，不在
	// 发版前做）。
	form := struct {
		Range string `form:"range"`
		Start string `form:"start"`
		End   string `form:"end"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, "获取用量历史", err)
		return
	}
	loc, err := a.settingService.GetTimeLocation()
	if err != nil {
		jsonMsg(c, "获取用量历史", err)
		return
	}
	// 三个入参原样交给 ParseWindow，这里不自己解释其中任何一个：全部钳制
	// （认不出的档位、不可解析的日期、start>end、跨度超 366 天、End 超过
	// 现在）都在那个纯函数里，两处各写一份迟早会漂移，而漂移之后界面上的
	// 「今日」和测试里的「今日」不是同一段时间，没有任何一层会报错。
	//
	// now 取一次存下来给两处用，不调两次 time.Now()：HistoryWindow 要拿它
	// 与窗口起点比较，判断该不该从小时桶回落日桶。两个 now 必须是同一个
	// 时刻——起点恰好压在保留期边界上的窗口（管理员选了「正好 30 天前的
	// 那一天」），两次调用之间哪怕只差几纳秒，也会让窗口按前一个 now 算、
	// 判据按后一个 now 判，同一次请求里得出互相矛盾的结论，而没有任何一层
	// 会报错。
	now := time.Now()
	w := service.ParseWindow(form.Range, form.Start, form.End, loc, now)
	result, err := a.trafficHistoryService.HistoryWindow(id, w, now)
	if err != nil {
		jsonMsg(c, "获取用量历史", err)
		return
	}
	jsonObj(c, result, nil)
}

func (a *InboundController) getTrafficOverview(c *gin.Context) {
	// range/start/end 与 getTrafficHistory 同一套（ParseWindow）；系统状态页的
	// 时间下拉另外用到 yesterday / 24h / 14d / month / lastMonth 几档。
	form := struct {
		Range string `form:"range"`
		Start string `form:"start"`
		End   string `form:"end"`
		Top   int    `form:"top"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, "获取用量总览", err)
		return
	}
	// 图例上超过几十条线已经没法看了，而这个数字来自请求体：前端的 bug 或
	// 一次手工请求传个大数，会让服务端白白拉出远超所需的系列。上界在这里
	// 钳住——controller 是不可信输入的边界，service 不该为此操心。
	if form.Top <= 0 || form.Top > 50 {
		form.Top = 12
	}
	loc, err := a.settingService.GetTimeLocation()
	if err != nil {
		jsonMsg(c, "获取用量总览", err)
		return
	}
	// 全部钳制在 ParseWindow 里，这里不自己解释任何一个入参；now 只取一次，
	// 理由同 getTrafficHistory（窗口与保留期判据必须用同一个时刻）。
	now := time.Now()
	w := service.ParseWindow(form.Range, form.Start, form.End, loc, now)
	result, err := a.trafficHistoryService.OverviewWindow(w, form.Top, now)
	if err != nil {
		jsonMsg(c, "获取用量总览", err)
		return
	}
	jsonObj(c, result, nil)
}

// getIPUsage 返回某入站在指定窗口内各来源 IP 的用量。
//
// 刻意不并进 /onlines/:id：那个接口每 2 秒轮询一次，且按展开的入站数逐个
// 请求（inbounds.html 的 syncOnlineTimer）。并进去等于每 2 秒对一张 30 天
// 的表做一次聚合查询再乘以展开的入站数。这边的数据每 60 秒才可能变一次，
// 切换档位时拉一次就够。
func (a *InboundController) getIPUsage(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取来源用量", err)
		return
	}
	form := struct {
		Range string `form:"range"`
		Start string `form:"start"`
		End   string `form:"end"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, "获取来源用量", err)
		return
	}
	loc, err := a.settingService.GetTimeLocation()
	if err != nil {
		jsonMsg(c, "获取来源用量", err)
		return
	}
	// 三个入参原样交给 ParseWindow，controller 不自己解释其中任何一个：
	// 全部钳制都在那个纯函数里，两处各写一份迟早会漂移，而漂移之后界面上
	// 的「今日」和测试里的「今日」不是同一段时间，没有任何一层会报错。
	//
	// now 取一次存下来给两处用，理由同 getTrafficHistory：Query 要拿它与
	// 窗口起点比较，判断这段时间是否已经超出按 IP 明细的保留期。
	now := time.Now()
	w := service.ParseWindow(form.Range, form.Start, form.End, loc, now)
	result, err := a.ipUsageService.Query(id, w, now)
	if err != nil {
		jsonMsg(c, "获取来源用量", err)
		return
	}
	jsonObj(c, result, nil)
}

// getSharingSummary 返回各入站的并存统计。
//
// 刻意不塞进入站列表主接口：不改已有接口契约，而且这样天然 fail open——
// 这个查询失败时列表照常渲染，只是没有并存标记。反过来把聚合塞进列表主
// 接口，一次慢查询就能让整个入站列表打不开。
func (a *InboundController) getSharingSummary(c *gin.Context) {
	result, err := a.sharingService.Summary(time.Now())
	if err != nil {
		jsonMsg(c, "获取共享检测统计", err)
		return
	}
	jsonObj(c, result, nil)
}

// getSharingRiskSummary 返回各入站的风险快照。
//
// 只读 Snapshot，不做任何计算：它每次加载入站列表都跑。与
// getSharingSummary 同理，不塞进列表主接口——这样天然 fail open，查询
// 失败时列表照常渲染。
func (a *InboundController) getSharingRiskSummary(c *gin.Context) {
	result, err := a.sharingRiskService.Summary()
	if err != nil {
		jsonMsg(c, "获取共享风险统计", err)
		return
	}
	jsonObj(c, result, nil)
}

// getAttentionSummary 返回需要留意的入站：停用原因与自动恢复时刻、近 24 小时的地区拦截。
// 只读；停用原因标记本身仍不下发、不可从前端改（见 InboundAttentionService）。
func (a *InboundController) getAttentionSummary(c *gin.Context) {
	result, err := a.attentionService.Summary(time.Now())
	if err != nil {
		jsonMsg(c, "获取入站提醒", err)
		return
	}
	jsonObj(c, result, nil)
}

// getSharingRiskDetail 返回某入站的风险详情。
//
// **现场跑一次完整分析**，与 SharingRiskJob 共用同一条 Analyze 路径，保证
// 界面上的分数与依据永远同源。单入站按需请求跑一次完全够快，而且拿到的比
// Snapshot 新（最多差一个 Job 周期）。
func (a *InboundController) getSharingRiskDetail(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取共享风险明细", err)
		return
	}
	// id 必须为正：SharingService.windowRows 把 0 当作「读全部入站」的
	// 哨兵值，不挡住会静默返回跨所有入站聚合出来的结果。
	if id <= 0 {
		jsonMsg(c, "获取共享风险明细", common.NewError("入站 id 非法:", id))
		return
	}
	inbound, err := a.inboundService.GetInbound(id)
	if err != nil {
		jsonMsg(c, "获取共享风险明细", err)
		return
	}
	now := time.Now()
	risk, err := a.sharingRiskService.Analyze(inbound, now)
	if err != nil {
		jsonMsg(c, "获取共享风险明细", err)
		return
	}
	// 把第一期的明细一并带上，前端一次请求拿全，不发两个。取不到时只记
	// 空值不报错：风险部分本身已经完整，为一段辅助信息让整个弹窗打不开
	// 不划算。
	detail, err := a.sharingService.Detail(id, now)
	if err != nil {
		logger.Warning("共享风险明细附带的并存明细取不到, 入站", id, ":", err)
		detail = &service.SharingDetail{Hours: []service.SharingDetailHour{}}
	}
	jsonObj(c, gin.H{"risk": risk, "sharing": detail}, nil)
}

// getSharingDetail 返回某入站的共享检测明细。
func (a *InboundController) getSharingDetail(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取共享检测明细", err)
		return
	}
	result, err := a.sharingService.Detail(id, time.Now())
	if err != nil {
		jsonMsg(c, "获取共享检测明细", err)
		return
	}
	jsonObj(c, result, nil)
}

// regionPassMaxHours 是手动通行证的时长上限（30 天）：再长就该直接改地区限制。
const regionPassMaxHours = 720

// grantRegionPass 手动发一张出差通行证。regions 是 JSON 省名数组，["*"] 表示暂停地区限制。
func (a *InboundController) grantRegionPass(c *gin.Context) {
	const action = "发放出差通行证"
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	form := struct {
		Regions string `form:"regions"`
		Hours   int    `form:"hours"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, action, err)
		return
	}
	if form.Hours < 1 || form.Hours > regionPassMaxHours {
		jsonMsg(c, action, common.NewError("时长必须在 1 到", regionPassMaxHours, "小时之间"))
		return
	}
	regions, err := service.DecodeRegions(form.Regions)
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	now := time.Now()
	pass, err := a.regionPassService.Grant(id, regions, now.Add(time.Duration(form.Hours)*time.Hour).UnixMilli(), false, now)
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	a.xrayService.SetToNeedRestart()
	jsonObj(c, pass, nil)
}

// revokeRegionPass 收回入站的活动通行证。
func (a *InboundController) revokeRegionPass(c *gin.Context) {
	const action = "收回出差通行证"
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	ended, err := a.regionPassService.Revoke(id, model.RegionPassRevoked, time.Now())
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	if ended {
		a.xrayService.SetToNeedRestart()
	}
	jsonMsg(c, action, nil)
}

// listRegionPasses 返回某入站最近 30 条通行证记录。
func (a *InboundController) listRegionPasses(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "获取通行证记录", err)
		return
	}
	list, err := a.regionPassService.List(id, 30)
	jsonObj(c, list, err)
}

// previewRegions 预演「按这几个省限制，过去 7 天会拦掉谁」。只读，不改任何东西。
func (a *InboundController) previewRegions(c *gin.Context) {
	const action = "预演地区限制"
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	form := struct {
		Regions string `form:"regions"`
	}{}
	if err := c.ShouldBind(&form); err != nil {
		jsonMsg(c, action, err)
		return
	}
	regions, err := service.DecodeRegions(form.Regions)
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	result, err := a.regionPreviewService.Preview(id, regions, time.Now())
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	jsonObj(c, result, nil)
}

// autoRegionAction 是「自动设置地区」管理员操作（现在只剩撤销）的公共骨架。写了地区的操作要重新下发。
func (a *InboundController) autoRegionAction(c *gin.Context, action string, restart bool, do func(id int, now time.Time) error) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, action, err)
		return
	}
	if err := do(id, time.Now()); err != nil {
		jsonMsg(c, action, err)
		return
	}
	if restart {
		a.xrayService.SetToNeedRestart()
	}
	jsonMsg(c, action, nil)
}

func (a *InboundController) undoAutoRegion(c *gin.Context) {
	a.autoRegionAction(c, "撤销自动设置", true, a.autoRegionService.Undo)
}
