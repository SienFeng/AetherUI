# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## 项目概览

AetherUI（二进制与模块名均为 `a-ui`）是一个基于 Xray-core 的 Web 管理面板：Go + Gin + GORM/SQLite 后端，Vue 2 + ant-design-vue 的服务端模板前端。面板进程通过 `os/exec` 拉起并托管 `bin/xray-*` 子进程，通过 xray 的 gRPC Stats API 采集流量。

代码谱系为 vaxilu/x-ui → FranzKafkaYu/x-ui 的早期分支，README 直接继承自上游。

## 常用命令

没有 lint 配置或前端构建流程。测试是标准 `go test`；目前有 14 个包带测试（`database`、`database/model`、`util/link`、`web/service`、`xray` 等，`make verify` 的输出即是当前清单），其余包仍无测试。`Makefile` 提供 `make build` / `make test` / `make vet` / `make verify`（vet + test + build，提交前的门禁）/ `make clean`；`.github/workflows/ci.yml` 在 push/PR 时跑 `make verify`，Go 版本从 `go.mod` 读取，不在工作流里硬编码。

```bash
# 构建（CGO 必须开启：gorm.io/driver/sqlite 依赖 mattn/go-sqlite3）
CGO_ENABLED=1 go build -trimpath -ldflags "-s -w" -o a-ui main.go

# 交叉编译 linux/arm64（需 gcc-aarch64-linux-gnu）
CC=aarch64-linux-gnu-gcc CGO_ENABLED=1 GOOS=linux GOARCH=arm64 go build -o a-ui main.go

# 本地开发运行（见下方「调试模式」的目录要求）
XUI_DEBUG=true go run main.go

# 依赖整理
go mod tidy && go vet ./...
```

二进制子命令（`main.go`）：

```bash
./a-ui                                   # 无参数等价于 run
./a-ui run                               # 启动面板
./a-ui -v                                # 打印版本
./a-ui setting -port 54321               # 改面板端口
./a-ui setting -username x -password y   # 改首个用户的账号密码（落库的是 bcrypt 哈希）
./a-ui setting -disable2fa               # 关闭两步验证（验证器丢失、服务器时钟错乱时的救援入口）
./a-ui setting -listen 127.0.0.1         # 改面板监听地址（-listen "" 恢复监听所有 IP，救援用）
./a-ui setting -basepath /xxx/           # 改面板 url 根路径
./a-ui setting -show                     # 只读打印当前端口/监听地址/根路径/用户名/两步验证开关，不写库（密码是哈希，读不出也不打印）
./a-ui setting -reset                    # 清空 settings 表（回落到默认值）
./a-ui v2-ui -db /etc/v2-ui/v2-ui.db     # 从 v2-ui 迁移 inbound
./a-ui tc-clear                          # 清除本面板下发的全部 tc 限速规则（限速把网络掐断时的救援入口）
./a-ui bootstrap -mode caddy ...         # 安装脚本用：写入面板配置并按需创建入站，见「安装向导与 Caddy 拓扑」
./a-ui xray -update latest               # 安装脚本用：装 xray 最新发布版（也可 -update <版本号>），见「运维脚本」
```

这份清单与 `main.go` 的 `flag.Usage` 必须一致——两处都是管理员唯一能看到子命令的地方。

环境变量：`XUI_DEBUG=true`（调试模式，见下）、`XUI_LOG_LEVEL=debug|info|warn|error`。变量名沿用上游的 `XUI_` 前缀，未随品牌改名。

### 发版

打 tag 推送即触发 `.github/workflows/release.yml`：matrix 构建 amd64/arm64（arm64 在 GitHub 原生 ARM 构建机 `ubuntu-24.04-arm` 上本机编译，不装交叉工具链、不依赖 apt——2026-11-11 构建机解析不了 Ubuntu 软件源，交叉工具链装不上，发版卡死；两路都在编译后跑一次 `./a-ui -v`，构建作业 20 分钟超时）→ 打包中/英两个 tar.gz → 生成并自检 `SHA256SUMS` → `gh release create`（tar.gz 与 `SHA256SUMS` 一起上传）。安装脚本有 `SHA256SUMS` 就按文件名逐字核对，对不上或缺这一行就中止；早于它的版本只警告。重新上传某个资产必须重新生成 `SHA256SUMS`，否则那个版本装不上（有意如此）。`SHA256SUMS` 证明完整性、不证明来源（它和安装包在同一个 release 里）。CI 会在编译前把 tag 名写入 `config/version`（该文件由 `//go:embed` 读入），因此**版本号不在代码里维护**。`workflow_dispatch` 可试构建但不建 release。

## 架构要点

### 启动与生命周期

`main.go` → `database.InitDB`（`AutoMigrate` User/Inbound/Setting，无 User 时创建 `database.DefaultUsername/DefaultPassword` 即 `admin/123456`；安装向导跳过设定账户密码时也落到这个账号——2026-11-10 管理员选定，此前是随机账户密码。仍在用 `123456` 或旧默认 `admin` 时，已登录页面顶部显示修改提示：`controller.page` → `UserService.UsingDefaultPassword`（按哈希缓存结论），登录页不带这个标记）→ `web.NewServer().Start()`。

`web.Server.Start()`（`web/web.go` + `web/lifecycle.go`）是理解整个系统的入口，它按序完成：从 settings 读时区（读不出用 `time.Local`）并创建 cron → `initRouterSafely`（session、basePath 中间件、i18n、模板与静态资源、注册三个顶层 controller；panic 转成 error）→ `startBackground`（IP 库、访问日志库与用量库、`startTask` 注册定时任务——**无论面板的 HTTP 监听起不起得来都执行**）→ `serveOrRetry`（读证书决定 HTTP/HTTPS 监听并 `Serve`）。

**面板起不来不能连累代理用户。** 改动前 `net.Listen` 排在 `startTask` 之前、xray 只在 `startTask` 里启动：根路径里有 `:` / `*`（gin 的 `StaticFS` 会 panic）、监听地址不在本机网卡上、端口被占、证书文件被删，任何一条都让面板退出码 0 退出——xray 跟着不起来或被 `Stop()` 停掉，`Restart=on-failure` 也不拉起。现在：路由初始化失败只记 Error（带救援命令）并注册一个兜底的 10 秒重启标志消费者（真正的那个在 `InboundController` 里）；监听或证书失败记 Error 后在后台重试（5 秒起、退避到 60 秒，每次重读设置与证书），**不退回 `0.0.0.0`、不退回明文**；`Start` 对面板侧失败一律返回 nil。`CheckValid` 拒绝根路径不在白名单 `^/([A-Za-z0-9._~-]+/)*$` 里（以及 `.` / `..` 段）、监听地址不在本机网卡上（读不出网卡时放行）；依赖当前存储值的检查（改端口时探测绑定、Caddy 拓扑下不准改端口与根路径）只放在 `ValidatePanelAddrChange`（`UpdateAllSetting` 与 CLI 调），**不放进 setter**——`bootstrap -force` 要能写。

`main.go` 监听 `SIGHUP` 时会 `Stop()` 旧 Server 并 `NewServer().Start()`——面板「重启」（`PanelService.RestartPanel`）就是给自己发 SIGHUP，配置变更无需重启进程。重启失败只记日志、进程继续活着（xray 照常）；首次启动失败退出码 1。`Stop` 的顺序：取消 context → 等监听重试协程 → 用新的 5 秒 context `Shutdown`（超时强制 `Close`）→ 最多等 5 秒让 cron 跑完 → `StopXray`；改动前先取消 context 再拿它去 `Shutdown`，在途请求不被排空，每次重启都记一条错误。访问日志库与用量库的句柄是 `atomic.Pointer`，同一路径重复初始化时复用已打开的句柄（每次 SIGHUP 新开一份、旧的不关会泄漏；关掉又会让还拿着它的调用报 database is closed）。handler 的 panic 写进面板日志（method、path、panic 值与堆栈，不记 header 与查询串）。

### 分层

- `web/controller/` — 只做参数绑定、鉴权（`BaseController.checkLogin`）和 `jsonMsg/jsonObj` 响应包装（`web/controller/util.go`）。
- `web/service/` — 业务逻辑，所有 service 都是**无状态空结构体**，按值嵌入使用；跨请求状态（xray 进程 `p`、`isNeedXrayRestart`）是包级变量。
- `database/model/` — 主库早已不止 3 张表：`model.go` 的 User/Inbound/Setting 之外，还有 `routing.go` 的 DomainGroup/DomainGroupSubscription/OutboundNode/RoutingRule 与 `ipban.go` 的 IPBan，共 8 张表。另有两张表各自落在**独立库**里——访问日志 `AccessLog`（`accesslog.go`，`database.InitAccessLogDB`）与用量历史 `TrafficBucket`（`traffic.go`，`database.InitTrafficDB`）——理由见「用量历史与图表」一节：高频写入不该和面板的普通操作抢主库那把 SQLite 写锁。Inbound 把 xray 的 `settings`/`streamSettings`/`sniffing` 原样存为 JSON 字符串，Go 侧不解析结构，由前端 `web/assets/js/model/xray.js` 负责建模。

路由树：`basePath` → `/`（登录）、`/server/*`（状态、xray 版本管理）、`/aui/*`（需登录，下挂 `/aui/inbound/*` 与 `/aui/setting/*`）。

### xray 进程与配置合成

`XrayService.GetXrayConfig()` 把 settings 里的 `xrayTemplateConfig`（默认值 `//go:embed` 自 `web/service/config.json`）反序列化为 `xray.Config`，再把数据库中 `enable=true` 的 inbound 逐条 append 到 `InboundConfigs`。模板里预置了 tag 为 `api` 的 dokodemo-door inbound（127.0.0.1:62789），`Process.refreshAPIPort()` 就是靠这个 tag 找到 gRPC Stats 端口。**改模板时不能删掉 `api` inbound / `stats` / `policy`，否则流量统计静默失效。**

`Process.Start()` 会把合成结果写到 `bin/config.json` 再 `exec bin/xray-<GOOS>-<GOARCH>`——**全是相对路径**，因此进程的工作目录必须是安装根目录（systemd 单元里的 `WorkingDirectory=/usr/local/a-ui/`）。

合成的最后一步是 `RoutingInjector.Inject(cfg)`，它把出站节点与分流规则追加进 `OutboundConfigs` 与 `RouterConfig`（见「域名分流管理」）。

重启去抖机制：任何改动 inbound 的 controller 调用 `xrayService.SetToNeedRestart()` 置原子标志；`InboundController.startTask()` 注册的 10 秒 cron 用 `IsNeedRestartAndSetFalse()` 消费该标志并调 `RestartXray(false)`；`RestartXray` 再用 `Config.Equals()`（`xray/config.go` 逐字段 `bytes.Equal`）判断配置是否真的变了。所以**新增会影响 xray 配置的字段时，必须同步扩展 `Config.Equals` / `InboundConfig.Equals`**，否则改动不会生效——而且热更新上线后漏改的后果比改动前更重：改动前漏改只是**延迟生效**，配置别处一变就整进程重启，新字段照样能进核心；改动后，`diffInbounds` 用 `oldIb.Equals(newIb)` 判「这个入站没变，跳过」，随后 `SetConfig(newCfg)` 把新配置记成已应用，于是该字段**永远进不了核心，也不会有后续重启来纠正**——这是一个静默且持久的错误，不再是「早晚会被下一次改动带上」。

判断「配置变了」之后，`RestartXray` 不再直接重启：先试 `tryHotApply`（`web/service/xray.go`），它用 `xray.ComputeHotDiff`（`xray/hot_diff.go`）比较新旧配置，能靠核心的 gRPC 控制面（`xray/api.go`，入站/出站增删 + 整体替换路由规则；只换了计量池时改为按 ruleTag 增量删、追加计量规则，见「定时任务」里的 `MeterPoolJob`）追平的就走热应用，不重启进程；`ComputeHotDiff` 判断不了或涉及没有运行时重载接口的段（log / dns / transport / policy / api / stats / reverse / fakeDns，以及数组首位的默认出站、Reality 入站、routing 里 `domainStrategy`/`domainMatcher` 等）就返回「不能热应用」，退回原来的整进程重启。**新增会影响 xray 配置的字段时，除了按上一段扩展 `Equals`，还要判断它是走运行时重载接口热更新，还是必须重启**——归入 `ComputeHotDiff` 里的 `static` 列表还是新的 diff 分支，判断错了不会报错，只会让核心与面板的配置认知从此不一致。`web/service/xray_hot_reload_e2e_test.go`（`TestHotReloadEndToEndAgainstRealXray`）用真实 xray 进程验证了这条链路：改分流规则走热应用且不重启进程，改访问日志开关（改 `log` 段）仍会触发整进程重启。

出站的增删（数组首位那个默认出站不算）能走热应用：`decodeOutbounds`（`xray/hot_diff.go`）只对数组首位放宽「tag 非空」的要求，因为 `RoutingInjector.buildOutbounds` 原样保留模板（`web/service/config.json`）里的出站数组再往后追加，而模板首位的 `freedom` 出站天然没有 tag——修复前 `decodeOutbounds` 对任何空 tag 一律判定「必须重启」，导致每一份真实生成的配置在出站层面必然走整进程重启，出站热更新事实上从未生效过。**热应用下发的顺序（`sendHotDiff`，`web/service/xray.go`，v1.56.5 起）：任何一步之后，核心里都不能有指向不存在出站的规则。** xray 遇到这样的规则会把命中它的连接**直接断开、不回落默认出站**（`app/dispatcher/default.go` 的 `routedDispatch`；`TestCoreDropsConnectionsRoutedToAMissingOutbound` 在真 xray 26.7.28 与 26.11.9 上都实测过）。所以顺序是：入站先删后加 → 新出站在引用它的路由下发之前加好 → 下发路由 → 退出配置的出站最后才删。改动前退出的出站排在路由之前删：计量池每次换池，从刚退池的域名进来的新连接在那段窗口里全被断开（退回整表下发时窗口是 xray 重建整张规则表的几秒），管理员连节点带规则一起删时同理。`TestSendHotDiffNeverLeavesARuleOnAMissingOutboundAgainstRealXray` 每发一条 RPC 就读一次核心的出站与规则表来守这条。唯一的例外是编辑一个出站（同 tag 换内容）：只能「先删后加」两条独立 RPC——xray 的 `AddHandler` 对已存在的 tag 会报 `existing tag found`，先加后删走不通——删完立刻加回，引用该 tag 的规则只悬空一次回环 RPC（毫秒级），这期间命中它的连接被断开；若 `AddOutbound` 失败，窗口会拉长到退回重启完成（1~2 秒）。这是刻意接受、不做补偿的窗口——任何补偿逻辑（比如换临时 tag 分两步搬）都在增加新的失败面，与本子系统「失败即退回重启，不做部分回滚」的设计原则冲突。

对 `OutboundConfigs` / `RouterConfig` 这类 `json_util.RawMessage` 字段则不必改 `Equals`——它们按字节比较，内容变化天然被察觉。代价是**生成必须逐字节确定**，否则 `Equals` 恒为 false，上面那个 10 秒 cron 会不停重启 xray。

**进程与下发的几条硬约束（2026-11-09 全项目检查后补上）：**

- **默认 freedom 出站（及计量副本）带私网守卫**（`freedom_guard.go`）：`settings.finalRules` 末尾追加 `{"action":"block","ip":["geoip:private"]}`，判的是**解析之后**的地址。模板里那条 `geoip:private` 只匹配 IP 目标，而 xray freedom 自带的私网拦截只管 vless / vmess / trojan / shadowsocks / hysteria / wireguard 入站——改动前 socks / http 用户连 `localhost:<api 端口>` 就能调通 xray 未鉴权的 gRPC 控制面（增删入站、改路由），也能摸到面板、内网与云厂商元数据地址。管理员在模板默认出站的 `finalRules` 开头写 `{"action":"allow"}` 即关闭（守卫追加在管理员规则之后）。需要 xray ≥ 26.7.x，更老的核心静默忽略；升级后首次下发必然整进程重启一次。dokodemo-door 入站走不带守卫的副本 `a-ui-default.dokodemo`（`model.DokodemoDirectOutboundTag`，保留 tag）：兜底规则排在管理员、地区、防滥用、封禁、分流规则之后、计量规则之前，代价是 dokodemo 不再计量。实测：dokodemo → `127.0.0.1` 本来就被模板的 `geoip:private` 拦着。
- **端口被别的程序占着不能拖垮整个核心**：保存时（`checkInboundPortUsable`）拒绝与模板自带入站（`api`）、面板端口重叠，并对新的 listen:port 做一次绑定探测（TCP / UDP 按协议与传输判断；我们自己运行中的核心占着的不算——**按地址算，不只按端口**（`unheldPart`）：核心占着「所有地址」或同一地址才跳过，换到另一个具体地址照常探；从具体地址改成所有地址时直接探 0.0.0.0 会撞上自己的核心，改为逐个探本机网卡上核心没占着的地址，这些拆出来的探测只认 EADDRINUSE（`Derived`），网卡外的回环地址列举不到；只有 EADDRINUSE 拒绝，其余绑定错误放行并记日志）。运行时（Caddy 后装上、别的程序抢了端口）由内存登记表把冲突的入站在 `GetXrayConfig` 的最后一步摘掉（`api` 入站除外），热应用里 `AddInbound` 报端口占用就登记跳过、不再退回一次注定失败的整进程重启，`CheckInboundJob` 每 30 秒复查，空出来自动恢复；入站列表显示「端口被占用」，侧栏红点计入。
- **热应用删除 / 修改入站之后按旧端口断开已建立的连接**（`hotDiffKillPorts` + `OnlineService.KillPort`）：xray 的 `RemoveHandler` 只关监听，改动前停用（到期、超额、手动）或删除的入站，已经连着的会话照样转发、照样计量到一个已经没有的 tag 上。平台没有 netdiag（macOS 开发机、无 root 的 Linux）或断开失败时退回整进程重启——开发机上增删改入站都会走重启。只断 TCP，UDP 监听由 `RemoveHandler` 自己关。
- **`bin/config.json` 原子写入（0600）且在 `p.Stop()` 之前写**：改动前先杀健康的核心、再 `os.WriteFile`（原地截断），磁盘满或只读时全员断网；文件里有 UUID、密码与 REALITY 私钥，原来是 0755。`Stop` 有界等待旧进程退出（5 秒）；**等不到（SIGKILL 之后仍不退出）时 `RestartXray` 报错、不起新进程、继续持有旧进程**（重启标志由调用方放回，下一轮再停）——改动前照样换掉 `p` 起新核心，新核心因端口还被占着起不来，卡住的旧进程也不再归面板管。进程在 `IsRunning` 与 `Stop` 之间自己退出返回 `xray.ErrNotRunning`，照常起新的。`UpdateXray` 停不下旧核心时不解压、不切换版本，`Server.Stop` 记 Error。重启前先拉一次流量（`drainTraffic`），主库累加失败时入站增量暂存、下一轮补写（只重试主库那一份，历史与计量不重试以免重复）。
- **下发失败把重启标志放回去**（`applyPendingXrayChange`，同一错误 5 分钟只记一条 Error），`CheckInboundJob` 部分成功也置标志。改动前标志在下发之前就被消费掉，一次读库失败让到期停用一直不生效。
- **「切换版本」先用新核心 `run -test` 当前配置，fail closed**（`xray_version_check.go`）：新核心不认当前配置（例如 26.x 拒绝 mKCP 的 header / seed）时拒绝切换，而不是切过去全员断网。
- **代理出站一律下发扁平写法**（`link.FlattenOutbound`）：xray v26.12.22 删掉了 `settings.vnext`（vmess / vless）与 `settings.servers`（trojan / shadowsocks / socks / http），见到就拒绝整份配置。链接解析器直接产出扁平写法；新增、编辑、导入在校验前转换；库里的存量节点**不迁移**，在 `buildOutbounds` 与 `writeProbeConfig` 里转换解码后的副本——`SetExitCountry` 与探测拿 `config` 原文做身份比对，不要改成在 getter 里改写字符串。多服务器、多用户等无法转换的形状原样交给 xray 报错；`xrayTemplateConfig` 里手写的出站在生成时同样转换（设置原文不改）——热应用能把旧写法加进运行中的新核心，下次整进程重启才全员断网。扁平写法需要 xray ≥ v25.10.15。**回退面板到没有这项转换的版本之前，必须先把核心切回 v26.11.9 或更早**：旧面板启动时不校验，会把库里的旧写法原样下发给新核心。
- **模板里 `xray.Config` 不认识的顶层段只告警、不保留**（`xray/config_keys.go`）：保留的话，被忽略了多年的段会在升级后突然生效，一个坏段就能拖垮整个核心。
- **xray 以 `TZ=UTC` 启动**，访问日志按 UTC 解析、比读取时刻还晚的时间钳到读取时刻（升级那一轮旧核心按本地时间写的行，在东半球会落到未来、顶走游标）。代价：首页的 xray 错误提示与管理员自己配的 error.log 时间是 UTC。

### 定时任务（`web/job/`，均注册在 `Server.startTask`）

- `CheckXrayRunningJob`（30s）— 连续 2 次检测到未运行才置重启标志，避开重启窗口。
- `XrayTrafficJob`（10s，启动后延迟 5s 注册）— 拉取流量并按 tag 累加到 Inbound 的 up/down（`reset=true`，xray 侧计数清零）。
- `CheckInboundJob`（30s）— 把超流量或已过期的 inbound 置 `enable=false` 并触发重启。**停用原因要分开记**：`DisableInvalidInbounds` 拆成两条 UPDATE，超流量那条额外写 `disabled_by_traffic = true`，到期那条不写；顺序不能反，两者同时成立时先执行的到期那条已经把 `enable` 置 false，超流量那条的 `enable = true` 条件不再匹配，于是「过期」这个更强的停用理由胜出，该入站不会在下一个重置周期自己活过来。
- `TrafficResetJob`（1m）— 见「流量自动重置」一节。
- `MeterPoolJob`（1h）— 重算计量池（每个入站当前正在被计量的 Top-K 注册域名），只在池真的变了时才置重启标志。刻意不做延迟首次触发：池已经在库里，面板重启后生成期照常读得到。**还没量到过字节的域名要进池试用，窗口内必须有至少 `meterMinTrialConns`（3）次「落到规则表末尾」的连接**（`AccessLogService.MeterableConnCounts`：`no_rule_hit` 或已走计量出站），并按这个次数折算权重——计量规则排在最后，被分流规则送走的域名连接数再多也量不到；线上实测改动前一天 366 次进池只有 4 次量到过字节，其余每小时空转、整表热下发一次路由。访问日志关闭时退回只看域名统计连接数的旧口径。**换池只增量下发计量规则（v1.56.4 起）**：`applyRoutingDiff`（`web/service/xray.go`）在只换了计量池时用 `xray.TailRuleDelta`（`xray/hot_diff_rules.go`）按 ruleTag 删掉退池的计量规则、只把新进的接到核心规则表末尾（`RemoveRules` + `AppendRoutingRules`，后者是 `AddRule` 的追加模式），其余规则（含 11 万条的大规则）留在核心里不重建。整表下发时 xray 把每条规则重建一遍：内联的域名、IP 段不进它的缓存，每建一个匹配器强制 GC 两次，带 IP 守卫的计量规则一条 4 次——生产机（xray 26.11.9，池里 45 条）每小时满核约 9 秒（2026-11-12 实测，网卡同时只有约 1 Mbit/s，不是流量）。同版本 xray 本机按生产形状实测：整表 200 次强制 GC、约 4.9 秒 CPU，增量（进 2 条、IP 规则 5 条）18 次、约 0.27 秒。三条约定：① 计量规则带与计量出站同名的 ruleTag，并且必须是规则表末尾连续的一段，`TailRuleDelta` 校验不过就整表下发；② `Pool` 按进池时刻排序，新进的排在各自那一组的末尾——按域名排的话新域名插在中间，其后的计量规则都得删了重建；IP 计量规则必须排在全部域名规则之后，所以有新域名进池时 IP 规则会删了重加；③ 增量的任何一步失败都退回整表下发，不判热应用失败——那会整进程重启 xray、掐断所有人的连接，而换池每小时都有。增量执行完之后核心的规则表与整表下发逐条相同（`TestTailRuleDeltaReproducesTheNewRuleListExactly`；真 xray 上 `TestMeterPoolChangeIsAppliedIncrementallyAgainstRealXray` 用 `ListRule` 核对——web/service 的测试会切到仓库根目录，用的是 `bin/` 里的 xray（写这条时是 26.7.28），生产同版本的 26.11.9 是临时换进 `bin/` 跑通的）。日志：每次换池一行 Info「xray 计量池改动已增量下发：删除 N 条、追加 M 条计量规则，无需重启」；退回整表时是 Info「计量池改动无法增量下发…」或 Warning「计量规则增量下发失败…」。别的整表下发（改分流规则、订阅刷新换了大组）仍会让 xray 重建全部规则。**退池的计量出站在它的规则删掉之后才删**（v1.56.5 起，见「xray 进程与配置合成」里「热应用下发的顺序」）：改动前热应用先删出站、后删规则，中间这段从该入站发往刚退池域名的新连接被 xray 断开（xray 遇到指向不存在出站的规则就断开连接、不回落默认出站，已实测）。
- `AutoTravelJob`（1m）— 自动出差放行，见「地区限制的降级、出差通行证与自动出差放行」。
- `AutoRegionJob`（10m）— 自动管理地区限制（首次设置、接管存量入站），同一节。
- `RouteAuditJob`（30s）与 `RouteAnomalyJob`（1m）— 分流规则的后台审计与访问日志异常扫描，见「域名分流管理 → 流量走向验证」的后台审计一段。
- `SubscriptionJob`（`@every 10m`）— 自检是否到了配置的订阅更新时刻（settings 表的 `subscriptionUpdateTime`，在分流管理页单独读写：`/aui/routing/subscription-time[/update]` → `SettingService.Get/SetSubscriptionUpdateTime`；**刻意不在 `entity.AllSetting` 里**，否则开着没刷新的设置页整份保存时会把分流页刚改的值写回旧值，`TestUpdateAllSettingLeavesSubscriptionUpdateTimeAlone` 守着），到点则拉取该刷新的域名组订阅，成功后置重启标志（`XrayService.SetToNeedRestart`），交给 `InboundController` 那个 10 秒 cron 消费。管理员改「订阅更新时间」或等它自然触发，都**最多 10 分钟内生效**，不需要重启面板。

另有两个在 controller 里注册的任务：`ServerController` 每 2 秒刷新系统状态（前端 3 分钟无请求即停刷）、`InboundController` 的重启消费任务。

### 前端

无打包工具。`web/assets/` 下是本地化的第三方库，模板通过 `{{ .base_path }}assets/...?{{ .cur_ver }}` 引用；`cur_ver` 取自 `config.GetVersion()`，**改了 `web/assets/js|css` 而版本号没变，浏览器会命中 `max-age=31536000` 的强缓存**。

模板用 `[[ ]]` 作为 Vue 插值分隔符以避开 Go 模板的 `{{ }}`。`web/html/xui/form/` 下按协议 / 传输方式拆分为局部模板，新增协议需要同时改 `xray.js`（模型与分享链接生成）和对应 `form/protocol/*.html`。

- **分享链接**：VLESS 与 Trojan 共用 `genShareParams`（TLS 域名作地址、`sni`/`alpn`/`fp`/`ech`、`type`/`security`、ws / grpc 参数、REALITY 的 `pbk`/`sid`/`spx`），TCP + http 伪装要带 `headerType=http`、`path` 与逗号连接的全部 Host；IPv6 主机加方括号（`util/link` 解析 SS 时去掉方括号，`unbracketHost`）。`util/link/inbound_link_roundtrip_test.go` 用生成器的原样输出做往返测试，改链接生成时一起改。
- **mKCP**：内置核心（26.x）拒绝 `header` 与字符串 `seed`（哪怕是 `none` / 空串）。新建的 KCP 入站不再写这两项；已有入站带着它们时由 `deprecatedFeatures` 标出、禁止保存，KCP 表单里有一行「清除」。没有迁到 `finalmask`：客户端对 `fm=` 链接的支持未核实。
- **Trojan + REALITY** 的 REALITY 字段不再被 `canEnableStream()` 包住（它排除了 Trojan，改动前选了 REALITY 却永远保存不了）。
- **侧栏高亮的当前路径在 `<script>` 里输出**（html/template 按 JS 转义，去掉查询串），不再把 `request_uri` 直接塞进 Vue 表达式。
- **状态页轮询**直接用 axios：一次故障只提示一次，会话过期提示一次后跳回登录页，页面在后台时不请求。
- **改了 `web/assets/js` 之后发版必须升 `config/version`**：`xray.js` 等按 `cur_ver` 强缓存一年，不升的话浏览器拿新模板配旧脚本。

**给人看的时间一律按面板时区，走 `DateUtil`（`web/assets/js/util/date-util.js`）。** `moment(ms)` 按浏览器所在机器的时区格式化，而用量曲线刻度、「今日」这类窗口、定时任务都按面板时区（`timeLocation`）算——管理员电脑的时区与面板不同时，同一页上表格与曲线会差出整数个小时，哪边都不标时区。面板时区由 `html()` 注入（`web/controller/util.go` 的 `panelTimeZone`，经 `GetTimeLocation` 与服务端同口径回落），在 `common/js.html` 里先于 `date-util.js` 定义；浏览器不认的值（`Local` 能过 `time.LoadLocation`，过不了 `Intl`）回落浏览器本地时区。日期选择器要交给它 `DateUtil.toPanelMoment` 生成的 moment、取值走 `DateUtil.fromPanelMoment`，**不能直接 `valueOf()`**；还必须 `:show-today="false"`——「此刻」按钮给出的是浏览器本地的 `moment()`，会被当成面板时区的钟面时间，一点就差出时区差。`web/panel_time_zone_test.go` 守着这三条。唯一刻意保留浏览器本地时间的是分流导出的文件名（`routing.html`，那是管理员自己电脑上的下载时刻）。

### 调试模式与嵌入资源

`config.IsDebug()` 为真时：gin 用 DebugMode，模板与静态资源**从磁盘的 `web/html`、`web/assets` 读取**（相对当前工作目录，所以必须在仓库根目录启动）；为假时全部走 `//go:embed`。因此改完模板要么开 `XUI_DEBUG=true`，要么重新编译。

`config/name` 与 `config/version` 是被 embed 的裸文本文件。`GetName()` 决定数据库路径 `/etc/<name>/<name>.db`，改动会导致已有部署找不到数据。

### 设置系统

settings 是 key-value 表。`SettingService` 用反射把 `entity.AllSetting` 的 `json` tag 与 key 对应（`GetAllSetting` / `UpdateAllSetting`），未落库的 key 回落到 `defaultValueMap`。**新增设置项 = 在 `defaultValueMap` 加默认值 + 在 `entity.AllSetting` 加字段（仅当需要前端可改）+ 在 `entity.CheckValid` 加校验 + 加对应 getter + 在 `web/assets/js/model/models.js` 的 `AllSetting` 构造函数里加同名字段**。反射只支持 `int` 和 `string` 两种字段类型。

最后这一步（前端 JS 模型）不是可省的收尾工作，漏掉的后果不是「新设置项不生效」这么轻：`ObjectUtil.cloneProps`（`web/assets/js/util/utils.js`）只克隆目标对象已经拥有的 key，服务端返回的值会被直接丢弃，输入框永远回落到硬编码的初始值；而 `updateAllSetting` 提交的是这个 JS 对象，新字段在提交体里根本不存在，Gin 绑定成零值，若后端校验恰好拒绝零值（比如时间字符串要求非空），**整个保存配置接口都会失败**，端口、证书路径、time zone 等一切无关字段一起遭殃，报错信息还只指向新字段，具有很强的误导性。`ObjectUtil.equals` 同理只按旧对象的 key 做比较，新字段的改动不会点亮「保存」按钮。

三个由安装向导写入的设置项——`defaultDomain` / `defaultCertFile` / `defaultKeyFile`（`entity.DefaultDomain`/`DefaultCertFile`/`DefaultKeyFile`）——只是**新建入站表单的默认填充值**，面板自己从不加载它们。`entity.CheckValid` 对面板自己要用的 `WebCertFile`/`WebKeyFile` 会调 `tls.LoadX509KeyPair` 实际打开证书文件，但这三个新字段**刻意只校验路径格式**（非空时须以 `/` 开头），不做同样的加载校验：证书尚未签发、只是先把将来的路径填进去，是这三项的正常状态（`bootstrap -mode caddy` 就是在证书由 Caddy 异步申请期间提前写入这三项），若在这里也 `LoadX509KeyPair`，会让整个设置页保存接口在证书签发前必然失败，且报错只指向这三个字段，误导管理员去查一个其实不相关的地方。

分流子系统用到的两个 key：

- **`ipRuleResolveDomain`**（int，默认 0）——为 1 时注入器往 `routing` 里写 `domainStrategy: "IPIfNonMatch"`，**覆盖模板里管理员可能手写过的那一项**；为 0 时压根不碰它（升级后行为零变化靠这一条）。**这个 0 是给存量部署的，不是新装的开箱状态**：`bootstrap.Run` 会给新装的面板显式写 1（连同下面的 `dnsServers`），要改新装默认值改那里，别改 `defaultValueMap`——改了默认值，存量部署里从未点过「保存配置」的那些会跟着静默变。打开它有两个不在开关名字里的后果：每条未命中的连接多一次本机解析；模板里那条 `geoip:private → blocked` 会**开始对域名目标生效**。
- **`dnsServers`**（string，默认 ""，换行分隔）——非空即启用 `DNSInjector`。默认值同上是给存量部署的，新装由 `bootstrap.Run` 写入 `bootstrap.DefaultDNSServers`（8.8.8.8 与 1.1.1.1 的 DoH）。这一项的实现踩过一个必须原样记住的坑，它是本子系统失败模式的原型：**`domainStrategy` 要写进 freedom 出站的 `settings` 里，不是写在出站对象上**。出站对象对应 `infra/conf.OutboundDetourConfig`，其完整字段集是 `protocol/sendThrough/tag/settings/streamSettings/proxySettings/mux/targetStrategy`（`infra/conf/xray.go:213-222`），根本没有 `domainStrategy`；而 `infra/conf` 从不调用 `DisallowUnknownFields`，写错层级**不会有任何报错**——`run -test` 照样 `Configuration OK`，面板照样 `running`，freedom 停在 `AsIs`，整个 DNS 功能变成纯装饰。另外三条：只用 `UseIP*`，绝不用 `ForceIP*`（`transport/internet/config.go:13`；`ForceIP` 下解析失败会变成连接失败，`UseIP` 只记日志并回落按域名直连，这一条把「DNS 配错 = 全员断网」整个消掉）；`localhost` 永远补在列表**末位**，解析器全挂时退化成系统解析而不是断网；**任何时候都不往 `xrayTemplateConfig` 回写**，注入只发生在生成期。白名单为什么恰好是那几个 scheme，见「已知偏差与注意事项」。

保存设置时除了 `entity.CheckValid` 的语法校验，还会对**会进入 xray 配置的项**（`dnsServers` / `ipRuleResolveDomain`）跑一遍真实 xray（`ValidateSettings`，`web/service/routing_validate.go`，与出站/入站/域名同一套 fail open 边界）。候选值由 `apply` 回调自己贴到完整配置上，不能指望 `GetXrayConfig()`——它读的是库里的旧值，「清空 `dnsServers`」这一次保存尤其会去校验一份根本不会下发的配置。`xrayTemplateConfig` **不**走这一步：换模板要让整条生成链按新模板重跑，而那需要再造一条与 `GetXrayConfig` 平行的生成链，两条一旦漂移，「校验通过的配置」与「真正下发的配置」就不是同一份，比不校验更危险。

`secret`（session 加密密钥）的默认值是随机生成的，`GetSecret()` 检测到仍是默认值时会立刻落库固化，避免每次重启导致会话全部失效。

### i18n

`web/translation/*.toml` 仅有 11 行，只覆盖登录页与几个通用按钮。**绝大部分界面文案和后端返回消息（`jsonMsg(c, "添加", err)` 拼成「添加成功/添加失败: ...」）是硬编码简体中文。** 语言由请求头 `Accept-Language` 决定，与安装包的中英文版本无关（两个 tar.gz 的二进制完全相同，只有 SSH 管理脚本不同）。

注意 `initI18n` 中的 `localizer` 是**闭包捕获的包外单变量**，被中间件按请求覆写——存在并发竞态，这是既有实现，改动相关代码时留意。

## 域名分流管理

让管理员配置「**哪个用户**访问**哪批域名**时走**哪个落地节点**，或直接黑洞掉」。设计文档在 `docs/superpowers/specs/2026-09-02-domain-routing-design.md`，是本子系统的约束来源，改动前先读它。

### 数据模型（`database/model/routing.go`）

四张表，规则是一条把域名组与出站连起来的连线，另一张挂在域名组下存每个订阅地址各自的结果：

```
DomainGroup   域名组     Remark + Domains(JSON 字符串数组) + Cidrs(JSON 字符串数组) + 订阅五件套（见下）+ SubscribedCidrs
OutboundNode  出站节点   Tag(unique) + Remark + Protocol + Config(完整 outbound JSON) + Enable
RoutingRule   分流规则   InboundIds(JSON 数组) × DomainGroupIds(JSON 数组) → Action(direct|proxy|block) + OutboundId + Priority + Enable
```

「域名组」这个名字已经不准确了：它同时装域名和 IP 段，一个组可以只有 IP 段。

**「用户」在本项目里等价于「一个入站」**——前端每个协议表单只绑定 `settings.<protocol>es[0]`，所以一个 inbound 恰好一个用户。因此分流按 `inboundTag` 匹配，不需要 email 维度。

`DomainGroup` 的订阅五件套——`SubscribeUrl` / `SubscribedDomains` / `LastUpdatedAt` / `LastError` / `LastSkipped`——支撑域名组订阅更新（`web/service/routing_domain.go`、`routing_subscription.go`，`SubscriptionJob`）。**`SubscribeUrl` 存的是换行分隔的多个地址**（`ParseSubscribeURLs`，去空白、按首次出现去重，上限 10 个；顺序即合并顺序，是「生成逐字节确定」的一部分）。存成换行字符串而不是 JSON 数组，是为了让单地址组的值与多地址上线前**逐字节相同**：老数据一行都不用迁，回退到旧二进制时单地址组照常工作（旧代码把整个字段当一个 URL 用，而它确实就是一个 URL），多地址组则会拉取失败并走 `recordFailure` 保留上一次的内容——陈旧但不为空，落在安全侧。三条不变量：

- **`Domains`（手工）与 `SubscribedDomains`（订阅）物理隔离，各自只有一个写入方。** 管理员编辑表单只写 `Domains`；`SubscriptionJob`/「立即更新」只写 `SubscribedDomains` 及其伴随的 `LastUpdatedAt`/`LastError`/`LastSkipped`。`buildRule` 用 `MergeDomains(manual, subscribed)` 在生成期合并两者（手工在前、订阅在后，保留首次出现），任何一侧都不会覆盖另一侧。
- **多个订阅地址各自独立：某个地址拉取失败时保留它上一次的内容并继续参与合并，其余地址照常更新到最新。** 这正是 `DomainGroupSubscription`（`database/model/routing.go`）存在的**唯一**理由——`DomainGroup.SubscribedDomains`/`SubscribedCidrs` 是所有地址合并后的最终结果，生成期直接用它，但合并之后就分不清哪一条来自哪个地址了，因此必须按地址另留一份原始结果。内容不塞进 `DomainGroup` 的新列，是因为单个订阅可达十几万条而 `GetAll` 会把所有列读进内存，光判断「该不该更新」就会拖起几十 MB。**校验（`ValidateDomains`/`ValidateCidrs`）必须逐个地址做**，放到合并之后的话，一个地址的坏内容会让整份合并结果被判非法、其余地址跟着写不进去——那就退回成「全有或全无」了。**调度也按地址各判一次**（`RefreshDue` 逐个 `ShouldUpdateNow`）：用组级 `LastUpdatedAt` 判只能二选一——取最近一次成功就是「一个地址成功了，失败的那个今天不再重试」，取最早一次就是「有个地址一直失败，其余地址每 10 分钟被白拉一遍」。不在本轮 targets 里的地址直接用历史结果参与合并，合并结果因此逐字节不变，`Config.Equals` 判定无变化，不会白重启一次 xray。**`DomainGroupService.Del` 必须连带删除该组的订阅结果行，且顺序是先删子行再删组**（另有 `PruneSubscriptionOrphans` 在 `SubscriptionJob` 里兜底）：SQLite 会复用被删除的自增 id，残留行会绑到下一个新建的组上，让它莫名其妙带着别人的订阅内容参与分流，而引用不再悬空，生成期那道跳过防线拦不住。唯一仍然「整次不写」的例外是**合并结果两侧都空**（所有地址都失败且都没有历史内容），理由见下一条。
- **拉取失败保留上一次成功的数据，绝不清空。** 清空 `SubscribedDomains` 会让合并结果可能变空，`buildRule` 因「域名组为空」跳过整条规则——本该走指定节点或被封禁的流量静默退回直连，比规则单纯不生效更危险。同理，写回成功结果时要带 `subscribe_url` 相等的条件（compare-and-set）：拉取耗时可达 30s、批量刷新可达分钟级，这期间管理员可能已经把订阅地址改成了别的，不加条件的话旧地址拉到的内容会被当成新地址的结果写回，界面显示「刚刚更新」但域名其实是错的。
- **拉订阅不许连本机与内网**（`subscriptionClient`）：回环、RFC 1918 / `fc00::/7`、链路本地（169.254.0.0/16，云厂商元数据服务）、运营商级 NAT（100.64.0.0/10）、未指定与组播地址一律拒绝。检查放在 `net.Dialer.Control`（看的是真正要连的 IP），重定向与 DNS 重绑定都绕不过去；**不走环境变量里的代理**（走代理时连的是代理，检查看不到目标）。代价：放在内网或本机的订阅不再能用。测试里的订阅服务都在 127.0.0.1，`service`、`controller`、`job` 三个包的 `TestMain` 调 `AllowLocalSubscriptionsForTest()`。**日志与报错里的地址**（`redactURL`、`displaySubscribeURL`、`common.RedactURLs`）去掉 userinfo、查询串、片段，并把路径里看起来像令牌的段（≥16 个令牌字符、字母数字都有，`common.MaskSecretPathSegments`）换成占位符——机场订阅常把令牌放在路径里（`/sub/<token>`）。

`Cidrs`（手工 IP 段）与 `SubscribedCidrs`（订阅 IP 段）是**第二对物理隔离、各自单写入方**的列，规则与上面那对完全相同。三条不变量：

- **`updateFieldsFor` 必须列出 `cidrs`**，否则编辑接口对这个字段静默无效——`Get` 与展示完全正常，极易漏测（就是下一段说的那个代价）。
- **订阅地址一变，合并结果当场按仍在列表里的地址重建**（`remergeListedSubscriptions`，与地址变更同一次写入；`last_updated_at` 取参与合并的行里最近一次成功的时刻，`last_error` 按这些行各自的错误重建），只有它们都没有内容时才整体清空。删掉的地址的结果行当场删除（`pruneUnlistedSubscriptions`，每次比较后写入成功之后也再清一次）。改动前删掉或调换一个地址就把整组清空、`last_updated_at` 归零，而剩下的地址今天都已拉过、`RefreshDue` 一个都不判为到期：这个组的封禁 / 分流规则悄悄失效到第二天凌晨。`RefreshDue` 也会给 `last_updated_at = 0`、没有地址到期的组做一次只合并不拉取的刷新，治好被旧 bug 清空的组。
- **部分地址失败、部分成功时，新内容照样下发**：`refreshLockedURLs` 写入成功后返回 `*PartialRefreshError`（`IsPartialRefresh`），`RefreshDue` 计入更新数，`SubscriptionJob` 与「立即更新」都置重启标志。改动前库里已是新内容，xray 却一直用旧的，规则列表一律显示「等待下发」。
- **一次成功的拉取必须把两列都写掉，哪怕其中一列是空。** 这一条与上面那条「失败时绝不清空」方向相反，两条必须同时立住：那条约束的是**失败**路径；成功路径上上游真的不再列 IP 了，还留着上周的 IP 就是拿过期数据分流，比 IP 条件消失更危险，而且不会有任何一层报错。回归测试 `TestRefreshClearsSubscribedCidrsWhenUpstreamDropsThem`。

`MergeDomains`（`web/service/routing_domain.go`）名字里只有 domain，实际两类值共用它——它就是个有序去重，与值的语义无关，别再照着名字复制一份 `MergeCidrs`。

`DomainGroupService.Update` 不用 `Save` 写整行，而是拼一个只含实际要改的列的 `map[string]any`（`updateFieldsFor`），原因正是上一条：整行写入会把 `Get` 那一刻捕获的 `SubscribedDomains`/`LastUpdatedAt` 一并写回，把中间一次刚成功的订阅刷新静默回滚。**代价是这份列名单要手动维护**——将来给 `DomainGroup` 加字段，若不在 `updateFieldsFor` 里加对应的 key，这个字段就会静默地无法通过编辑接口更新（`Get`/展示不受影响，容易被漏测）。

五条不可动摇的字段约定：

- **规则存 `InboundIds`（入站 id 的 JSON 数组）而不是 tag 字符串。** 入站 tag 由端口算出（`UpdateInbound` 里 `Tag = fmt.Sprintf("inbound-%v", Port)`），用户改端口 tag 就变，存字符串会让规则静默失效。数组**升序去重**存储，这是「生成逐字节确定」的一部分。
- **`InboundIds` 为空数组 `[]` 表示对所有入站生效**（全局规则），生成时不输出 `inboundTag`。**注意空数组与「一个都没选」在提交体里无法区分**：写入路径用 `EncodeInboundIdsStrict` 挡住「非空输入被过滤成空」，前端 `saveRule` 也拦一道——否则一条本该覆盖某个人的规则会被静默放大到全体。
- **同一个域名组下，任何一个入站至多被一条规则覆盖**（`RoutingRuleService.checkConflict`，把空数组当全集做集合相交判定）。规则改为可引用多个域名组后，判定推广为「**域名组集合相交**且入站集合相交」，判定单位仍是「域名组 × 入站」的组合——同一个域名组可以被多条规则引用，只要覆盖的入站不重叠。禁用的规则同样占位。只在写入路径校验，生成期不干预：迁移前留下的冲突数据照常生成两条规则，由界面标黄交给管理员处理。
- **出站 `Tag` 一经分配即不可变**，且不能由自增 Id 拼出（unique 约束要求 INSERT 前就确定，那时 Id 尚未分配）。用 `link.SuggestTag("a-ui", remark, idx)` 生成，重名由调用方追加序号——注意 `SuggestTag` 只在 remark 为空时才用 `idx`，remark 非空时对任何 idx 都返回同一个值。
- **`a-ui-block` 是保留 tag，任何用户可控的 tag 分配都必须排除它。** 数据库唯一约束管不到它——注入器发出的 tag 不在 `outbound_nodes` 表里。备注写「block」（含 `Block`/`BLOCK`/`block!`/` block ` 等，`SlugRemark` 会把它们归一到同一个 slug）就会生成 `a-ui-block`，与注入器的黑洞出站撞名，xray 报 `existing tag found: a-ui-block` 并拒绝启动。判定收敛在 `model.IsReservedTag()` 一处，分配端（`allocTag`）、生成端（`buildOutbounds`）与校验端（`removeOutboundByTag`）都只认它，**新增保留 tag 只改这一个函数**——第二期加进来的计量出站前缀 `a-ui-meter-` 就是这么加的（`model.IsMeterTag`），分配端、生成端、校验端、导入端四处自动继承，没有一处需要另外判断。生成端也要排除，是因为修复前分配出去的脏数据仍可能躺在库里。

**`DomainGroupIds` 的空数组 `[]` 与 `InboundIds` 的空数组语义相反。** 入站的 `[]` 是合法的「所有用户」；域名组的 `[]` 是非法值——`domain` 条件为空会让 xray 把规则当作「不限制」，规则从「这批域名走 B」退化成「该用户全部流量走 B」，且返回 `Configuration OK`、面板首页显示 `running`。写入路径用 `EncodeDomainGroupIdsStrict`（对空结果一律报错，无论原始列表是否为空），`intersectGroups` 也**不能**复用 `intersectInbounds`（后者把空切片当全集）。这是本子系统里唯一一处「照抄隔壁的实现就会开洞」的地方。

**回退到旧版本二进制**：`domain_group_id` 列保留不删，契约是一句话——**只有升级前就存在、且升级后未被编辑过的规则，回退后仍按原样生效；其余一律被旧代码整条丢弃**（`buildRule` 记 Warning，分流范围缩小而非放大，安全侧正确）。迁移只把 `domain_group_id` 回填进 `domain_group_ids`，不动原值，所以老规则回退后照常生效；`RoutingRuleService.Add` 只写 `DomainGroupIds`，因此升级后**新建**的规则不论单组多组，该值都是 0；`Update` **显式把它置 0**——既不保留旧值也不取首个组的 id：保留旧值会让一条从组 3 改到组 9 的规则在回退后按管理员已经删掉的组 3 分流，那既不是丢弃也不是范围缩小，而是一条谁都没要求过的规则，且 xray 返回 `Configuration OK`、面板显示 `running`，没有任何一层会报错。设计文档在 `docs/superpowers/specs/2026-09-05-rule-multi-domain-group-design.md`。

### 域名写法与关键词（`web/service/routing_domain.go`）

`domainPrefixes` 收 `domain: / full: / keyword: / regexp: / dotless: / geosite: / ext: / ext-domain: / ext-site:`（后两个是 `ext:` 的别名，`common/geodata/rule_parser.go`）。三条归一化规则各自防着一个静默失效：

- **不含点也不含冒号的裸串归一成 `keyword:`。** 意图唯一（对应 Surge/Clash 的 `DOMAIN-KEYWORD`），显式存库让列表里的标签自己说清楚它在做什么，也让手工与订阅两条路径的存储形态一致。
- **只对 `domain:` / `full:` / `keyword:` 的值转小写，绝不碰 `regexp:` / `dotless:`。** xray 只把目标域名转小写，不归一化配置里的模式（`app/router/condition.go:59`），所以 `domain:OpenAI.com` 是一条永不命中的哑规则且没有任何一层报错；而对正则转小写会把 `\D` 变成 `\d`——意义完全相反。`geosite:` / `ext:*` 的 code 由 xray 自己 `ToUpper`，同样不该在这里动。
- **含点的裸串直接拒绝。** 同一段文本两种含义：在 routing 规则里裸串是**子串**匹配（`infra/conf/router.go` 传的 `defaultType` 是 `Domain_Substr`），在 geosite 数据文件里是**后缀**匹配。放行等于让从 geosite 列表复制来的 `openai.com` 静默变成能命中 `notopenai.com.evil.net` 的规则。报错里点名三种写法，补个前缀即可。

**含非 ASCII 的域名逐个标签转成 punycode**（`domainToASCII`，只转含非 ASCII 字符的标签——`idna.Lookup` 会拒绝 `_`），手工的 `domain:` / `full:` 与订阅都走这一步；非 ASCII 的 `keyword:` / `regexp:` / `dotless:` 与裸关键词直接拒绝（订阅里的跳过并计数）。xray 建匹配器时不做 IDN 转换，真实流量里的 SNI 是 punycode，改动前 `domain:中文.com` 永远不命中，验证却显示通过。升级前存下的手工非 ASCII 条目要等该组下次保存才转换（订阅组下次拉取时转换），在那之前验证如实显示「不符」。

订阅解析现在把 `DOMAIN-KEYWORD` 存成同样的显式 `keyword:` 形态，`MergeDomains` 才能把手工与订阅的同一个关键词去重掉。**代价是升级后第一次订阅刷新会重写每一个订阅组**——那次刷新必然改动配置字节，换来一次整进程重启。一次性的，但要知道它会发生。

**手工录入的两个框在归一化之后去重**（`ParseDomains` / `ParseCidrs` 都返回「去掉了几条」，由 `web/controller/routing.go` 的 `jsonMsgDedup` 拼进保存成功的提示；出错和一条都没去掉时原样走 `jsonMsg`，响应逐字节不变）。四条约束：

- **顺序仍是首次出现的顺序**，这是「生成逐字节确定」的一部分，`MergeDomains` 本身就满足。
- **去重必须在归一化之后。** `domain:OpenAI.com` 与 `domain:openai.com` 在框里是两行不同的文本，归一后才是同一条——那恰恰是管理员自己完全看不出来的一类重复；放在归一化之前只能去掉字面完全相同的那些，最需要帮忙的一类反而一条都去不掉。
- **只做字面去重，不做语义包含去重。** `domain:example.com` 覆盖 `domain:sub.example.com` 这类冗余要靠语义分析判定，删错了就是改写管理员的意图。IP 段同理按归一后的完整字符串比，**取反符号是规则的一部分**：`geoip:cn` 与 `!geoip:cn` 是相反的两条，剥掉 `!` 再比会静默删掉一条，分流范围被改写而没有任何一层报错。
- **这一步不改变 xray 拿到的配置**——生成期的 `MergeDomains` 本来就去重。它消掉的是编辑框回显、列表计数、导出文件与送检列表里的噪音。库里升级前留下的重复不会自动清理，只有该组下次被编辑保存时才去掉。

导入路径（`routing_portable.go`）走同两个函数，因此同样去重，但**丢弃计数、不进导入报告**：报告要突出的是「跳过了什么、哪条失败了」。

### xray 会静默接受错误配置——这是本子系统的全部设计动机

以下多数由真实 xray 26.7.28 实测确认；标注「源码」的两行由 xray-core 锁定版本的源码推导，
不是运行实测。两类都不是猜测，但证据等级不同，改动时按各自的方式复核：

| 情形 | xray 的反应 | 实际后果 |
|---|---|---|
| 规则引用已删除的**出站** | `Configuration OK` | 运行时把命中这条规则的连接**直接断开**，不回落默认出站（`TestCoreDropsConnectionsRoutedToAMissingOutbound`，26.7.28 与 26.11.9 都实测过）。以为分流了，其实这批域名整个连不上。**本表旧版写的是「静默回落默认出站（直连）」，那是错的**（2026-11-12 更正） |
| 规则的 `domain` 为**空数组** | `Configuration OK` | xray 把缺失条件当作「不限制」，规则从「访问这批域名走 B」**退化成「该用户全部流量走 B」** |
| 规则的 `inboundTag` 为**空数组** | `Configuration OK` | 与上一行同构：规则从「只覆盖甲」**放大成覆盖所有入站**。Xray 26.7.28 实测：两个入站访问目标域名都被命中，对照域名正常放行 |
| 规则引用已删除的**入站** | `Configuration OK` | 规则永不命中（无害） |
| tag 含中文 | `Configuration OK` | 合法，无需转写 |
| 规则同时含 `domain` 与 `ip` | `Configuration OK`（源码）| 条件是 **AND**（`app/router/config.go:33` 逐个 `conds.Add`，`condition.go:35` 全真才算命中）。「访问这批域名**或**这批 IP」写成一条就变成「域名和 IP 同时满足」，几乎永不命中 |
| 规则的 `ip` 为**空数组** | `Configuration OK`（源码）| 与 `domain: []` / `inboundTag: []` 两行同构：条件整个消失，规则的覆盖范围被静默放大 |
| `dns.servers` 里的 `tls://` / `quic://` / `udp://` | `Configuration OK` | 都不在 `app/dns/nameserver.go:53-76` 的分派表里，落进末尾的 UDP 分支，把整个字符串当主机名——DNS 设置完全空转，面板毫无表示 |
| `dns.servers` 里的 `IP:端口` | **拒绝启动**（exit 23） | 唯一一个 xray 不肯放行的，可惜面板同样看不见：`dns` 在 `hot_diff` 的 static 名单里必然触发整进程重启，而 `Process.Start()` 从不回传启动失败，`/server/status` 继续返回 `running`、`errorMsg` 为空 |

因此有**两道防线**，改动本子系统时都不能削弱：

1. **删除时不留孤儿**——三条引用边都有守卫，但手段分两种。域名组与出站是**拒绝删除**：`DomainGroupService.Del` / `OutboundNodeService.Del` 分别调 `RoutingRuleService.CheckDomainGroupRefs` / `CheckOutboundRefs`。入站是**级联清理**：`InboundService.DelInbound` 在事务里调 `RoutingRuleService.DetachInbound`，判定逻辑在 `planInboundDetach`（`routing_rule.go`）。

   入站这条边**不能只靠第二道防线**：SQLite 会复用被删除的自增 id（见「已知偏差」），孤儿规则会绑到新入站上，那时引用不再悬空，跳过防线拦不住，规则列表还会渲染得很合理。级联与拒绝在这一点上同样有效——不留孤儿和不许留孤儿堵的是同一个洞。入站选了级联而不是拒绝，是因为**创建端本来就是自动的**：`AttachInbound` 会把新建的入站自动扩散进所有勾了「以后新增用户自动应用」的规则，删除端却要求管理员手工去摘，等于面板自己建立引用、再拿它把管理员拦在门外。

   `planInboundDetach` 有三条不能动的判定：

   - **`InboundIds` 为空数组的全局规则一个字节都不动。** 它不指向任何具体入站，往里摘只会让它从「覆盖所有人」降级成「覆盖剩下这些人」，其余用户当场失去它而没有任何一层报错。
   - **摘完为空时必须整条删除规则，绝不能把 `[]` 写回去。** `[]` 的语义是「对所有入站生效」，一条本来只管这一个人的规则会当场放大到全体，而 xray 返回 `Configuration OK`、面板显示 `running`。这是本子系统「照抄隔壁实现就会开洞」的同一处陷阱。
   - **规则数据损坏时拒绝删除。** 无从判断这条规则引用了谁，放行的话 id 一复用它就绑到下一个新建的入站上。`DelInbound` 因此在事务之前先跑一次 `PlanInboundDetach` 快速失败。规则引用、封禁、出差通行证、自动设置状态、暴涨限速单与入站本身在**同一个事务**里删；其他库（访问日志、用量历史、域名统计、计量池、按来源用量、风险快照）在事务**提交之后**再清（失败只告警，新建入站时 `clearInboundLeftovers` 与每小时的 `PruneOrphans` 兜底）——先清的话事务失败时入站还在、历史与封禁却没了，被封的 IP 直接又能连上（`TestDelInboundKeepsBansWhenTheDeleteFails`）。

   判定读出全部规则逐条解码，不能用 `WHERE inbound_id = ?` 交给 SQL 去数。删除前的预检接口 `POST /aui/inbound/delPreview/:id` 与真正执行**共用 `planInboundDetach` 这一次判定**：分成两份实现迟早漂移，而漂移之后确认框告诉管理员的和实际做的不是一回事，没有任何一层会报错。

2. **生成期跳过**——`buildRule` 第三个返回值非 nil 即整条规则丢弃。域名组不存在或域名为空、出站不存在或已禁用、规则指定的入站**全部**不存在或已禁用，一律跳过。**宁可规则不生效让用户察觉，也绝不输出条件残缺的规则。**跳过必须带原因并由 `buildRules` 记进 `logger.Warning`——否则这道防线对用户是隐形的：规则表照常渲染，配置里却没有它。

### 配置注入的四条不变量（`web/service/routing_inject.go`）

1. **一律 append 到末尾。** 出站追加到末尾，模板里的 `freedom` 才继续是 xray 的默认出站；规则追加到末尾，模板原有的安全规则（屏蔽私网、屏蔽 BT）与用户手写规则才保持更高优先级。
2. **block 规则排在其余规则之前**（两个独立切片先后 append，与 `Priority` 无关）。违规域名封禁是硬约束，不能被某条分流规则绕过。`proxy` 与 `direct` 同属第二组、按 `priority asc, id asc` 混排——它们是对等的分流动作，都只是「把命中的流量送到某个出站」，谁在前由管理员设的优先级决定；只有 block 需要单独提前。**数组顺序仍然成立，但它不再等于「block 一定先命中」**：开了 `ipRuleResolveDomain` 之后 xray 走两遍规则（`app/router/router.go:245-273`）——第一遍不带 DNS 客户端，域名条件能命中、IP 条件对域名目标必然不命中；只有整个第一遍都没命中才解析域名再走第二遍。于是一条用域名表达的 proxy 规则会在**第一遍**命中并短路掉一条只能在第二遍才可能命中的、用 CIDR 表达的 block 规则。**一条写成 IP 段的封禁，是可以被一条写成域名的分流规则绕过的。**代码里没有任何办法修正它（要修正就得让注入器知道哪条域名规则可能解析到哪个 IP），所以只能写下来。
`direct` 动作（「直连」，从部署面板的这台机器本机出网）引用的是**默认出站实际生效的 tag**，由 `tagDefaultOutbound` 返回、逐层传到 `buildRule`，**绝不硬编码 `model.DefaultOutboundTag`**：管理员手写模板给首个出站起过名字时那个函数会原样保留，硬编码就发出一个悬空 `outboundTag`：xray 不报错（`Configuration OK`），运行时却把命中这条直连规则的连接全部断开（见上表「规则引用已删除的出站」一行；这里旧版写的是「静默回落默认出站、恰好就是直连、破例也看不出后果」，那是错的）。取不到默认出站时整条规则丢弃并记 Warning，不退而求其次。回退到不认识 `direct` 的旧二进制时，`buildRule` 的 `default` 分支会整条丢弃它并记 Warning，流量退回默认出站——与规则本来的意图一致，落在「分流范围缩小」这条安全侧。

**计量规则永远排在所有规则的最后，而且在两遍匹配模式下必须带 ip 守卫。**第二期（`docs/superpowers/specs/2026-09-06-domain-traffic-attribution-design.md` §6）给每个被计量的注册域名发一个独立出站 tag，配套一条 `domain:` 规则。规则排在最后是为了「只计量本来会走默认出站的流量」；但**光排在最后是不够的**——开了 `ipRuleResolveDomain` 之后 xray 走两遍规则，计量规则带 `domain` 条件会在**第一遍**命中，第二遍从此永远不会发生，于是模板自带的 `geoip:private → blocked` 与管理员所有用 CIDR 表达的规则，对池内域名（恰恰是流量最大的那批）**全部静默失效**。

解法是给计量规则加 `"ip": ["0.0.0.0/0", "::/0"]`：它匹配任意 IP，但要求目标**已经有 IP**——域名目标在第一遍没有，规则整条不命中；第二遍解析出 IP 之后守卫恒真。判据取生成配置里 `routing.domainStrategy` 的**最终值**（`ipifnonmatch` / `ipondemand` 时带守卫，其余不带），与 `infra/conf/router.go` 的 `getDomainStrategy` 用同一个 switch，无法识别的值一律按「不解析」处理——判错的两种后果不对称：该带没带是上面那个安全问题，不该带却带了只是计量空转。真实 xray 上的五个交叉用例固化在 `web/service/meter_rule_e2e_test.go`。

**这一条看上去违反了「绝不把 domain 与 ip 并进同一条规则（那是 AND）」，不要去「修」它。**那条不变量约束的是管理员表达的规则（「这批域名**或**这批 IP」写成一条会变成几乎永不命中的 AND）；这里的 AND 是刻意要的——「域名是 X **且** 目标已经解析出 IP」，第二个合取项不是匹配条件，是一个遍次闸门。`buildRule` 生成管理员规则时仍然严格拆成两条。

3. **绝不输出条件残缺的规则**（见上）。**一条数据库规则产出 0~2 条 xray 规则：域名一条、IP 一条，顺序固定 domain 在前、ip 在后。**绝不把两类条件并进同一条（那是 AND，见上表），也绝不发出 `ip: []`。两侧都空才整条丢弃——所以一个纯 IP 组照常生成规则，界面上任何「域名为空 = 规则不生效」的镜像都是错的（`web/html/xui/routing.html` 的 `groupEffective` / `ruleHasDomains` 守着这一点）。域名组挂上订阅后，`buildRule` 生成的 `domain` 条件是 `MergeDomains(手工, 订阅)` 的结果，「条件残缺」的空检查（`len(domains) == 0`）针对的是这个合并后的列表，不是任一单独字段——只要两者合起来非空，规则就照常生成。入站条件同理：`buildRule` 会剔除已删除/已禁用的入站，**剔完为空则整条丢弃**，绝不输出空的 `inboundTag`；只剔掉一部分时规则照常生成，被剔掉的记 `logger.Warning`。
4. **生成逐字节确定**：规则按 `priority asc, id asc`、出站按 `id asc`，`encoding/json` 对 map key 排序。**禁止遍历 map 来产生数组顺序**。

黑洞出站 `a-ui-block` 由注入器**始终自行注入**，不复用模板里的 `blocked`——用户可能把模板里那个删掉，留下悬空 `outboundTag`。xray 对此不报错，按实测命中它的连接会被直接断开（见上表；旧版这里写的是「block 会静默变直连」，那是错的），结果碰巧像封禁，但那依赖的是核心对悬空引用的处理方式，不是配置本身表达的意图。所有生成的 tag 统一带 `a-ui-` 前缀，与手工模板隔离。

`buildOutbounds` 返回它**实际写入配置的** id→tag 映射，`buildRules` 必须消费这个映射而不是自己再查一次——否则一个 `Config` 损坏而被跳过的节点，其 tag 仍会被规则引用，形成悬空引用。

### 域名分流依赖 sniffing

路由要靠 xray 嗅探拿到 SNI/Host。入站若关掉 sniffing 或 `destOverride` 不含 `http`/`tls`，**域名规则永远不会命中且无任何报错**。新建入站默认 `enabled=true, destOverride=['http','tls','quic']`（`web/assets/js/model/xray.js` 的 `Sniffing` 类；「补全流量识别」开着时生成配置也会给缺 `quic` 的入站补上，见「防共享 / 防滥用」），页面的规则列表会对不满足的入站打黄色警告图标。

**socks / http 代理入站是例外，不报警告也不计入「未生效规则」**（`routing.html` 的 `ruleIssue` 排除它们，改走 `ruleNote` 给一条前提说明、状态仍是绿色）：客户端把域名交给代理（socks5h、HTTP 代理的 CONNECT）时，xray 不嗅探也拿得到域名，规则照常命中——在生产机上实测过，socks5h 命中、socks5（客户端先自行解析成 IP）不命中。对它们报「永远不会命中」是误报，会让管理员去改一条好好的规则。入站表单也给这两种协议露出了 sniffing 开关（`xray.js` 的 `canSniffing`），打开后客户端先解析成 IP 的情况也能靠嗅探认回域名；核心接受代理类入站上的 sniffing，`TestAddInboundAcceptsSniffingOnProxyInbounds` 守着。

**IP 条件不依赖 sniffing**，它匹配的是连接目标 IP：客户端直接连 IP 字面量时才会命中，客户端连域名时第一遍必然不命中——除非打开 `ipRuleResolveDomain`（见「设置系统」），那时 xray 会在所有规则都没命中后于本机解析域名再走一遍。所以那个黄色警告只对**确实贡献了域名条件**的规则才有意义，对纯 IP 规则报「永远不会命中」是在说反话。

### 内置 DNS 注入器（`web/service/dns_inject.go`）

`dnsServers` 非空时，`DNSInjector` 用 `{"servers": [...]}` **整体替换**模板里的 `dns` 段（不合并——`hosts`/`disableCache` 这些字段之间有耦合，谁优先没有唯一答案），并给数组首位那个 freedom 出站的 `settings` 加上 `domainStrategy: "UseIP"`。没有后半步，`dns` 段对直连流量完全空转：freedom 只在自己的 `domainStrategy.HasStrategy()` 为真时才走 xray 的内置 DNS 客户端（`proxy/freedom/freedom.go:290`），默认的 `AsIs` 走系统解析器。手写模板的人几乎不会知道这一点——这正是本功能相对「自己往模板里塞一段 dns」的主要价值。

**`GetXrayConfig` 里必须先 `routingInjector.Inject` 再 `dnsInjector.Inject`，顺序不能反。** 路由那一步会把整个 `outbounds` 数组反序列化再重新序列化，反过来的话它会把 DNS 这一步写的那个键**无声地冲掉**——没有报错、没有日志，只有 DNS 功能不起作用。这条顺序目前只由 `TestDNSInjectorSetsFreedomDomainStrategyThroughGetXrayConfig` 一个测试守着，没有别的东西。

`dnsServers` 为空时一个字节都不改（「升级后行为零变化」），但模板里若手写着 `dns` 段会记一条 `logger.Warning`：那正是上面描述的空转状态，而唯独这个组合下管理员最可能以为解析器已经换掉了。

### 输入侧校验（`web/service/routing_validate.go`）

出站配置与域名列表在**落库之前**交给真实 xray 校验，因此不需要事务回滚。出站的两个入口都接了：`OutboundNodeService.persist`（新建）与 `Update`（编辑）——**只堵一条等于没堵**，用户可以先建合法节点再编辑成坏的；域名组的新建与编辑共用 `encodeDomainsFromForm` 这一个收口。

**入站也走同一套校验**（`ValidateInboundReplacing`，接在 `InboundService.AddInbound` / `UpdateInbound`）。起因是一次真实事故：管理员在入站表单里开了 TLS 却没填证书路径，保存时一切正常，直到某次重启才发现——**xray 加载配置是全有或全无的**，这一个入站让整份 `bin/config.json` 加载失败，机器上所有用户一起断网，而面板首页只显示一个 `error`，看不出是哪个入站的问题。编辑时要传**旧** tag（改端口 tag 会变），否则候选对象会和库里那份自己撞名而被误拒；停用的入站同样校验，否则问题只是被推迟到它被启用的那一刻。**不经编辑表单的重新启用同样要校验**（`checkRevivable`：列表开关 `SetInboundEnable`、重置流量拉回、续期拉回在写入前拒绝；无人值守的周期重置 `ResetDueTraffic` 只清零、不拉回并告警）——停用期间核心可能升级过（26.x 拒绝 mKCP 的 header / seed），不校验就拉回等于让核心按一份它拒绝的配置整进程重启。

策略是 **fail open**：只有 xray 明确判定配置非法才拒绝；二进制缺失、老版本不认 `run -test` 参数、执行超时，一律放行并记日志。校验是辅助手段，不能因它自身故障就把用户锁在门外。

校验针对的是**完整生成配置**（设计 §5.4.2）：`validateWithFullConfig` 先 `GetXrayConfig()` 拿到「不做本次改动的话 xray 会拿到的那份配置」，把候选对象应用上去再送检。只包住单个对象的最小配置在原理上发现不了组合层面的冲突（与注入器发出的 tag 撞名、指向不存在出站的 `proxySettings.tag` 等），`a-ui-block` 撞名事故正是因此才一路没被拦住。

编辑出站走 `ValidateOutboundReplacing(ob, old.Tag)`，它会先把完整配置里那份旧的同 tag 出站摘掉，否则候选对象会和它自己撞名而被误拒；但**保留 tag 绝不摘**，否则一个 tag 为 `a-ui-block` 的脏数据节点会「校验通过」。

fail open 有三条边界，都不能收紧成拒绝：xray 自身故障（二进制缺失/起不来/老版本/超时——「起不来」（权限、架构不对）曾被当成「校验未通过」报一句空原因、拦下所有保存，`TestRunXrayTestFailsOpenWhenBinaryCannotStart`）、取不到完整配置时退回最小配置校验、以及**改动之前配置就已经不合法时放行**——那不是本次改动的错，拒绝会把管理员锁在门外，连修复用的操作都做不了。

### 配置导出 / 导入

域名组、出站节点、分流规则可分项或整包导出成 JSON 文件下载到本地，再上传导入到另一台机器。设计文档在 `docs/superpowers/specs/2026-09-05-routing-import-export-design.md`。

**导出文件不含任何 id**，跨表引用改写成业务键：出站用 `tag`（unique 且一经分配不可变）、域名组用 `remark`、入站用 `{remark, port}` 二元组（入站没有稳定业务键——`Tag` 由端口算出，`Remark` 可重复，`Id` 跨机器无意义且 SQLite 会复用）。

**域名组重名直接拒绝导出。** `Remark` 没有 unique 约束，重名会让导入端无法确定 `domainGroupRef` 指向哪一个；任何"猜"的策略猜错时都会产生一条指向错误域名组的规则，而规则表会渲染得完全正常、配置也会正常生成，只是流量走错节点——没有任何一层防线会发现。检查覆盖 `domainGroups` 与 `rules` 两个 scope（含 `all`）：前者导出的就是域名组本身，后者虽然不导出域名组、但规则里带着 `domainGroupRef`，重名同样会让导入端无法确定指向哪一个。`scope=outbounds` 与域名组完全无关，不检查——那会把管理员指向一个与他正在做的事毫无关系的地方。**导入侧对称处理这个歧义**：本机自身完全可能已经存在两个同名域名组（这不是导出侧的检查能挡住的，是导入目标机器自己的既有状态），导入侧同样绝不"猜"——取 id 最大或最小的那个都不行。引用了歧义备注的规则整条拒绝，理由与导出侧拒绝的理由完全相同：猜错不会有任何报错，规则表和生成的配置都渲染得完全正常，只是流量走错了节点。

**导入时入站认不全 → 规则导入为禁用，绝不清空 `InboundIds`。** 这是本功能最容易犯、后果最严重的错误：`[]` 表示「对所有入站生效」，一条本该只覆盖某个人的规则会被静默放大到全体，而 xray 对空 `inboundTag` 返回 `Configuration OK`。也不整条丢弃——规则的其余部分都是好的，导入成禁用状态并把缺失的入站点名，管理员勾一下就行。**唯一的例外**是已命中集合为空（一个入站都没认出来）：此时必须整条丢弃，哪怕导入成禁用的也不行。这条例外之所以「唯一」，是因为只有这一种情形会让编码结果落回 `[]` 这个具有特殊全局语义的值——「部分命中」（下面「两级匹配」段）或「两个引用塌缩到同一个入站」（同段）都只是让覆盖范围比预期小一点，禁用状态下并无危害；一旦命中集合真的空了，导入成禁用状态不是安全网，因为管理员一旦手滑启用，这条规则立刻变成对所有入站生效、全员中招。所以宁可整条丢弃让他重建，也不放一条「禁用时看着人畜无害、一启用就出事」的规则进库。

这条防线能立住，前提是导入端能可靠分辨「显式的空数组」与「字段缺失 / null」——**`PortableRule.InboundRefs` 因此是指针类型 `*[]PortableInboundRef`，不是值类型切片**：值类型下 `encoding/json` 把 null、键缺失、显式 `[]` 全部 unmarshal 成 `len()==0` 的 nil 切片，三者在 Go 侧完全无法区分，会把手工改过、别的工具生成的、传输被截断的文件误判成「显式表达的全局规则」而放行，让一条来路不明的规则以 `Enable=true` 落库并覆盖全体入站。导出侧 `toPortableRule` 保证永远输出非 nil 指针；导入侧遇到 nil 指针（对应 null 或字段缺失）一律整条拒绝，绝不当作全局规则处理。**改回值类型就会重新打开这个洞。**

**入站两级匹配**：先按 `remark` 精确匹配（恰好命中 1 条才算，重名视为无法区分），失败再按 `port`（有 unique 约束，命中即唯一）。备注优先是因为换机器后端口很可能改了。**两级匹配可能把两个不同的 ref 撞到同一个本机入站**（ref A 按 remark 命中，ref B 的 remark 失配、退到 port 又刚好撞上同一个本机入站）：`EncodeInboundIds` 会把重复 id 静默去重，`missing` 却是空的——一条本该覆盖 {甲, 乙} 的规则会缩小成只覆盖甲，报告里一个字都不会提。导入侧必须单独检测这种去重塌缩，按与「部分命中」相同的策略处理：导入成禁用状态、要求管理员手工确认，不能因为 `missing` 为空就误判成完全命中。

**冲突一律跳过，绝不覆盖。** 域名组按 `remark`、出站节点按 `tag` 判重。覆盖会静默改掉目标机器上正在跑的节点配置（两台机器的同名节点很可能指向不同落地服务器，这正是多机部署的常态），而界面上什么都不会变；跳过则让导入天然幂等，同一个文件导两次不会变成双份。代价是想更新已有节点只能手工编辑——批量覆盖生产节点配置本就该是比"上传个文件"更重的操作。

**导入的出站节点保留原 tag，但落库前必须 `model.IsReservedTag()` 拦一道。** 保留 tag 不在 `outbound_nodes` 表里，唯一约束看不见它们，撞名会让 xray 报 `existing tag found` 拒绝启动整份配置——全员断网而面板首页仍显示 `running`。这一道要排在 `ValidateOutbound` **之前**。同样要拦空 tag：空 tag 不会被 `ValidateOutbound` 拒绝，但会让 `xray/hot_diff.go` 的 `decodeOutbounds` 对整份配置判「必须重启」，出站热更新从此静默失效。**还必须要求导入的 tag 以 `a-ui-` 开头。** 手工新增路径的 `allocTag` 恒定产出 `a-ui-…`，所以「所有生成的 tag 统一带 `a-ui-` 前缀，与手工模板隔离」这条不变量此前在结构上就是成立的；导入是第一条能把任意 tag 写进 `outbound_nodes` 的路径，这条隔离第一次面临被打破的风险——`web/service/config.json` 模板里有一个 tag 为 `blocked` 的出站，撞名后果与保留 tag 撞名完全同形（`existing tag found`、全员断网、面板首页仍显示 `running`），但防线等级并不对称：保留 tag 有 fail-close 的 `IsReservedTag` 挡着，模板 tag 却只有 fail-open 的 `ValidateOutbound` 兜底。所以导入侧要求前缀，把这道 fail-close 的防线补回来；真实导出文件天然满足这个前缀，不影响正常使用。

**`PortableDomainGroup` 带 `cidrs`，而且刻意是值类型切片 `[]string`，与 `PortableRule.InboundRefs` 的指针类型正相反。** 那边必须区分「字段缺失」与「显式的空数组」，是因为 `[]` 在那里另有「对所有入站生效」这个特殊含义；这边两者都只意味着「这个组没有 IP 段」，是同义词，没有可分辨的必要，加个指针只会多出一处需要解释的不对称。没有 `cidrs` 的旧文件照常导入；新文件被旧面板读到时那个键被忽略，该组退化成只有域名——范围缩小，安全侧正确。

**不导出 `SubscribedDomains`/`SubscribedCidrs`**（单个组可达十几万条，生产实例实测 `+111226`）**与 `LastUpdatedAt`/`LastError`/`LastSkipped`**（是本机这一次拉取的状态，搬过去会显示一个假的「刚刚更新」）。导入的订阅组 `LastUpdatedAt = 0`，而 `ShouldUpdateNow` 对 0 直接返回 true，`SubscriptionJob`（每 10 分钟）会自动补上首次拉取——**导入路径本身不同步拉取**，一个慢地址能把 HTTP 请求挂满 30 秒。代价是首次拉取成功前，仅依赖订阅内容的规则会被 `buildRule` 跳过，报告里要明说。

**不用事务。** 出站落库前要 exec 真实 xray 校验，包进事务会长时间持有 SQLite 写锁把整个面板卡住。逐条独立成败 + 逐条报告 + 幂等，重跑即补齐。

**分项导出不隐式扩大范围**：`scope=rules` 就只导规则，不带上它引用的域名组和出站节点——隐式扩大会让 `all` 和 `rules` 的区别消失。

**导入接口有 10MB 请求体上限。** 导入的每个出站节点都会触发一次 `ValidateOutbound`（一次 `GetXrayConfig()` + 1~2 次 exec 真实 xray），开销随条目数线性放大，而这是个同步 HTTP 请求；controller 是不可信输入的边界，与「用量历史与图表」一节 `getTrafficOverview` 对 `top` 的钳制同源。真实导出文件是几十 KB，10MB 极其宽松。

**规则的域名组引用是数组 `domainGroupRefs`，`domainGroupRef` 保留作单组时的兼容字段。** 导出侧单组时两个都写、多组时只写数组——这样新面板导出的文件放进旧面板，单组规则照常可用，多组规则被旧面板明确拒绝（「domainGroupRef 为空 → 整条跳过」），而不是静默产生一条指向错误组的规则。导入侧优先数组字段，为 nil 时回落单值字段；组认不出的策略与入站对称：部分认不出导入成禁用并点名，一个都认不出整条丢弃（编码结果会落回 `[]`，是上面那条非法值）。

### 流量走向验证（`web/service/routing_verify.go`）

「流量走向」图上的绿/灰/红由 `POST /aui/routing/rule/verify/:id` 给出，服务是 `RoutingVerifyService.Verify`，设计文档在 `docs/superpowers/specs/2026-11-01-routing-flow-verification-design.md`。**验证严格只读**：只调 `XrayAPI.TestRoute`（`xray/api.go`，`PublishResult=false`，端口/网络固定 TCP/443），不重启、不写配置、不写库。

- **IP 样例避开 `geoip:private`**（`publicSampleIP`，判据是 xray 自己的 `geodata.GetPrivateIPMatcher()`）：模板里那条私有地址封禁排在最前，`0.0.0.0/0` 取 `0.0.0.1`、`10.0.0.0/8` 取 `10.0.0.1` 的话，核心答「被拦」，好好的规则被判「不符」。整段都是私有地址时不取样，判 `unverifiable`（`reasonPrivateOnly`）。注意 RFC 5737 的文档地址也在 `geoip:private` 里，测试不能拿它们当「公网」样例。
- **删除或新建规则时当场清掉这个 id 的异常与审计状态**（`forgetRuleAuditState`，在 `RoutingRuleService.Add` / `Del` 里调，并推进 `anomalyCursorEpoch` 让进行中的扫描丢掉这一批、下一轮重读）：SQLite 复用 id，改动前新规则会继承被删规则的异常计数与「不符」。
- **出站探测的结果只在节点的 tag 与配置都没变时才缓存**（`Probe` 收尾时在 `probeMu` 下重读节点；`SetExitCountry` 比较后写入 `config`），`OutboundNodeService.Update` 先保存再 `Forget`：改动前编辑节点时还在跑的探测会把旧配置测出的绿灯和出口国家写回来。

- **`ErrNoClue` = 没有规则命中 → 走默认出站。** 错误经 gRPC 跨进程后只剩 status 消息文本，`errors.Is` 已认不出 sentinel，`isNoClueErr` 比对消息文本是唯一可行的识别方式；`TestRoute` 此时返回 `noMatch=true` 而非 error。
- **访问日志里「某条连接是否属于本规则」必须复用 xray 自己的匹配器**：域名走 `geodata.ParseDomainRules(…, Domain_Substr)` + `router.NewDomainMatcher`，IP 走 `geodata.ParseIPRules` + `router.NewIPMatcher`（`parseGroupRules` + `groupRules.build`，经 `buildStampedGroupMatcher` 构建；匹配器取自 `smallMatchers` 与常驻槽）。**不许手写匹配**——面板与核心的语义一旦漂移，界面会在错误结论上亮绿灯。
- **访问日志永远不能单独让用户变成 `verified`**，只能把结论推向 `mismatch` 或给 `verified` 补一个计数（`combineVerdict`）。日志读取失败（开关读不出、匹配器建不出、某用户查询失败）走 `AccessLogState.Error` / `LogEvidence.Error`，与「没有数据」区分开。
- **两类连接不是本规则走错，单独计数、不进 Others、不进异常摘要**（`buildLogEvidence` 与 `anomalyScan.candidate` 同口径，两处一起改）：① `GeoBlocked`——走了 `a-ui-block` 且来源 IP 被入站地区规则拒绝（`geoBlockMatcher`，`web/service/routing_geo_evidence.go`）。地区规则排在所有分流规则之前，不分目标一律拦，修复前一个用户换到地区外 IP 会让覆盖他的每条规则同时变红。判定条件取自 `geoRuleSources`（与 `rulesFromGeoPlan` 共用一份），交给 xray 的 `geodata.ParseIPRules` + `router.NewIPMatcher(…, MatcherAsType_Source)`；`GroupByTargetRoute` 因此只对 `a-ui-block` 的行按来源 IP 拆分组。② `NoRuleHit`——访问日志分隔符是 ` >> `（核心没命中任何规则，`accesslog.Entry.NoRuleHit`，落库为 `access_logs.no_rule_hit`）。xray 访问日志记的是**客户端请求的目标**，分流用的却是**嗅探出的域名**（destOverride），两者不同时日志会显示「本该命中的域名走了默认出站」；实测见 `util/accesslog` 的解析测试注释。升级前写入的行该列为 false，按原口径算。
- **核心 pending（运行中的配置 ≠ 现生成的配置）时，所有用户一律 `pending`，哪怕样例不符**：刚保存后核心仍持有旧配置，样例不符是必然的，报 `mismatch` 是误报（明细仍保留）。
- **锁的边界**：包级 `lock` 只在 `XrayService.RuntimeSnapshot` 里 `TryLock` 到读完快照的那一刻，**绝不跨 RPC、不在持锁时合成配置**（重启/热应用会长时间占着它）；拿不到就返回 `Busy`。另有包级 `verifyMu` 保证同一时刻只有一个验证在跑，并发的请求得到 `busy`。
- **「这条规则会不会被丢弃」直接调 `injector.buildRule` 判定**，验证与生成在这一点上不会漂移。改 `buildRule` 的跳过条件时无需同步改验证，但**不要**在验证侧另写一份判断。**取样用的条件却是一份镜像**：`groupConditionsOf` 照抄了 `buildRule` 逐组解码手工/订阅两侧、`MergeDomains` 合并、跳过坏组与空组的那段循环（buildRule 只返回生成好的 xray 规则，拿不回逐组的条目）。改 `buildRule` 的逐组取法（新增条目来源、改合并顺序、改跳过条件）时**两处必须一起改**，否则验证会拿核心里根本没有的条目当样例。
- **关了 sniffing 的入站不计域名样例**（`sniffingBlind`）：`TestRoute` 把 `TargetDomain` 直接交给 `PickRoute`、不经过嗅探，而真实流量里核心拿不到这类入站的域名（见「域名分流依赖 sniffing」）。判据逐条镜像 `routing.html` 的 `sniffingOff` / `isProxyInbound`（socks/http 代理入站除外），两边一起改。这类入站只测 IP 样例，一个都没有就是 `unverifiable`——对全局规则尤其要紧，页面的 `ruleIssue` 不逐个检查全局规则的入站。

**后台审计（`RoutingAuditService`，设计文档 `docs/superpowers/specs/2026-11-01-routing-flow-audit-design.md`）** 让规则列表与侧栏不用逐条手点验证就能看到绿/红：

- **应用代次（`XrayApplyGeneration`）只在两处递增**：热应用成功（diff 非空）与 `p.Start()` 成功之后（`web/service/xray.go`）。它是「核心换过配置」的唯一信号。**例外：热应用只增删了计量出站、只改了计量规则（`xray.OnlyTouchesTags`）时不递增**——计量规则排在最后、不改变任何分流规则的结论，而计量池每小时都会换池，递增会让审计每小时把全部规则（含大规则）重验一遍。代次的读取方全是分流审计，所以它按「会不会改变分流结论」计数；新增别的读取方前先确认这个口径适用。已知未覆盖：库里改了、还没下发的改动不会涨代次，由 `Summaries` 的运行时 Pending 判定兜住。
- **两个任务**：`RouteAuditJob`（30s 唤醒；代次变了或距上次成功满 10 分钟才真审计，遇 `ErrVerifyBusy`/`ErrCoreNotReady`/`ErrVerifyTruncated` 跳过且不推进状态——被 60 秒整轮预算截断的一轮已跑完的结果照常写入，但不算成功，下一轮让没有当前代次结果的规则排在前面先跑；连续截断 3 轮后按完成推进，回到「代次变化或满 10 分钟」的节奏，免得规则多到每轮都跑不完时一轮接一轮地满负荷跑，没拿到新结果的规则在摘要里仍是 stale/未验证）与 `RouteAnomalyJob`（1 分钟扫小规则；大规则每 10 分钟，或 `LargeScanBacklogged` 时下一轮立刻再扫）。cron 不会跳过仍在跑的上一轮，两者都靠 `TryLock` 防重入。
- **后台绝不在 `RestartXray` 的 `lock` 内验证，也不与手动验证抢 `verifyMu`**：后台拿不到就让（返回 busy，下一轮重试）。手动验证优先。
- **核心未就绪不落结果**：`grpc.NewClient` 是惰性的，核心刚拉起、控制面端口还没监听时 `Init` 照样成功。`prepareShared` 因此先 `XrayAPI.WaitReady`（主动连一次，连不上记核心 error），`VerifyAll` 另外盯着本轮任一 RPC 是否报 `codes.Unavailable`（中途退出）；两者都返回 `ErrCoreNotReady`、缓存不动。没有这两道，重启后第一轮会把一份全灰的结果当成功存下。
- **结果与异常摘要只在内存**，面板重启后审计约 30 秒重建（核心还没就绪的那几轮报 `ErrCoreNotReady`，每 30 秒重试一次直到连上）；异常的首轮回填从 `now-24h` 起、每分钟最多读 20000 行访问日志，日志量大的机器要多轮才追平，期间列表上的异常偏少、偏旧；「忽略此前的异常」的时刻同样只在内存，重启后 24 小时内的已忽略异常会重新出现。忽略同时作用于列表与流量走向图。
- **摘要永不乱给绿**：缓存代次 ≠ 当前 → `pending`（Stale）；核心 pending/busy → `pending`；核心未运行 → `unverifiable`；有异常一律 `mismatch`。`Summaries` 开头读代次、之后才取快照，快照代次与开头不同（中途热应用）同样按 `pending`。`verify?cached=1` 只在规则启用、核心在跑且不忙不 pending、代次相等、且该规则访问日志异常的最近一次不晚于缓存的 `CheckedAt` 时才返回缓存，否则走现场验证（否则列表这一行是红的、打开图却是绿的）。
- **`Summaries` 的待生效判定有 5 秒记忆**（`pendingMemo`，`web/service/xray.go`）：规则列表/侧栏每个开着的页面每 60 秒轮询一次，每次都 `GetXrayConfig` 在小机器上不划算。记忆按（应用代次、`xrayChangeSeq`、核心持有的配置对象）取键，`SetToNeedRestart` 与 `RestartXray` 入口都递增 `xrayChangeSeq`，库里的改动一要求下发记忆就失效。**不能改用 `isNeedXrayRestart` 判「没有待生效」**：它被 10 秒的消费任务清掉之后，若重启/热应用失败核心仍持有旧配置，就是一次误给绿。剩下的窗口只有「改了库却不要求下发」的写入（本身就不会生效），最多晚 5 秒显示待生效。`Busy`/`Running` 每次现读，不进记忆；手动验证与 `cached=1` 不用记忆。
- **异常语义 = `buildLogEvidence`**（同样复用 xray 的匹配器），被更高优先级规则遮蔽的域名算下层规则走错。游标用 `(time,id)`（SQLite 会复用 id）；摘要按小时分桶，列表窗口实际为 24~25 小时，而验证的日志证据是精确 24 小时；系统时钟回跳期间写入的行会被游标跳过。
- **抢先命中归因（`attributeShadows`）只改说明、不改结论**：被更高优先级规则遮蔽仍是 `mismatch`，只给不符的样例与日志分组标 `shadowedBy`，前端据此显示「被 02 某规则抢先命中」。核心 `TestRoute` 只回出站 tag、访问日志不记规则，归因是面板推断：核心顺序里排在本规则之前、覆盖该用户、出站恰是实际出站、且**用 xray 匹配器**命中目标的第一条规则；一组示例分属不同规则或推不出来（模板手写规则、IP 两遍匹配）就不标，退回「与配置不符」。归因用的大匹配器同样取自下面的常驻槽，在本规则放手之后才取，归因结束即放手并释放组条目，不突破上面的内存口径。
- **大规则匹配器全进程共用一个常驻槽**（`largeMatchers`，`web/service/routing_large_matcher.go`；v1.56.2 起）：后台审计（规则本身 + 归因候选）与大规则异常扫描都从这里取，只在条目（合并后内容哈希）或条目引用的 dat 文件（`geosite:`/`geoip:`/`ext:`，按文件身份、大小、修改时间）变了之后重建，闲置 30 分钟自动释放。**改动前两条路径各自每 10 分钟建一次、用完即丢**，xray 的 `MphDomainMatcherFactory` 只用弱引用缓存，GC 后再用就整套重建：生产机一个 11 万条的组每天重建两百多次，每次满核 3~6 秒，就是 v1.56.1 之后剩下的那根每 5 分钟一次的尖峰（日志里的 `geodata mph domain matcher cache MISS for 110649 rules`）。三条不能破的约定：① 换槽前要等所有正在用旧匹配器的调用方放手（同一时刻至多一个大匹配器存活）；② 放掉旧的之后、建新的之前必须 `runtime.GC()`——xray 的缓存只按「文件:类别」与条目认、不看 dat 内容，旧匹配器没被回收时同样的条目会直接拿回它，dat 换了内容也照样是旧的（`TestLargeMatcherRebuiltWhenDatChanges` 去掉这次 GC 就失败）；③ 调用方放手之前不能再取（自己等自己会卡死），`verifyShared` 只持一个租约（`acquireLarge` 先放手旧的）；构建中途 panic 也要把「正在建」复位再往上抛，否则审计与扫描两个任务从此卡死（`TestLargeMatcherBuildPanicDoesNotWedge`）。已知未覆盖：`geoip:cn` 这类 IP 集合按「文件:类别」在全进程共享，常驻的小规则匹配器引用着同一个类别时，geoip.dat 更新后大匹配器重建拿到的仍可能是旧集合（改动前就如此）。实测（10 万+ 条域名 + 5 个 geosite + geoip:cn）：常驻堆约 53 MB；命中时一轮全量验证约 31 ms、一轮 500 行的大规则扫描约 15 ms（本机 M3，生产 1 核约慢 5~7 倍），首次构建约 0.4 秒（生产约 3~6 秒）。
- **小规则与地区限制的匹配器也在全进程共用**（v1.56.3 起）。v1.56.2 让大匹配器常驻之后，堆里多了约 53 MB，**xray 每次建匹配器时的强制 GC**（`IPSetFactory.createFrom` 建 IP 段集合 2 次、`MphValueMatcher.Build` 建域名匹配器 3~4 次、读 dat 再各 1 次，都标着 "peak mem"）在 1 核的生产机上每次约 50 毫秒——这些匹配器原本每轮都在重建：并发判定每 30 秒、自动出差放行每分钟各重建一遍全部地区入站的匹配器（8 个地区入站一次约 0.8 核·秒），审计每 10 分钟把每条小规则的匹配器重建一遍（一轮满核 3~4 秒）。按生产机形状的本地测量（`-overlay` 临时测量，未进仓库）：修复前每分钟强制 GC 约 52 次，修复后 0 次。按本机耗时估生产时注意：同样一次强制 GC，本机（M3，存活堆约 60 MB）约 3.5~5 毫秒，生产机约 50 毫秒，**慢 10~14 倍**，不是普通计算的 5~7 倍。**代价**：强制 GC 原本顺带把堆压在存活量附近，去掉之后 Go 按 GOGC=100 让堆长到约 2 倍存活量才回收——同一模拟跑 30 分钟，存活堆都是 60 MB，堆峰值从 68 MB 变成 137 MB，RSS 会比 v1.56.2 高（预计几十 MB，生产机内存够用）。两个缓存：
  - **地区限制**（`geoSources`，`web/service/routing_geo_source_cache.go`）：按 dat 代码缓存 `geoSourceRules`，`newGeoBlockMatcherWith`（自动出差、并发判定、审计 / 异常扫描、「需要留意」都经它）从这里取。能一直复用是因为代码按内容寻址（`geoDatCode`），同一个代码永远是同一份允许集；升级前只有 tag 的代码（`geoTagOfCode(code) == code`）内容会变，**不缓存**。拒绝 IPv6 的 `::/0` 与代码无关，全部共用一个。
  - **小规则**（`smallMatchers`，`web/service/routing_small_matcher.go`）：按合并后条目的内容哈希（`groupMatcherKey`，与常驻槽同一个）加条目引用的 dat 文件的状态缓存；审计的规则本身、抢先命中归因的候选与异常扫描的计划拿到的是**同一个实例**（`TestSmallMatcherSharedWithAnomalyPlans` 守着）。计划本来就按代次常驻着它们，常驻内存基本不变；多出来的只有改动前用完即丢的那些（改过的条目的旧版本、访问日志关着时归因的候选），闲置 30 分钟后放掉，一个 2 万条的组约 6 MB。每次真正构建之前，先作废所有引用的 dat 已经变了的条目、有作废的才强制 GC 一次（`TestSmallMatcherNewEntriesSeeChangedDat`：dat 换了之后第一次建的恰好是一组引用同一类别的新条目，不先作废的话新条目拿到旧集合）。**这只顾得到本缓存里的引用**：访问日志开着时异常扫描的计划一直攥着同样的匹配器（重建计划时旧计划还在），进行中的一轮审计、常驻槽也可能攥着，xray 按「文件:类别」的弱缓存会把旧集合交给重建，而重建结果按新的文件状态记下、不再重试——**不重启面板直接换 dat，这些匹配器要到面板重启才换成新内容**（改动前同样如此；生产上 `a-ui geo` 换完数据会重启面板）。日志里的「dat 文件变了」只说明重建过，不说明拿到了新内容。
  - 两个缓存都**只按闲置时长淘汰**（30 分钟，计时器叫醒；醒来时还有在用的条目就改到它到期时再醒），**不按条目数淘汰**：在用的条目每个周期都会取到，按数量踢掉只会让下一轮原样重建、尖峰回来。建不出来不缓存。每次真正构建记一条 Info（`地区限制：地区匹配器已构建（代码）…` / `路由审计：小规则匹配器已构建（原因）…`），生产上反复出现就是缓存没起作用；唯一的例外是升级前只有 tag 的旧格式地区代码，它们按设计每次重建、不记日志。访问日志关掉之后缓存里的条目照样到期，但异常扫描的计划仍攥着它们（计划只在代次或规则变了时重建，改动前同样如此）。`TestWarmAuditRoundForcesNoGC` 在关掉自动 GC 的情况下数强制 GC：预热后一整轮审计 + 异常扫描（含代次推进后的计划重建、地区判定、抢先命中归因、常驻的大匹配器）必须是 0 次。
- **小机器预算（实测）**：规则合并后条目数 ≤ 20000 为小规则（匹配器取自上面的 `smallMatchers`，与异常扫描的计划共用），超过为大规则（匹配器取自上面的常驻槽，任一时刻至多一个存活）；每条规则最多展开 50 个用户、每用户 5 个出站。`TestAnomalyScanLargeGroupFootprint`：10 万条域名 + 1 万条日志扫一次大规则，堆峰值增量约 80 MB（实测 78.9~81.4 MB，扫描前约 1.8 MB）、耗时约 0.15 秒，断言上限 100 MB，不要放宽。**后台全量验证（`VerifyAll`）同一口径**：大规则的组条目在该规则判定完即释放（`releaseLarge`，同时放手常驻槽的租约），一轮内同一时刻至多一个大匹配器存活——按组序列各缓存一个的话，几条大规则一轮就要几百 MB。`TestVerifyAllLargeRulesFootprint`：两条各 10 万条域名的规则 + 2000 条日志跑一轮，堆峰值增量约 72~79 MB（多次实测峰值 74.2~81.1 MB，验证前约 1.8 MB；按组序列各缓存一个匹配器时为 125.5 MB）、耗时约 0.25 秒，断言上限 100 MB，不要放宽。有多个不同组序列的大规则时常驻槽只留最后用的那一个，其余仍会每轮重建（与改动前相同，不更差）。
- **前端**（`web/assets/js/util/routing-audit.js`）：规则列表与侧栏每 60 秒轮询 `/aui/routing/rule/audit`（只读缓存，页面隐藏时暂停），最近一次成功拉取距最近一次尝试/失败 ≥ 120 秒（即连续两轮失败，约 2 分钟没刷新）则图标改灰「状态未更新」——阈值必须 ≤ 两个轮询周期，否则要到第三轮才会改灰。保存后的现场验证返回 `pending` 或 `busy`（后台审计正占着 `verifyMu`）时，12 秒后自动再验一次，仅一次。流量走向图的「实际去向」节点把默认出站的几种写法折叠成一个，`routing.html` 里的 `DEFAULT_LABEL`/`NO_MATCH_LABEL` 抄自 `routing_verify.go` 的 `labelDefaultOutbound`/`labelNoMatch`，**两处必须一起改**。

### 入站「需要留意」摘要（`web/service/inbound_attention.go`）

`POST /aui/inbound/attention/summary` 只读，给出：停用入站的原因（`expired` / `traffic` / `manual`，到期优先，与 `DisableInvalidInbounds`、`ResetDueTraffic` 同口径）与超额停用的自动恢复时刻（下一个重置时刻，那之前就到期的为 0）；启用入站是否 7 天内到期；配了地区限制的启用入站近 24 小时被地区规则拦下的连接（复用 `geoBlockMatcher`，允许集内来源进黑洞不算；每个来源带多数票省份与 `coexist`/`travel` 标注）；地区规则降级状态 `geoDegraded`、活动通行证 `regionPass`、自动出差放行最近一次非空闲判定 `autoTravel`、7 天内的自动设置 `autoRegion`（首次设置或长住改地区，带原来的地区 `prevRegions`；没有「待确认」）、生效中的暴涨限速 `throttle` 与端口冲突 `portConflict`。**地区拦截、自动设置、通行证这三部分是附属的**：某一块读不出（访问日志关闭、库出错）只缺那一块并记日志，读不出入站列表或时区才整体返回 error——曾经任何一块出错都让整个摘要失败，侧栏和列表上的提醒一起消失（`TestInboundAttentionDegradesWhenOptionalPartsFail`）。前端 `web/assets/js/util/inbound-attention.js` 是给四个带侧栏页面共用的 mixin（5 分钟一轮、页面隐藏时暂停），侧栏「入站列表」的提醒点 = 7 天内到期、地区拦截、地区规则降级或端口被占用的启用入站数（口径在 `alertCount`，`common_sider.html` 的文字不逐项列举，免得加了新原因又过时）；入站列表的「到期与风险」卡从「中」风险起算，并计入地区拦截、降级与端口被占用（`dueSummary`，与提醒点同口径：管理员顺着红点进来，卡片上要对得上数）。暴涨限速是系统已经自动处理的状态，两处都不算。

### 访问日志采集进度（`web/service/accesslog.go` 的 `Collect`）

读取 `bin/access.log` 的偏移持久化在**访问日志库**的 `AccessLogCursor`（单行，带文件首行作为身份），与本批日志**同一个事务**提交，提交成功才推进 `Tailer`（`Peek` → `storeWithCursor` → `Commit`）。修复前偏移只在内存：面板每次重启（`a-ui.sh` 的 geo 定时更新每两天 04:00 `systemctl restart`）都把整份文件从 0 重导一遍，线上积了十几万重复行；且先推进再写库，`database is locked` 时那一批直接丢失。重启时首行对不上或文件比偏移短就从 0 读（宁可重复不丢）；进程内首次恢复失败则这一轮不读、下一轮重试。控制面入站（`xray.APIInboundTag`）的记录是面板自己的 gRPC 轮询，采集时直接丢弃。

### 访问日志采集的两道上限与解析（2026-11-09）

- **两道上限**：追平（读完所有完整行）之后才按 16 MB 常规截断；任何出口（含磁盘将满、库写失败、恢复进度失败）超过 64 MB 兜底截断并告警。落后时一次调用最多连读 16 轮。磁盘将满时读过即弃再截断。改动前这些失败路径都跳过截断，`bin/access.log` 能一直长到磁盘写满，连主库的流量累加也一起失败；而截断又不看有没有读完，积压的行被成批丢掉。
- `ReadAfter` 用 `time >= ? AND (time > ? OR id > ?)`（绑定参数下 `OR` 的写法会让索引失效）；新增 `idx_access_logs_inbound_time (inbound_id, time)`，单列 `inbound_id` 索引保留给分页。
- 解析：`rejected` 行（目标为空、没有 detour）一律丢弃；方括号必须紧跟在目标后面（原因里带方括号的 IPv6 地址曾被当成入站名）；http 代理入站的目标归一成 `host:port`（默认端口与核心一致），`Network` 留空。
- **共享检测的小时行**：每小时第一次采样先读一次库里本小时已有的行打底（也占 50 行名额），写库成功 ack 之后才算落库，收尾写入保留一小时、每轮重发。改动前面板进程重启后同一小时的行被重启后的累计值覆盖（上午 59 分钟的用量只剩 30 秒），写库失败的那一轮再也不会重写。
- **域名统计**每桶每类（域名 / IP 字面量）最多 200（小时桶）/ 500（日桶）个目标，已有的照常累加，超出部分并进 `domain = ""` 那一行（榜单不列、计量池不选）。不把 IP 折成网段：下钻按子串查访问日志、IP 计量规则按精确 IP，折了都会坏。**聚合事务的第一句必须是写**（先推位点、再读已有行、再写桶，`Aggregate`）：以读开头的延迟事务升级成写时，只要别的连接正持有写锁，SQLite 就直接报 `database is locked`、不等 busy_timeout，而用量库的共享检测采样、共享风险快照与它同一时刻触发。v1.48.0 把封顶要读的已有行放到事务开头之后，生产机上三分之一的轮次整轮作废（2026-11-12 修复，`TestAggregateWaitsForAnotherWriterInsteadOfFailing`；位点与桶一起回滚由 `TestAggregateRollsBackTheCursorWhenABucketWriteFails` 守着）。同库新增读后写的事务同理。
- **IP 库源地址留空 = 不加载**（`Load` / `setDB` 守卫；`Enabled == nil` 只给测试替身用），设置保存时当场卸下或从磁盘装回，由 controller 置重启标志。改动前界面显示「未启用」的源照样参与地区允许集与多数票。`DB()` 刻意不读设置（每查一个 IP 都要走它）。

### `util/link` 包

移植自 3x-ui（`internal/util/link/`，GPL-3.0，与本项目同许可），负责把分享链接解析成 xray outbound。零第三方依赖，自带测试。支持 vmess / vless / trojan / ss / hysteria2 / wireguard，**socks 是本项目自行补充的**（`socks.go`）。文件头保留了来源声明，从上游同步更新时注意不要覆盖掉 `socks.go`。

## 流量自动重置

每个入站可以选一种重置周期，到点把 `up`/`down` 清零（`web/service/traffic_reset.go`、`web/job/traffic_reset_job.go`）。`model.Inbound` 为此加了三列，默认值全是零值，所以 **AutoMigrate 给老库加上它们之后，没有任何入站会被清零——升级后行为零变化**。

- `TrafficResetMode` — `TrafficResetOff`(0) / `TrafficResetMonthly`(1，每月 1 号 00:00) / `TrafficResetBillCycle`(2，按订阅周期，精确到时分)。
- `DisabledByTraffic` — 标记「这次停用是因超流量」，写入方只有 `DisableInvalidInbounds`（置 true）、`RenewInbound` 的提前续费且用量已用完（置 true，见下）、`UpdateInbound`/`RenewInbound`/一次成功的重新启用（置 false）。`UpdateInbound` **只在启用状态被改动或保存后为启用时**才清它：只改备注、限速等其他字段时保留（修复前任何编辑都清掉它，入站悄悄失去下个周期自动恢复的资格）；要让超额停用的入站保持停用，先启用再停用一次。列表上的停用原因与自动恢复日期由只读接口 `POST /aui/inbound/attention/summary`（`InboundAttentionService`）给出，标记本身仍不下发、不可提交。
- `LastResetAt` — 上一次清零对应的**周期时刻**，不是执行时刻。

后两列 `json` 与 `form` 标签都是 `"-"`：**它们是服务端状态，既不下发给前端也不接受前端提交**。让浏览器能改 `DisabledByTraffic`，一个被管理员手动停用的入站就能被伪造成「因超流量停用」、下个周期自己活过来；能改 `LastResetAt`，把它置 0 就能让下一轮任务立刻清一次流量、绕过流量配额。两条绑定路径各有一条回归测试（`web/controller/inbound_traffic_reset_test.go`）。

**编辑表单从不写 `up`/`down`，`enable` 与 `autoTravel` 按页面打开时的值三方合并**（`InboundEditBase` / `UpdateInboundFrom`）。入站列表只在打开页面和自己操作之后刷新，而流量任务每 10 秒在累加用量、到期 / 超流量任务改 `enable`、总开关接管改 `autoTravel`：整行写回会把用量倒回去（超额被停的人被放回来、周期重置后又被旧用量停掉）、把接管悄悄撤销。前端在打开编辑框时记下 `enableBase` / `autoTravelBase` 一并提交，服务端只在提交值与它不同（管理员确实改了）时写入，否则保留库里此刻的值；没带 base 的请求（升级前打开的页面）按请求值写。**合并（`mergeInboundEdit`）做两次**：校验之前用读到的那一份，写入时在事务里按此刻的行再合并一次再 `Save`——校验要跑一次真实 xray（几百毫秒到几秒），这期间流量任务累加的用量、到期 / 超流量任务的停用、周期重置都会被快照整行写回盖掉（`TestUpdateInboundKeepsChangesMadeDuringValidation`）。列表上的启用开关走 `POST /aui/inbound/enable/:id`（只改 `enable`），「重置流量」走 `POST /aui/inbound/resetTraffic/:id`（只清用量；只因超流量停用、还没到期的随之拉回，与周期重置同口径，不碰 `LastResetAt`）。注意 `web/inbound_model_test.go` 的既有不变量要求 `model.Inbound` 的每个 json 字段在 `models.js` 的 `DBInbound` 里有同名属性——标成 `json:"-"` 正是让它跳过这两列的方式，**不要为了让那条测试通过而把它们加进前端模型**。

五条不变量：

- **判定用「上次重置时刻 vs 本周期重置时刻」，不是「今天是不是重置日」。** 任务每分钟跑一次，重置日当天不会重复清零；面板停机几天后重启，第一次跑会把漏掉的那一次补上。
- **订阅日连同时分在运行时从 `ExpiryTime` 推导，不存快照**（`resetScheduleFor`）：7 月 10 日 15:30 到期就是每月 10 号 15:30 重置（2026-12-30 之前固定 00:00）。同一天内清过一次就算本周期已清（`resetDone`）：旧版本留下的 00:00 记录升级后不会在当天 15:30 再清一次；因此换成按订阅周期时 `LastResetAt` 记上一个重置时刻而不是此刻，否则当天稍后那次会被跳过。续期可能挪动到期日（7 天、自定义日期），存了快照的话重置日不会跟着变，而「订阅周期」这个名字要求它跟着变。代价是重置日与到期日绑定，分不开；1 月 31 日续一个月到 2 月 28 日，此后重置日就是 28 号。
- **买几个月就给几份流量**（`TestRenewMonthsAlwaysGivesExactQuotas` 逐日扫一整年）。靠三条一起成立：续期预设按自然月（`RenewTerm.Months` / `addMonths`，不用 `AddDate`；前端预览 `DateUtil.addPanelMonths` 同口径），日号不漂移；按订阅周期时**与到期重合的那一次不重置**（`dueResetInstant`），「自动恢复时刻」同口径；提前续费**保留用量**、等原重置时刻再清（`planRenewal`），已用完的保持停用并标 `DisabledByTraffic`。其余两种模式续期照旧当场清零。
- **日号超过当月天数时取当月最后一天**（`resetSchedule.in`）。31 号订阅的用户在二月，`time.Date` 会把 2 月 31 日归一成 3 月 3 日，重置时刻悄悄跑到下个月，表征只是「某几个月不清零」，没有任何一层会报错。同理回退一个月**不能用 `AddDate(0,-1,0)`**：它作用在已经钳制过的 4 月 30 日上会回到 3 月 30 日，而正确答案是 3 月 31 日（`previousMonth` 显式回退）。
- **切换模式时把 `LastResetAt` 顶到当前**（`UpdateInbound`）。否则从「按订阅周期(28 号)」改到「每月 1 号」会立刻触发一次计划外的清零：上次重置停在 8/28，而 9/1 这个新周期点已经过去。模式没变则不顶，否则每编辑一次入站就把周期往后推一次，重置永远轮不到。日程的其他变化同样不能凭空造出一次清零（`raisedResetFloor`）：订阅周期的日号随到期时间变了（编辑、续期）、面板时区换了（`UpdateAllSetting` → `RaiseResetFloorsForTimeZone`）时，只要旧日程下本周期已经清过，就把 `LastResetAt` 顶到新日程的本周期时刻；日程没变、或旧日程下本周期的重置已经到期还没跑（每分钟一轮，或面板刚停过机）时不顶——那次是该清的（`TestEditWithoutScheduleChangeKeepsDueReset`）。

「按订阅周期」+ 无到期时间是非法组合，`checkTrafficResetMode` 在 `AddInbound`/`UpdateInbound` 两处都拒绝——存下来静默地永不生效比报错难查得多。前端会在到期时间为空时禁掉那个选项并给出提示，但**那不是防线**，请求可以直接构造。执行期还有第二道：`resetScheduleFor` 返回 `false` 时整条跳过并记 `logger.Warning`，挡住直接改库或将来某条新写入路径留下的脏数据。

只有**重新启用**才置重启标志（`TrafficResetJob`）：单纯清零 `up`/`down` 不进 xray 配置，白置标志只会让那个 10 秒的消费任务空跑一次。重置也不影响用量图表——历史桶记的是「某小时用了多少」，与累计计数器语义无关（见下一节）。

## 用量历史与图表

入站列表的展开行、系统状态页底部各有一张分时用量图。设计文档在 `docs/superpowers/specs/2026-09-04-traffic-history-design.md`。

**采集**复用 `XrayTrafficJob` 每 10 秒已经拿到的增量（`reset=true`，取完 xray 侧清零），在 `InboundService.AddTraffic` 累加进 `inbounds.up/down` 之前先记一份（`TrafficHistoryService.Record`）。不走「读累计值做差分」那条路：差分方案里，一次正常的「重置流量」和一次数据损坏长得一模一样。这也意味着**历史桶不受重置流量影响**——重置清的是累计计数器，历史记的是「某小时用了多少」，两者语义无关。

**数据**落在独立的 `/etc/<name>/<name>-traffic.db`（`config.GetTrafficDBPath()`，`database.InitTrafficDB`），与访问日志同样的分库理由：高频写入不该和面板的普通操作抢主库那把 SQLite 写锁。一张表（`model.TrafficBucket`）两级粒度（`Granularity` 字段，`GranularityHour`/`GranularityDay`）：小时桶与日桶**各自独立累加**，日桶不由小时桶汇总而来——汇总方案要处理「小时桶已被清理但日桶还没算」的补算逻辑。零增量不写行，图上的 0 由服务端补零。10 个入站跑满保留期约 1~2 MB。

**桶按面板设置的时区对齐**（`SettingService.GetTimeLocation()`，`model.AlignHour`/`AlignDay`），不是 UTC。UTC+8 下按 UTC 切日，看到的「某天用量」会整体错位 8 小时，且不报任何错。

**改时区后的后果比「交界处错一天」严重得多。** `History`/`Overview`（`web/service/traffic_history.go`）用 `bucket_start` 精确相等去 join `buildSlots` 按**当前**时区重算的刻度，旧桶按当时时区对齐、不会跟着改——两个集合在整小时时区切换（UTC ↔ Asia/Shanghai ↔ America/New_York 这类）下**不相交**：改动前的日桶全部落不到新刻度上，「1 年」档历史数据整体消失；改到/改离半小时或一刻钟时区（Asia/Kolkata、Asia/Tehran 等）连小时桶也全灭，24h/7d/30d 一并清空。`Overview` 排 Top N 的聚合查询不受对齐约束，错位的行照样能把入站顶进 Top 12，管理员看到的是十二条平的 0 线，观感像图坏了。数据没丢，保留期内随新数据自愈。刻意不做补偿——重切历史桶需要早已聚合掉的原始秒级数据，估算等于用假数据覆盖真数据。设计文档 §3.3/§8 有实测数据。

三条不能弱化的约束：

- **删除入站必须连带删除它的桶**（`TrafficHistoryService.DeleteByInbound`，接在 `InboundService.DelInbound` 里），另有 `TrafficCleanupJob`（每小时一次）里的 `PruneOrphans` 兜底。SQLite 会复用自增 id，残留的桶会绑到下一个建出来的入站上，那时引用不再悬空，图会渲染得非常合理，只是画的是别人的数据。
- **清理条件必须带 `granularity`**。两级各有各的保留天数设置项（`trafficHourRetentionDays` 默认 30、`trafficDayRetentionDays` 默认 365），不带的话一次「清理小时桶」会把日桶一起删掉，长期趋势图静默变空。
- **写用量历史失败只告警、不阻断 `AddTraffic`**。`inbounds.up/down` 是限额与到期判定的输入，它停止累加的后果（用户超额不被停用）比图上少一段曲线严重得多。

**前端**用 Chart.js v4.5.0 UMD（`web/assets/chart.js/`，MIT），只在 `inbounds.html` 与 `index.html` 单独引入，**不在 `common/js.html`**——那是所有页面共用的，登录页不该白下载这一份体积不小的库。两个页面共用 `web/assets/js/util/chart-util.js` 里的 `trafficChartOptions(maxTicksLimit)`：两张图除了 x 轴刻度上限（入站页传 12、系统状态页传 14）之外配置完全一致，不各自定义一份——分开定义迟早会分叉，而分叉后两张图的观感差异不会有任何东西提醒你。展开行里的 canvas 必须在 `$nextTick` 里取（`expandedRowRender` 是动态渲染的，指令执行时元素还不存在），折叠时必须 `chart.destroy()`（Chart 实例持有 canvas 引用与 resize 监听，不销毁的话反复展开折叠会一直累积，页面开几小时就会明显吃内存）。系统状态页的图**不挂进那个 2 秒的状态轮询循环**（`index.html` 的 `mounted`）：数据一小时才变一次。

服务端负责补零、对齐刻度、格式化 x 轴标签、排序 Top N，前端只管画；`top` 的上界钳制在 controller（`InboundController.getTrafficOverview`，1~50，越界回落 12）——controller 是不可信输入的边界，请求体里一个失控的数字不该让 service 拉出远超所需的系列。**标签在服务端格式化**是因为时区也在服务端：让浏览器自己格式化，访问者所在时区一变，图上的时间就和面板设置的时区对不上了。

## 按来源 IP 的分时段用量

入站展开行里每个来源 IP 的用量列，窗口由展开行顶部那个时间范围下拉决定（今天 / 昨天 / 近 24 小时 / 近 3、7、14、30 天 / 近 1 年 / 本月 / 上月 / 自定义日期区间）。这个下拉是共用组件 `range-select`（`web/html/xui/component/range_select.html`），系统状态页的流量概览也用它；档位名与 `ParseWindow` 一一对应，认不出的档位会被服务端静默回落成「今天」，两边改一处必须改另一处。设计文档在 `docs/superpowers/specs/2026-09-10-per-ip-usage-window-design.md`。

**数据复用 `InboundIPHour`（共享检测那张表）的 `ActiveUp`/`ActiveDown` 两列**，不是新表。`ActiveBytes` 保留为独立累加的字段、**绝不能改成两列之和**：它是并存判定的门槛判据（`coexistMinActiveBytes`），而升级前写入的行两个新列恒为 0，改成计算值会让那批历史行的判据当场失效，共享检测的结论在升级瞬间整体改变而界面上没有任何提示。这张表因此有了第二个消费者，两者对采集门槛的要求方向相反（并存判定要过滤噪声，用量统计希望不漏），冲突一律以并存判定为准。

**按来源 IP 的用量永远对不上入站总量，这是物理约束不是缺陷。** xray 的 Stats API 只有 `inbound`/`outbound`/`user` 三类计数器（`xray/process.go` 的 `parseTraffics`），没有来源 IP 维度，所以按 IP 的用量只能来自内核连接表——那是 TCP 载荷字节（`tcpi_bytes_received/acked`），含 TLS 记录层与 WS 帧开销，与 xray 统计的应用层字节差 5~15%；**无 TLS、无传输层的入站（socks / http 裸代理）两边应当只差几个百分点**，差距远超这个量级就是采集出了问题，不是口径差。剩下的系统性偏小来自两条刻意保留的门槛：单个 IP 某小时活跃不满 60 秒**且**字节不满 `coexistMinActiveBytes`（1 MB）则整段丢弃、不跨小时结转；单入站单小时 50 个 IP 上限。**界面上那条列头 tooltip 是这个约束的唯一出口，不要因为觉得啰嗦而删掉它**——删掉之后管理员对不上账时没有任何解释来源。

**采集链路曾经几乎整个失效，修复后有三条不能退回去的约束**（生产实测：一个 socks 入站当天合计 16 GB，分项只有 140 MB）：

- **常驻采样周期必须不大于 `onlineMaxSampleGap`（10 秒）。** 并发判定在无人设额度时一次都不采，页面轮询只在管理员开着展开行时才有，此前唯一常驻的是 30 秒的共享采样——每一轮都超过 10 秒门槛，只重建基准、不出字节，`lastActiveAt` 永不刷新，来源 30 秒后被判闲置、连观测都进不了累加器。分项里只剩「管理员开着页面那段时间」的流量，**共享检测的活跃时长也同样收不到**。现在由 `OnlineSampleJob`（`cron.Every(service.OnlineSampleInterval)`，5 秒）独立采样，`TestOnlineSampleIntervalWithinBaselineGap` 守着这条不等式。
- **字节记账与「实时网速」解耦。** `onlineTracker.pending` 按连接 cookie 差分、按轮累加、不看 10 秒基准，也不随 IP 断开而清零；共享采样每 30 秒 `drainPending` 一次，交给累加器的是**增量**（`sharingObservation.Up/Down`）。改动前给的是 tracker「本次在线期间」的累计值、在累加器里做差分：IP 一断开累计值归零，重连后涨回旧值之上时断开前那段被吞掉，cell 新建那一轮还只能当基线。采样时刻不在线或被判闲置、但这 30 秒里传过数据的来源走 `BytesOnly` 观测：不加活跃时长，先进暂存（`sharingLoose`，不占 50 行上限，防扫描挤掉真实用户），攒满 1 MB 才建行落库——这类行的 `ActiveSeconds` 可以是 0。
- **连接关闭时的尾段字节靠内核销毁通知补**（`netdiag.WatchClosed`，订阅 sock_diag 的 `SKNLGRP_INET{,6}_TCP_DESTROY` 多播组，需 root 与 Linux 4.9+）。连接表只列 ESTABLISHED，两次采样之间建立又关闭的短连接一个字节都看不到。`OnlineService.StartCloseWatcher` 用 `sync.Once` 保证进程内只有一个订阅——SIGHUP 重建 `Server` 时再起一个会让每条连接被记两次账。销毁通知可能插在「读连接表」与「拿锁更新」之间，`onlineTracker.closed` 记住已按终值记过账的 cookie 一分钟，期间连接表里再出现它一律跳过，否则终值 > 表里旧值会被 `deltaBytes` 当成回退按全量再计一次。反方向同样要防：连接表只列 ESTABLISHED，一端先关的连接会先在 FIN_WAIT2 / CLOSE_WAIT 里从表上消失、过一阵才销毁，所以消失的连接的基准要在 `onlineTracker.gone` 里留 10 分钟（盖住 `tcp_fin_timeout` 与 xray 的 `connIdle`），销毁通知按它算尾段——一消失就丢基准的话，整条连接会被记两遍，分项**超过**入站合计（`TestPerIPUsageLongConnectionClosingSlowlyIsCountedOnce`）。订阅失败只记一次日志、10 分钟重试，连接表那条路径不受影响。

改造的代价：共享检测从此真正收到数据，升级后部分入站的风险状态会离开「学习中」；`ActiveBytes` 的语义不变（本小时该来源的字节），只是不再系统性少算。

**窗口翻译与全部钳制在 `service.ParseWindow`（`web/service/traffic_window.go`），controller 只负责调用。** 五类钳制：认不出的档位、不可解析的日期、`start > end`、跨度超 366 天、`End` 超过现在，一律钳制不报错。controller 不得自己解释其中任何一个入参——两处各写一份迟早漂移，而漂移之后界面上的「今日」和测试里的「今日」不是同一段时间，没有任何一层会报错。

**`TrafficHistoryResult.Total` 是 `Points` 各点之和，不是一次独立的 SQL `SUM`。** `History` 用 `bucket_start` 精确相等去 join 按当前时区重算的刻度，而独立 `SUM` 不受对齐约束——管理员改过时区之后会出现「图是一条平的 0 线、数字却有值」，那是最难解释的一种不一致。

**展开行的表格语义是「窗口内活跃过的来源 IP」，不是「当前在线」。** 只列在线的会让「近 30 日」这种窗口漏掉大半来源，而表格渲染得完全合理——那对「是不是被共享了」给出的是反向误导的答案。在线的排前、离线的排后，两者不混排；每组内部按「上线时间」列实际显示的那个时间（在线行 `firstSeen`、离线行 `lastSeen`）从近到远排，同一时刻保持服务端给的次序（`recomputeMerged`）。离线行的连接数与实时网速显示 `—` 而不是 0。

**新接口 `/aui/inbound/ipUsage/:id` 刻意不并进 `/onlines/:id`**：后者每 2 秒轮询一次且按展开的入站数逐个请求（`inbounds.html` 的 `syncOnlineTimer`），并进去等于每 2 秒对一张 30 天的表做一次聚合查询再乘以展开的入站数。

**系统状态页的总览图也走 `ParseWindow`**（`InboundController.getTrafficOverview` → `TrafficHistoryService.OverviewWindow`，与展开行的 `HistoryWindow` 共用 `windowGranularity` 选粒度），两个页面因此是同一套时间语义。新增的 `24h` 是唯一的滑动档（`AlignHour(now)-23h` 起的 24 个小时桶），其余都是日历窗口；`Overview` 聚合必须带 `bucket_start < end` 上界（`overviewForSlots`），否则「昨天」「上月」这类已结束的窗口会把窗口之后的桶也算进 Top N 排名（`TestOverviewWindowExcludesBucketsAfterWindowEnd`）。旧的 `TrafficRange` / `rangeSpec` / `Overview` / `History` 已没有生产调用方、只剩测试在用，可以连同对应测试一并退役，这次没动。

## IP 归属地库（四个源）

`ipdbSourceList`（`web/service/ipdb.go`）注册了四个离线源，全部转成 `util/ipdb` 的统一紧凑格式（`AUIPDB01`，运行时约 2~4 MB/源），零第三方依赖：

| 源 | 解析器 | 默认 | 凭证 | 许可 |
|---|---|---|---|---|
| ip2region | `util/ipdb`（文本） | 启用 | 无 | Apache-2.0 OR MIT |
| 纯真 IP 库 | `util/qqwry`（qqwry.dat） | 启用 | 无 | — |
| IP2Location LITE DB3 | `util/ip2location`（CSV in ZIP） | **留空** | 每人自己的 token | 需署名，**禁止再分发** |
| DB-IP City Lite | `util/dbip`（csv.gz） | **留空** | 无 | CC BY 4.0，需署名 |

**后两个源默认留空（= 不启用），这是「升级后行为零变化」，不是遗漏。** 启用要多下几十 MB、多占 3~4 MB 磁盘，还会改变判定与地区限制的放行范围（见下），该由管理员自己决定。IP2Location 另有硬性理由：下载要管理员自己在 ip2location.com 注册后取得的 token，内置一个共用的会被上游按 account sharing 封号，而它的许可也禁止把数据打进发版包。

**`ipdbSourceList` 的顺序不能改，依据是「兜底率」而不是「一致度」。** 实测四个源把中国段判为广东省的比例是 **9.7% / 11.8% / 18.0% / 27.2%**（顺序同上表）——后两个在把判不准的段大批兜底到广东，而真实分布约 10~15%。`selectNetworkMeta` 取第一个给出非空省份的源，所以把它们排到前面，那批兜底值会顶掉前两个源的判定，界面上完全看不出来。一度按「与其余三源的平均一致度」排过序，那是**错的**：纯真与 IP2Location 的两两一致度高达 93.4%，更可能是它们共享上游或共享同一种兜底策略，而不是它们都对。

后两个源的价值是**旁证与兜底**，不是更准：实测四源省级两两一致度在 75%~93% 之间，**城市级只有 30%~42%**，没有哪一个是权威。约 9.6% 的中国段样本只有单个源有数据，那部分是净增量。

### 拉丁名映射表（`util/ipdb/latin_*.go`）

两个新源给的是拉丁字母的国家/省/市名，必须在**落库前**归一成与 ip2region、纯真完全同形的中文，否则跨源比较全部失效。三张表都是**生成的**，重新生成时注意各自的判据：

- **国家**：沿用上游的英文名（`Australia`），**不翻成中文**——ip2region 对境外段本来就用英文名，翻了反而与它判成分歧。`countryByCode` 是从 IP2Location 的 `country_name` 列直接提取的 245 条；DB-IP 只给国家码不给名字，这张表是它唯一的国家名来源。
- **`CN`/`HK`/`TW`/`MO` 四个码统一折叠成 `ChinaCountry`**：ip2region 把港澳台放在「中国 | 香港特别行政区」这一层，而两个新源用独立国家码。不折叠的话这七万多个段会被当成境外段、省份整个丢掉，地区限制里选「香港特别行政区」时它们一票都不贡献。
- **省**：两个源的体系不同，**必须都收**——IP2Location 用官方罗马化（`Nei Mongol`/`Xizang`/`Guangxi Zhuangzu`），DB-IP 用英文惯用名（`Inner Mongolia`/`Tibet`/`Guangxi`）。
- **城市**：键是 **(省, 拉丁名) 二元组**，因为拼音丢了声调字形（`Fuzhou` 在福建是福州市、在江西是抚州市；`Taizhou` 在浙江是台州市、在江苏是泰州市）。判据是**拼音翻译**（在 ip2region 同省的中文城市里找读音最接近的，多音字取全部读音），**不是统计共现**——用过统计，它学到的是两个源的分歧而不是译名：IP2Location 把吉林省一批段标成 `Jilin`、ip2region 说那些段在长春，于是 `Jilin` 被翻译成了「长春市」。采纳门槛是「最高分 ≥ 0.65 且领先第二名 ≥ 0.12」，两条缺一不可：只看最高分会让短串撞上巧合匹配（`Gaotang`→枣庄市），门槛提到 0.7 又会误杀少数民族语与历史转写（`Hohhot` 0.67、`Ordos` 0.62、`Harbin` 0.92，它们本来就不是汉语拼音）。

**翻译不出来的城市一律留空，绝不原样存拉丁名。** DB-IP 的城市字段里混着大量街道与区级地名（`Jinrongjie`/`Wanghailou`/`Youyilu`），它们既不是地级市、也无法从字面推回上级市；原样存入会让 `sameLocation` 把「Jinrongjie」与「北京市」判成分歧，「存疑」标记对几乎每个 IP 亮起，正是 `city_name.go` 记的那个已经修过的坑。当前表覆盖两个源中国段约六成的行。城市**不进画像键**（`profileKeyOf` 已有的约定），所以城市留空只影响展示，不影响共享检测。

### 地区限制的两种合并口径

`regionMatchMode`（int，默认 0）选择 `buildGeoPlan` 拿到的 CIDR 来自哪个口径，切换点是 `regionCIDRSource`（`web/service/geo.go`）——做成适配器而不是给 `buildGeoPlan` 加参数，那样每个调用点和每条既有测试都要跟着改。

- **0 = 并集（默认）**：`Multi.CIDRsOfProvinces`，任一源认同即放行。保持默认的理由见上一节那组地址数——差距只有 1%~18%，而这条路径生成的是**允许集**，收紧的代价是正常用户完全连不上（即时可见的投诉），放宽的代价是地区限制被稀释（慢性且可察觉）。
- **1 = 多数判据**：`Multi.MajorityCIDRsOfProvinces`，逐地址比较「认同数」与「认定属于其他省的数」，**严格大于**才放行。实测收窄 6.6%~32.3%。

**这个实现与朴素共识制（「至少 N 个源认同」）的唯一区别，也是它全部的价值：沉默的源不计入任何一边。** 实测采样单源命中的区间，其余源**根本没有**该 IP 省级数据的占 25%~49%，认定属于别的省的占 51%~75%。前者是数据缺口不是证据——按支持数设阈值（哪怕只要求 2 票）会让「1 源认定江苏 + 3 源没收录」和「1 源认定江苏 + 3 源认定浙江」得到同样的结论，而这两件事完全不同；信息在数票那一步就丢了。

判定是**逐地址**而不是逐段的（扫描线），因为各源的段边界不对齐：同一个段内不同地址的票数可能不同，按段判会让边界上的地址整段跟着放行或拒绝。事件点用 `uint64`——末地址是 `255.255.255.255` 时结束点是 2^32，用 `uint32` 会溢出成 0 把整个区间折叠掉。

`regionCIDRSource` 读设置失败时**退回并集**：读设置失败是个与地区限制无关的故障（库锁、磁盘满），不该由它决定谁能连上。

**省份 → IP 段必须走缓存**（`provinceCIDRCache`，`web/service/geo.go`；`regionCIDRSource` 与 `allowedSetFor` 都经它）。多数票算一次要扫遍四个源约 125 万段并排序，1 核机器上约 0.4 秒，而调用方全是周期性的：自动出差放行每分钟对每个入站算一到数次、并发判定每 30 秒、生成配置（后台审计、规则列表每 60 秒的待生效判断都会生成）对每个地区入站各算一次。2026-11-11 香港生产机（1 核、8 个自动出差入站）每分钟 :14 秒满核 5~6 秒，栈采样 68% 落在 `AutoTravelJob → allowedSetFor → majorityCIDRs`。失效判据与 `idcSnapshot` 相同：`SameSources`（`DB()` 每次新建 `Multi`，按包装指针做键永远不命中），口径进缓存键，省份顺序无关；返回的切片与集合是共享的，**调用方只能读**。新增任何按省份取段的路径都要经 `regionCIDRSource` / `allowedSetFor`，不要直接调 `Multi.CIDRsOfProvinces` / `MajorityCIDRsOfProvinces`。冷启动（面板启动、IP 库每日更新换掉任何一个源）后每种省份组合各算一次，仍有一次性的短暂尖峰。

### 地区限制的降级、出差通行证与自动出差放行

设计见 `docs/superpowers/specs/2026-11-09-region-flexibility-auto-travel-design.md`。只记代码里看不出来的约束：

- **地区规则从不让整份配置失败**（`web/service/geo_degrade.go`）。改动前任一入站的地区出问题（省名对不上、IP 库未加载、写 dat 失败）都让 `GetXrayConfig` 报错，而 10 秒 cron 已先消费了重启标志——整机的到期停用、增删入站全卡住，冷启动时全部入站起不来。现在按入站降级：沿用该 tag 上次成功的允许集（`stale`，冷启动时从现有 `bin/a-ui-geo.dat` 用 `geodat.Decode` 做种子），没有就只锁死这一个入站（`closed`，规则 `a-ui-geo-closed-<id>`，source `0.0.0.0/0`+`::/0`，不引用 dat）。多省的允许集还要逐省对照 IP 库的省份列表（`provinceLister`）：缺了某个省时整组的 `CIDRsOfProvinces` 仍非空，只看是否为空会让放行范围悄悄缩小——有旧允许集就沿用（`stale`），没有就放行剩下的省（`partial`）。**残缺的允许集不能记成 last-known-good**（`plan.Complete`；dat 里它的代码用 `P` 标记，冷启动做种子时跳过），否则下一轮会把它当成「上一次的允许集」沿用。dat 先写同目录的临时文件再改名（`writeFileAtomic`），读也拿 `geoDatLock`：`os.WriteFile` 先截断原文件，磁盘满时留下半截的 dat，降级逻辑解不开它，所有地区入站一起锁死。`buildGeoPlan`（返回 error 的那个）只是给旧测试的严格包装，生成配置走 `buildGeoPlanWith`。**写 dat 失败时的降级原因是固定文字**（`geoWriteFailureReason`：磁盘空间不足 / 没有写入权限 / 见面板日志），原始错误只进日志、同一原因 10 分钟一条：原因进生成指纹，`writeFileAtomic` 的错误里又带着随机的临时文件名，原样带着的话同一个写入故障每一轮都像一次新的生成，每 10 秒置一次重启标志、重算整份配置。
- **降级状态只认核心真的用上的那份配置。** 生成配置的不只是下发：保存时的校验、页面轮询的「待生效」判断、流量走向验证都会生成一份。`Inject` 把每次生成的地区结果（降级状态 + 每个入站的 dat 代码）按配置对象记下（`rememberGeoGeneration`；按 `weak.Pointer` 认配置，不让最近 8 份完整配置一直留在内存里），只有 `RestartXray` 的热应用成功、进程启动、**以及配置与运行中一致的空操作分支**才提交为已生效（`commitGeoApplied`；漏了空操作分支的话，字节相同、只有降级状态不同的生成每一轮都会再置一次重启标志）。`GeoDegradedInbounds()` 返回已生效的；生成结果与已生效的不同时置一次重启标志（同一份结果不重复置），原因消失后（IP 库加载好了、磁盘腾出来了）靠它把恢复后的配置下发下去——改动前生成即改写降级状态，界面上标记没了，核心却还锁着这个入站。`geoBlockMatcher` 按已生效的状态判断：锁死的入站所有来源都算被拦（改动前它建不出匹配器，这些连接全被算成「走错了出站」）；核心还没用上过某个入站的地区规则时退回按 dat 里同一组省份的条目。
- **dat 代码按内容寻址**（`geoDatCode` = `regionTag` + `C` + 内容哈希）。xray 的 IP 集合按「文件:代码」缓存（`common/geodata/ip_matcher.go` 的 `IPSetFactory`），热应用时新规则在旧规则还被引用时建出来、命中缓存，IP 库更新后核心一直按旧段放行；代码随内容变化，缓存天然失效（`TestXrayIPSetCacheCannotServeStaleContent` 在面板进程里用 xray 的匹配器复现并验证）。ruleTag 因此不再嵌 dat 哈希（`a-ui-geo-<id>`），dat 里其它条目的增减不会让配置字节跟着变。写 dat 时保留正在运行的配置与最近 3 次写入引用的旧代码（`writeGeoDatRetaining`，读、合并、写在同一把锁里）：进程重启与校验读的都是这一个文件，一次页面轮询生成的新内容不能把另一份还没启动的配置引用的代码挤掉。写失败时：旧文件里正好是这份内容（同一代码）的入站不受影响，只有同一组省份旧内容的改用旧代码并标 `stale`，都没有的锁死。
- **IP 库更新后置重启标志**（`IPDBUpdateJob` 与 `updateIPDB`，`updated > 0` 时）：允许集按库现算，不置标志的话核心一直用旧允许集。**哪怕别的源失败了也要置**（`afterIPDBUpdate`、`updateIPDB` 先置标志再报错）：前面的源已经换上新库。
- **保存时校验省名**（`checkRegionsUsable`）：只在地区集合真的变了时才查，存量入站改个备注不会被卡住。
- **通行证单独建表**（`model.InboundRegionPass`，主库），不在 Inbound 上：编辑表单整行写回会把它清零或复活。生成期只看 `ended_at = 0`，**不读时间**；到期由 `CheckInboundJob` 调 `ExpireDue` 改库后置重启标志。有效地区 = 存储的 `Regions` ∪ 活动通行证（`effectiveRegions`），`["*"]` 表示暂停地区规则；`model.GenXrayInboundConfig` 的 listen 逻辑只看存储的 `Regions`。删除入站时在 `DelInbound` 的事务里连带删除（SQLite 复用 id）。
- **自动出差放行**（`AutoTravelJob`，1m；`Inbound.AutoTravel` 按入站开启）：判定是纯函数 `decideAutoTravel`，只**放宽**、永远有到期，绝不自动收紧或封禁（那是被否决过的 TOFU）。它与错峰共享数据同形，只靠频率上限压制：家里静默（小时行 ≥1MB 或在线表活跃都算在用）、近 7 天有家的天数、风险等级非 high/severe、每周次数、每月天数、并存结束或**管理员手动收回自动通行证**后的冷却（不冷却的话下一分钟会原样发回去，本地实测踩到过）。这六个阈值与长住改地区天数是设置项 `autoTravel*`（默认 2 小时 / 3 天 / 72 小时 / 10 天 / 3 次 / 7 天，长住 5 天，「面板设置 → 连接限制」），由 `SettingService.GetAutoTravelParams` 读取，单项读不出或越界时回落默认值；`entity.CheckValid` 守着取值范围。被拦来源取自访问日志 `a-ui-block` 行——带路由结果说明已过协议鉴权，扫描器进不来；所以访问日志关闭时无法自动放行。候选省份按多数票取，再用执行同口径的 CIDR 集合（`cidrSet`/`allowedSetFor`）验证。 后来补上的几条：
  - **「家里在用 / 外地在用」只认真的在用**（`liveSignals`）：本次在线已传过 ≥1 MB、且最近 `autoTravelLiveIdle`（2 分钟）内有流量。在线表对第一次见到的 IP 一律记为活跃，一条几百字节的探测连接落在家里的省就能收回出差中的人的通行证，落在两边还会暂停一周；窗口固定、不跟并发限制的闲置超时走（那个可以设成 0，一台常连的电视盒子就会永远算「家里在用」）。
  - **每张通行证的时长不超过本月剩余额度**（`passDurationLeft`，发放与续期都是）：改动前「低于上限就再给一整张」，单张时长设成 30 天时一张就是一整个月。唯一的例外是总开关开着、长住改地区可能成立时的预支（`relocationBorrow`，见下面「长住外地自动改地区」），本月总占用仍封顶在 每月天数 + 长住天数。续期窗口不超过通行证时长的一半，短于一天的通行证不会每分钟续一次。
  - **管理员收回任何通行证（不只是自动的）都触发冷却**；读不出共享风险时不发放、不续期，风险升到 high/severe 后不再续期。收回后的暂停是 max(冷却天数, 单张时长)，**冷却设成 0 也照样暂停**（2026-11-10：改动前挂在「冷却 > 0」上，0 时收回后下一分钟原样发回，只有每周次数挡得住）。
  - **换了地方就换通行证**（`moveOnCandidates`，动作 `moved`、结束原因 `moved`，2026-11-10）：持有自动通行证、它的省此刻不在用（不在线、家里静默时长内没有 ≥1MB 的小时行）、发出已满家里静默时长、观测新鲜，近 10 分钟又有别的可放行省份的来源被拦，**而且那个省此刻发得出通行证**（拿这些候选、去掉生效中通行证跑一遍 `decideGrant`：每周次数、稳定天数、防共享门槛、额度/预支全过）——**同一轮里**以 `moved` 收回旧的、给那个省发新的（`Run` 先收回再 `GrantAuto`）。发不出就保留手上这张：只换不看的话，一个人两台设备分属两个省交替闲置，来回换两次撞上每周次数，旧的已结束、新的发不出，两台都被拦（`TestScenarioTwoDevicesInTwoProvinces`）。收回与发放不能拆成两轮：下一轮的候选按来源 IP 的顺序挑，旧省还有设备在连时会被原样发回旧省。**换回一周内刚换走的省要静默满 12 小时**（`movedBackIdle`）：落在旧省的低流量设备（摄像头）整夜在连时，按 2 小时会把通行证在两省之间来回翻，撞上每周次数时停在哪边就锁死哪边（`TestScenarioLightDeviceLeftInOldProvince`：改之前笔记本在新地方连着 5 天被拦）。为此 `assemble` 在持有自动通行证时也取被拦来源（去掉家里、机房与通行证自己那个省的来源），通行证历史提前读；`SuspectProvinces`（一周的 IP×小时聚合）只在 `moveOnCandidates` 非空、真要试探时才算，与 `decideAutoTravel` 用同一个 `moveOnCandidates` / `passInUse`——不挡的话，另一台设备长期在别的省被拦的人每分钟都要做一次聚合查询。改动前被拦来源只在没有通行证时才读：A→B→C 的人到 C 后被 B 的通行证挡到它到期（实测约 2 天）。短命通行证门槛把 24 小时内以 `moved` 结束的也算上（两个人在两省错开用就是这个形状）；改地区时这个省以 `moved` 结束的通行证与 `expired` 的一样改记 `relocated`。
  - **续期仍是「通行证的省 24 小时内有过实质使用（或此刻在线在用）」**：曾改成「家里静默时长内仍在用」，推演里出差中途歇一天的人通行证就断了，那时「近 7 天在家用过」已不满足、发不出新的，总开关关着时一直被拦到回家（`TestScenarioIdleDayMidTripMasterOff`）。人走了还续的害处由换了地方、家里恢复使用就收回、长住的「人还在那」兜着，剩下的只是出境或离线时多占一点额度。**到期时刻不后移就不报续期**：剩余额度（或预支终点）比续期窗口还短时，算出的到期时刻被钉死，改动前每轮都写一次库、弹窗一直显示「续期」，其实马上就要结束；现在判 idle，原因写到哪一刻为止。
  - 关掉入站的自动出差放行时结束它的自动通行证（`auto_off`），在编辑里清空地区时结束所有通行证（`cleared`，撤销自动设置也是），都在 `UpdateInbound` / `Undo` 的事务里——留着的话以后再设地区它会接着放行。`RevokePass` / `Renew` 同时按通行证与入站 id 匹配（SQLite 复用 id），`Renew` 如实返回是否续上；`grant` 在事务里再确认入站还在、还有地区。
  - 被拦来源的省份用 `enforceableProvince` 校验：多数票的省份在按多数判据合并时不一定包含这个 IP，那时一键或自动发的通行证放行不了它，宁可标成未知。
  - **防共享门槛**（冷却天数为 0 时一起关闭）：共享风险评分对错峰最多给到「中」（`riskNoCoexistCeiling`），挡不住发放，所以发放前再看只有「两个人」才会留下的痕迹——冷却窗口内这个省的来源在家里一段实质使用的**中间**被拦过：被拦那一小时或前一小时家里 ≥1MB，**并且后一小时家里还在接着用**（`SuspectProvinces` / `homeInUseAround`，只在即将发放时按 IP×小时查访问日志；2026-11-11 管理员选定。改动前只看同一小时或前一小时：离家后一两个小时内在外地连上的人——30 分钟快车去邻省、路上手机走流量（地址判在号码归属省）到站连酒店 Wi-Fi——被判「像另一个人」，这个省整个冷却期发不出通行证，整趟被拦，`TestScenarioFastTrainToNeighbourProvince` / `TestScenarioPhoneDataThenHotelWiFi`）。它与「需要留意」的「疑似共享」标注（`classifyBlocked`，仍是同一小时或前一小时）**不再同一判据**：标注看的是最近一次被拦的实时提示，后一小时还没到，套用这个口径会让正在共享的人一直显示成疑似出差，两者不要合并；这个省有 ≥2 张自动通行证发出不到 24 小时就因「家里恢复使用」收回（30 天内 ≥3 张则停 30 天）；30 天内第二次因同时在用而收回则整个入站停 30 天（自动到期，不需要管理员重新打开）。代价：手机流量显示家里省、笔记本同时连外地 Wi-Fi 的出差，以及一周两次当天往返同一个邻省的人，会在冷却期内拿不到这个省的自动通行证；交接班式错峰（号主停下后一小时内外省接着用）与只在号主当天最后一小时重叠的共享，第一条不再挡，只靠短命通行证门槛压制（推演三周：交接班多放行约 2 个晚上、最后一小时重叠多放行约 6 小时，之后这个省停掉，`TestScenarioHandoverSharerIsContained`）。通行证历史因此查 65 天。
  - **无认证的入站不自动放行、不自动改地区**（`inboundRequiresAuth`：socks noauth、http 没有账号、dokodemo-door、shadowsocks 的 none/plain）：扫描器的连接在访问日志里同样是「已接受」，通行证会给扫描器所在的省开一个公开代理；上面已有的自动通行证收回（`auto_off`）。自动设置地区时也不替它们打开自动出差放行。
  - **核心对这个入站的地区规则是锁死的（IP 库不可用）时不发放**（`GeoClosed`）：通行证放不进任何人，只白占次数与天数；锁死时家里的来源也会出现在「被拦」里，候选一律去掉存储地区里的来源（`dropStoredCandidates`）。
  - **观测中断时不发放、不续期、不改地区**（`observationFresh`：`SharingService.Sample` 最近一次真的采到并写进库超过 3 分钟；库没打开不算成功）：采样断了，家里看起来就是「一直没在用」，「家里恢复使用就收回」也触发不了。成功路径在 Linux 才走得到（netdiag），单元测试只覆盖判定与时效。
- **长住外地自动改地区**（`relocation.go`，在 `AutoTravelJob` 里判定，只在总开关 `autoRegionEnable` 开着时）：「家里连续 `autoTravelRelocateDays`（默认 5，0~7，0 = 不改）天没有实质使用、此刻也不在用，外地**恰好一个省**在单省通行证生效期间至少 min(3, 天数) 天有实质使用」（`servedAwayRows`：按执行同口径的 CIDR 集合、只认通行证生效期间被放行的行——被拦的连接只说明外地有人在敲门），且观测新鲜、共享风险读得出且低于「中」（读得出 = 评分已就绪：等级为空串的学习中、降级、引擎版本刚变、没有快照一律不改，`relocationRiskOK`，2026-11-10 起）、入站需要认证、**人此刻还在那**，就在一个事务里把地区比较后写入为那个省、状态行无条件写成 `applied` 并记下 `PrevRegions`。「人此刻还在那」（`stillThere`，2026-11-10）：近 24 小时这个省要有动静（通行证期间被放行的实质使用，或被地区规则拦下的来连——访问日志，`recentBlockedSources`，只在其余条件都满足时才惰性查，读不出时记告警、这一轮不改），别处（别的省、境外、查不到省份的 IPv4 来源，去掉家里与机房来源）最近的动静不能比它晚（按整点小时，同一小时不算离开：手机与笔记本可能分属两个省）。**只看 IPv4**（与 `recentGeoBlocked` 一样）：地区限制下 IPv6 一律被拦、查不到省份，双栈设备人在哪都会留下这种来连，算进「别处」会把真搬过去的人一再推迟（`TestScenarioMoveWithDualStackPhone`）。被拦的来连在这里只用来确认 / 否决人在哪，不算住的天数。改动前 A→B（3 天）→C 的人在 C 时地区就被改成了 B，回家以后被锁在门外、不会自愈；出境、一直没上线同理。**不要求此刻还有生效中的通行证**：额度先用完、通行证没撑到第 N 天的人，第 6 天起「近 7 天在家里用过」也不满足了，改动前从此一直被拦（出差超过 N 天先改过去、回家再改回来，两次就占掉 9 天额度，同月再搬家就会碰上）。生效中的自动通行证必须就是那个省（传进来就以 `relocated` 结束，比较后写入：管理员刚收回了就让路）；生效中的是手动通行证不改；这个省最近一张通行证被管理员收回过也不改。以 `relocated` 结束的、以及判定窗口里这个省到期后被改记成 `relocated` 的自动通行证**不占本月额度**（`autoDaysThisMonth` 不计）。**30 天内只自动改去一个新省**（状态行 `RelocatedAt`；搬回 `PrevRegions` 不刷新、不受限）：把账号一个接一个转给外省的人，每次在网络层都和搬家一样。改动前自动出差放行把搬家当成出差：额度用完后外地被一直拦着（重新发证要求近 7 天在家里用过），不看后台的管理员面前用户第 10 天起就再也用不了。代价（管理员选了全自动，知情接受）：搬家与「把账号转给外省的人」在网络层同形，改地区会把接手者的省合法化。**额度不够撑到判定点时预支**（`relocationBorrow`，2026-11-10 管理员选定）：长住改地区对这个省可能成立时（总开关开、长住天数 > 0、入站没排除、需要认证、风险已就绪且低于「中」、这个省最近一张通行证没被收回、没触 30 天限制；`AutoTravelService.Run` 读到状态行后才交给判定），发放与续期的时长可以超出本月额度，给到「家里静默满 N 天」「这个省攒够 min(3, N) 天（按此后每天在用估算）」「之前待过的别的省滑出 N 天窗口」三者最晚的那一刻再加 1 小时（长住要求窗口里只有一个省被放行过，家里→B→C 的人要等 B 滑出去），本月总占用封顶在 每月天数 + N 天，额度用满时也照样发；别的省在这个省开始用之后还被放行过（两地交替：通勤或两个人）不是搬家，不预支；判定点已过（条件都满足却没改成，多半是人不在了）不预支。改了地区后这些天照常退回；人提前回家没改成时才真的多占。改动前本月只剩 1~2 天额度时搬家：通行证只给到剩下的额度、在新地方攒不够 3 天，之后先因额度满、再因「近 7 天在家用过」不满足被一直拦着，下月也不恢复。所以整号转给外省的人，每月天数上限挡不住，靠「30 天内只改去一个新省」。`entity.CheckValid` 只在总开关开着时拒绝「长住天数 > 每月放行天数」（中间那几天会被拦）与「稳定使用天数 + 长住天数 > 8」（离家约 8 − 稳定天数 天后就不能重新发证、第 N 天才改地区，中间通行证一断人就被一直拦着）：不分开关一律拒绝的话，升级前把每月放行天数设成 1~4 的管理员连改个端口都保存不了。撤销恢复 `PrevRegions` 并关掉这个入站的自动出差放行。
- **自动管理地区限制**（`AutoRegionJob`，10m；总开关 `autoRegionEnable` 在 `defaultValueMap` 里是 0 → 升级后行为零变化，新装由 `bootstrap.Run` 写 1（排在访问日志之后）；打开要求访问日志开着，`entity.CheckValid` 拒绝反过来的组合，设置页打开总开关时一并打开访问日志）：全部判断自动做，**没有「待确认」**——管理员不常看后台，待确认等于永远不设限制；升级前留下的 `pending` 行每轮开头清掉，确认 / 忽略的接口与弹窗已删除。两件事：
  - **首次设置**：给**没有**地区限制的启用入站（新的与存量的）写入**一个省**并打开 `AutoTravel`（需要认证的入站）。判定是纯函数 `decideAutoRegion`（只有 wait / apply / unsure）：最早用量记录距今 ≥ `autoRegionObserveDays`（默认 1）才判，**要设的那个省自己**近 7 天有 ≥ `autoTravelStableDays` 天实质使用才设置（按执行同口径的允许集数，`AllowedSet`，就是设置之后自动出差放行的 `stableHomeDays` 看到的数；2026-11-10 管理员选定。改动前是「所有省份合计 ≥ min(稳定天数, 观察天数)」：观察期 1 天时 1 天就锁，出差放行却要 3 天，新用户头几天出门被一直拦着；开通第一天恰好在外地的人被锁在外地省，那个省永远凑不够天数、又没发过通行证，回家后一直进不来）；建议（`suggestRegions`）只有一个省就设它；有多个省时数据不足 3 天先等，之后只设主省份（`dominantProvince`：实质使用的天数最多，平局比活跃时长，再平按省名）——一起写进允许集会把错峰共享者的省永久合法化，正常的第二个地方交给有防共享门槛的自动出差放行；设置后会被拦、而且自动出差放行也救不了的流量（来源没有中国省份：境外、IPv6、归属地不明，`unplaceableShare`）超过 `autoRegionMaxBlockedPercent` 时，没有共享迹象（异地同时使用、风险 ≥ 中）就继续观察，有就照样设置；访问日志关着则继续观察。
  - **接管存量**（`adopt`）：已有地区限制、系统还没替它打开过自动出差放行的启用入站（没有状态行，或打开总开关之前管理员改地区留下的 `manual` 行且 `AdoptedAt` 为 0），需要认证的一次性打开 `AutoTravel` 并记下 `AdoptedAt`（没有行时写一行 `adopted`）；之后管理员关掉就不再改回来。自动设置地区时一并打开自动出差放行也记 `AdoptedAt`；`MarkManual` 不碰 `adopted_at` / `relocated_at`（抹掉了，接管会再打开一次管理员关掉的开关，「30 天只改一个新省」也会被一次手工编辑绕开）。v1.47.0 的地区都是手工设置、`AutoTravel` 默认关，不接管的话「全程自动」碰不到任何一个存量用户。
  - **按入站排除**（`Inbound.NoAutoRegion`，「不自动设置地区限制」，默认关；2026-11-10 管理员要求，给少数特例用）：不首次自动设置（`eligibleForAutoRegion`），长住外地也不自动改（`AutoTravelJob` 里跳过 `decideRelocation`）；读完入站到写入之间打开的也让路（`writeRegions` / `relocate` 的 UPDATE 带 `autoRegionAllowedSQL`，按 `coalesce` 写——老库加列后存量行是 NULL）。编辑表单这次保存里开着它时不做 `checkStaleAutoRegionWrite`：那是管理员在明确接手这个入站的地区，清空或改掉刚自动设的地区正是他要做的。自动出差放行与接管存量不受影响。
  状态表 `inbound_auto_regions`（主库，每入站一行，`DelInbound` 事务内删除）：`applied`（首次设置或长住改地区，后者带 `PrevRegions`）、`manual`（管理员接手：撤销过，或在编辑里改过地区——`UpdateInbound` 发现地区变化时写入，此后永不再首次设置）、`adopted`。几条不能退回去的约束：
  - **任务的写入一律是比较后写入**（`moveAutoRegionState`、`whereRegionsStill`）。一轮开头读的状态快照会过时，管理员这期间的撤销、表单改地区（都会变成 `manual`）优先，任务静默跳过；入站本轮开头之后被删了也静默跳过。撤销只对仍是 `applied` 的状态生效，否则报「状态刚刚变了」，前端随即关弹窗并刷新。`MarkManual` 是唯一无条件写入的——管理员亲手改地区。
  - **过期页面的整行写回会被拒**（`checkStaleAutoRegionWrite`，在 `UpdateInbound` 的事务里读）。入站列表只在打开页面和自己操作后刷新，切换启用、重置流量、编辑保存都会把整行写回，带着自动写入之前的地区；放过去的话自动写入被悄悄改回去、入站还被当成「管理员改过」。所以自动写入后 7 天内（列表上有撤销入口的这段时间），写回「没有地区」或写回 `PrevRegions`（长住改地区之前的省）一律拒绝，提示刷新或撤销；改成别的省、或 7 天后，照常放行。启用开关被拒时前端会刷新列表让开关弹回。
  - **`UpdatedAt` 是毫秒，模型上标了 `autoUpdateTime:milli`。** GORM 对名叫 `UpdatedAt` 的 int64 字段默认在 `Update`/`Updates` 没带这一列时按**秒**自动写入，曾让一行看上去是「很久以前」，7 天内的标签与上面那道防护同时失效（本版本这个 GORM 关不掉自动写入，只能统一单位）。
  - `earliestHoursOf` 一轮一次查出所有候选入站的 `min(hour_start)`，用 `Rows().Scan` 自己读：GORM 的 `Scan` 往 `*int64` 写聚合值时什么都不写，曾让所有用户永远停在「观察中」（只在端到端运行里暴露，`TestEarliestHoursOf` 守着）。库里最早一条记录还不满观察期的入站不读明细（必要条件，省查询）；同一组省份的允许集一轮只建一次。单个入站读不出用量只记日志、继续下一个（`TestAutoRegionRunEndToEnd`）。IP 库没加载时 `Run` 返回 `ErrAutoRegionNoIPDB`，任务对一段持续的未加载只记一次日志。
  - **观察期按观察窗口里的实质使用算**（`substantialSpan`；窗口 = 观察天数 + 1 天、至少 7 天，`autoRegionRows` 读，建议与稳定天数仍只看近 7 天）：第一次实质使用在观察期之前，**且**最近 `autoRegionRecent`（观察期的一半、最多 24 小时）内也在用。改动前只读近 7 天，观察天数设成 8~30 时永远满不了。行只保留 30 天，观察天数按最多 29 天判（`observeDaysWithinRetention`）。两头一起要求，一次会话不可能同时满足——否则管理员新建入站后自己测一会儿，24 小时后就按管理员所在的省设置，真正的用户一连上就被拦；库里几周前的旧记录也替不了这次的使用。
  - 每轮开头清掉入站已不存在的残留行。「需要留意」里 7 天内的 `applied` 不论入站启用与否都下发（那段时间把地区改回去只能点它撤销）。新建入站（`AddInbound` / `AddInbounds`，两者落库前走同一套 `checkNewInbound`：地区归一、重置方式、端口、真实 xray 校验；v2-ui 迁移的 `AddInbounds` 另拦同一批里的重复端口，任何一个不过整批不写——改动前它只查端口，核心不认的旧配置直接进库）拿到 id 后清掉其它库里这个 id 的残留（`clearInboundLeftovers`）：删除入站时这些库的清理失败只告警、由每小时的 `PruneOrphans` 兜底，而这一小时里 id 被复用的话残留就不再是孤儿，自动设置会拿上一个用户的省份来设置新用户。
  - 已知局限：升级到这个版本之前清空过地区的入站没有记录，开启后会被纳入（设置页的开关说明写明了）。
- `geoBlockMatcher` 对持有通行证的入站额外按**存储的**地区判断（`storedAllow`）：它的调用方回放过去 24 小时的日志，只按此刻的有效地区判断会把发证前的地区拦截算成「走错出站」，覆盖该用户的分流规则全部变红。自动放行的发放用 `GrantAuto`（已有任何活动通行证就放弃）、收回用 `RevokePass(id)`，不会碰到管理员同时发的手动通行证。
- 预演（`/aui/inbound/regions/preview/:id`）与「需要留意」里被拦来源的「疑似共享 / 疑似出差」标注都用同一个 `cidrSet`，不用 `geoBlockMatcher`：后者只认核心用上的 dat 代码，候选集合与「存储的地区」（发了通行证后）都不在里面。

### 界面显示的归属地按多数票，画像键仍按源顺序

`provinceEvidence`（`web/service/online.go`）统计「这个判定有多少源同意」，由 `evidenceOf` 算出，随 `OnlineIP` / `AccessLogRow` / `RecentSource` / `IPUsageEntry` **四个出口一起下发**——分歧提示组件 `ip_divergence.html` 被三处共用，少给一处字段那里就会渲染出 undefined。

**它同时驱动主判定**：`locateWithIPDB` → `resolvePrimary` 先按省份投票，再在「支持胜出省份的源」这个子集内给城市投第二次票，国家取子集首个源、运营商取子集内第一个非空。改动前主判定由 `ipdbSourceList` 的顺序独占决定，`evidenceOf` 只用于展示；分工取消之后，当初不敢用多数票的那个理由（两个拉丁源大批兜底到广东）靠两条缓解压住，**缺任何一条都会退回原来的局面**：

- **`Silent` 不计票。** 没收录该 IP、或收录了却没给省份的源不站任何一边。按支持数设阈值会让「1 源认定江苏 + 3 源没收录」与「1 源认定江苏 + 3 源认定浙江」得到同样的结论，而这两件事完全不同——信息在数票那一步就丢了。这也是 `evidenceOf` 必须返回第二个值「最高票唯一」的原因：光看 `Support` 分不清 3:1 与 2:2。
- **平票一律回落顺序优先**，只有唯一最高票才改变显示。省份与城市两级同构。

**城市票必须先按 `ipdb.CanonicalCity` 归一再数**，否则 ip2region 的「无锡市」与纯真的「无锡」被拆成两个候选，三票一致的局面会被数成 2:1:1 而落进平票分支。显示则取支持该归一名的第一个源的**原文**，不自己拼写法。

**运营商在子集内全空时回落全集。** 实测三成多的中国段主判定会落到两个拉丁源身上，而它们从不带 ISP——锁死在子集里会让运营商这一列凭空消失（实测 3.32%），而它与省份各判各的分歧，跨源不会拼出「江苏省 上海市」那种矛盾。

香港生产库实测（50 万随机 IPv4、命中中国段 50812 个，`web/service/online_majority_test.go` 覆盖各分支）：

| | 变化 | 占中国段 |
|---|---|---|
| 省份 | 从「只有中国」到有省份 | 5.09% |
| | 换成另一个省 | 1.75% |
| | 信息丢失 | 0% |
| 城市 | 从无到有 | 9.09% |
| | **地级市被省会兜底值替换** | **7.25%** |
| | 信息丢失 | 0.08% |
| 运营商 | 换成别的源的值 | 0.25% |
| | 变空 | 0%（靠上面那条回落） |

**城市那 7.25% 是知情之后接受的代价，不是疏漏**：枣庄→济南、深圳→广州、阜新→沈阳、台中→台北，都是两个拉丁源在市级一致兜底到省会，票数压过唯一说真话的 ip2region。省级投票能占到便宜，恰恰因为兜底到「广东省」这种错误在省这一级会被另外两源制衡；到了市这一级，两个源同时兜底到同一个省会，制衡就没有了。想退回去只需把 `resolvePrimary` 里的 `majorityCity(subset)` 换成「子集内第一个非空」。

**`selectNetworkMeta`（共享检测的画像键）刻意没有跟着改**，仍按源顺序取第一个给出非空省份的源。画像键决定「是不是同一个网络」，换口径会让升级瞬间一批 IP 的键跟着变，同一个网络在升级前后被算成两个，并存判定当场断档一次，而界面上不会有任何提示。显示口径变的是给人看的字，判定口径变的是历史数据的可比性。代价是两条路径的口径从此不同，两处注释互相指认着这件事。

**三个计数必须分开，绝不能把 `Silent` 并进 `Support`。** `Silent` 是「没有省级结论」的源数，含两种：没收录该 IP，以及收录了但没有省份（境外段）。合并之后，「两个源支持江苏、两个源没看过」会显示成「4/4 一致」——把最不该被信任的一类判定包装成最可信的。`Support + Conflict + Silent` 恒等于 `Total`，回归测试盯着这条。

`Total` 取 `Multi.Len()`（当前加载成功的源数）而不是常数 4：管理员完全可能只启用两个源，写死分母会让界面显示一个不存在的「/4」。

### 启用后的两个后果

- **地区限制的放行范围只略微变宽**：`CIDRsOfProvinces` 按「任一源认为属于该省就放行」合并，实测三源并集只比最大的单源宽 **1%~18%**（按覆盖的 IP **地址数**）。

  **衡量这件事必须数地址不能数 CIDR 条数。** 条数的涨幅是地址涨幅的十倍以上——江苏省两源并集的条数 1310 → 1893（+45%）而地址数 21,148,555 → 21,880,777（+3.5%），因为两个源对同一片地址空间的切分粒度不同（一个 /16，另一个拆成一堆 /24），并集后条数叠加而地址几乎完全重合。曾经按条数得出「广东省扩大 3.6 倍」并据此认为并集口径已经失效，那是错的。
- **四个源都走同一个每日定时更新**（`RunScheduledUpdate` 遍历整个 `ipdbSourceList`，URL 留空的跳过），单源失败不影响其他源。任务本身每 10 分钟自检一次，到点才真正拉取。

  **「库不在就无条件立刻补」这条自愈路径必须配合失败退避，否则会变成一天 144 次重试。** 那条路径是为「安装目录被清空」设计的，判据一度是「库存在才检查是否今天已跑过」；而一个**始终建不成库**的源（IP2Location 撞上配额就是这种状态）会永远命中它。现在判据统一成「这个源最近一次有结果是什么时候」（库生成时间与 `lastCheckedAt` 的较晚者），两者都为 0 才无条件补。

  **退避只对「上游明确拒绝」生效，网络故障不退避。** `refresh` 只在 `errors.Is(err, ip2location.ErrUpstreamRejected)` 时写 `lastCheckedAt`：被明确拒绝时短期内重试必然同样失败，而网络故障一恢复就该立刻补上。退避也只到下一个更新时刻，不是永久放弃——配额是按 24 小时滚动的。两条回归测试成对守着（`TestScheduledUpdateBacksOffAfterUpstreamRejection` / `...KeepsRetryingAfterNetworkFailure`）。

- **IP2Location 每 24 小时只能下载 5 次，而且用 HTTP 200 + 一行纯文本告诉你超限**（`THIS FILE CAN ONLY BE DOWNLOADED 5 TIMES WITHIN 24 HOURS`），不是 4xx。官方下载页没写这个限额。`fetchAndBuild` 因此认为下载成功，把那几十个字节交给解析器，管理员看到的是「不是有效的 ZIP」——一句把他指向正确地址去反复检查的错误提示。`upstreamMessage`（`util/ip2location/ip2location.go`）据此在解析前拦一道，把上游原话原样带进错误信息。判据是「没有 ZIP 魔数 + 短于 512 字节 + 合法 UTF-8」三条同时成立，只判魔数会把一份被截断的真 ZIP 也说成上游拒绝。
- **`dbipSourceUrl` 是模板不是固定串**：DB-IP 每月 1 日发版、文件名带年月，`{YYYY-MM}` 由 `expandMonthPlaceholder`（`web/service/setting.go`）展开。**每月前两天取上一个月**——未发布的月份返回 404，而旧月份不会下线，往回退永远安全，往前踩空会让月初连着几天更新失败、界面只显示「更新失败」看不出在等什么。

### 一个既有的不一致，不是这次引入的

**纯真库对境外国家用中文名（`澳大利亚`），其余三源用英文名（`Australia`）**，所以每个境外 IP 在 `sameLocation` 下都会判成分歧。这在只有两个源时就存在。修它需要一张英文↔中文国家名的双向归一表，是独立的改动；新源选择跟 ip2region 对齐（英文），是因为无论选哪一边都会与另一半源不一致，跟多数一致代价更小。

## 防共享 / 防滥用（全局开关，「面板设置 → 连接限制 → 防共享 / 防滥用」）

管理员 2026-11-09 选定：共享时只拦多出来的连接（不自动限速、不停用账号）；用户都直连（没有中转与 CDN）；拦机房来源、拦 25 端口、流量暴涨自动限速、关了嗅探的入站也拦 BT，全部做成开关、**默认打开**。四项都是设置系统里的普通键（`blockIdcSources` / `blockSmtp` / `forceSniffing` / `spikeThrottle*`），校验在 `web/entity/anti_abuse.go`。**并发限制没有全局默认值**：曾有「默认同时在用的网络数」（`defaultConcurrencyLimit`，默认 1，所有没单独设并发的入站按 1 个网络限制），2026-11-10 管理员要求去掉——它和入站自己的并发限制是同一件事，每个人的并发数由管理员手动设。升级前库里留下的这个键不再读取（`GetAllSetting` 忽略不认识的键），`TestLimitedInboundsIgnoresLegacyDefaultLimit` 守着。

- **并发限制**（`ConcurrencyService`，入站的 `ConcurrencyLimit`，0 = 不限）：只判定设了额度或有封禁的启用入站（`limitedInbounds`）。按**网络**数而不是按 IP：IPv4 一个地址（同一个 Wi-Fi 共用出口），IPv6 按 /64（`networkKey`；一台手机轮换的隐私地址也在同一个 /64 里）。先来后到保留最早的网络，后到的整个网络被断开（与管理员早先确认的「拒绝后来的」同一语义）；**持有通行证的入站例外：存储地区（本人常住省）里、真的在用（本次在线 ≥1 MB，与 `liveSignals` 同一口径）的网络优先**，同一档里再按先来后到（`homeNetworks`，与 `sourceBlocker` 同一时刻 30 秒重建，IP 库没加载时退回先来后到）——不排的话名额归连接一直没断的那一方，外省通行证生效期间本人回到家里每秒被断一次，要等自动出差放行收回通行证才能连续使用；不设门槛的话，出差中的本人会被家里省一条几百字节的连接挤掉。没有通行证的入站不排：存储地区之外的来源已被核心挡在门外，剩下的全在家里省。**被地区规则或机房拦截挡在门外的来源不占名额**（`sourceBlocker`：按核心用上的地区规则 + 机房网段，30 秒重建一次）——额度为 1 时，一个先连上、一直被拦着重试的外省共享者会把本人挤掉。代价：手机流量与家里 Wi-Fi 同时在用时后连上的被断开；切换网络时旧网络闲置满「闲置超时」（默认 60 秒，2026-11-10 由 120 改小：120 秒时切网络要等两分钟；30 秒时本人停下来半分钟名额就空出来，错峰共享的空子明显变大）后新网络才连得上；只在 Linux（内核连接表）上生效。
- **拦截机房 / 云服务器来源**（`abuse.go`）：多数归属地库认定为知名 IDC / 云厂商的 IPv4 网段（`ipdb.Multi.MajorityCIDRsOfIDC`，判据与 `MajorityCIDRsOfProvinces` 同一套多数票：没有运营商信息的源不表态，单个源误标的家宽在别的源给出了运营商时不会被拦。**已知局限**：境外非机房运营商建库时被清空、投不出反对票，带运营商列的中国源也只有 ip2region 与纯真两个，所以境外段与纯真没收录的中国段实际是「任一源说是机房就拦」——没改成「至少 2 个源」，是因为旧格式的纯真库没有运营商列，那样会让默认打开的拦截在存量机器上整个失效，见 `util/ipdb/idc.go` 的注释）写进单独的 `bin/a-ui-idc.dat`（按内容寻址的代码 `IDCC<hash>`，留最近 3 份——运行中的配置还在引用旧代码），规则 `a-ui-idc` 作用于启用的、非 dokodemo-door、没打开「允许服务器来源（中转）」（`Inbound.AllowServerSources`，默认关）的入站——端口转发可能本来就来自服务器，管理员自己的服务器做中转时来源就是机房 IP。豁免判定只有 `idcExempt` 一处，规则生成、并发判定（`sourceBlocker`：豁免入站的机房来源照常占名额）、自动出差剔除（`dropIDCCandidates`）三处共用；两条规则的入站列表各自判空，入站全都豁免时机房规则整条不发（空 `inboundTag` = 所有入站）。豁免只管机房这一条，并发、地区、25 端口、流量暴涨限速照旧（暴涨限速另有自己的入站开关，见下）。写 dat 失败时这一轮不拦（引用文件里没有的代码，xray 会整个起不来），并发判定与自动出差剔除也随之不把机房来源当成被拦的（`idcDatFailing` → `idcBlockedSet` 返回 nil）：机房来源这时真的连得进来，当成被拦的话它们不占并发名额。挡的是「在用户的省租台云服务器转发、绕过地区限制」与「用自己的服务器中转转卖」。自动出差放行与并发判定都把机房来源当成被拦的（`dropIDCCandidates`）。
- **拦截 25 端口发信**：规则 `a-ui-smtp`（`port: 25`、tcp），同样只作用于非 dokodemo-door 入站。与机房规则一起排在地区规则之后、封禁与分流规则之前：排在分流之后的话，命中分流规则的流量会先走代理出站，拦截被静默绕过。
- **补全流量识别**（`forcedSniffing`，在 `GetXrayConfig` 生成时补，不改库里的入站）：关了嗅探的入站打开只用于分流的嗅探（`routeOnly`，不改连接目标）——BT 拦截与域名规则才看得见这些连接；开着嗅探但没识别 QUIC 的补上 `quic`——否则 HTTP/3（UDP 443）只露出 IP，域名封禁与分流规则全部绕过。只对支持嗅探的协议（与 `xray.js` 的 `canSniffing` 同口径）。
- **流量暴涨自动限速**（`SpikeThrottleService`，`SpikeThrottleJob` 10 分钟一轮）：当天（当地 0 点起，小时桶）用量 ≥ max(下限，「近 14 天有用量那些天的中位数」× 倍数) 时，写一行 `inbound_throttles`（主库，`DelInbound` 事务内删除），限速到当地当天结束；历史不足 7 天不判（新账号没有「平时」）。限速由 `ShapingService.desiredLimits` 并进 tc 计划（与手动限速取更低的），到期或关掉开关时删除，`ShapingJob` 10 秒内收敛。列表上显示「限速中」并说明原因。过去每天的用量取日桶与小时桶之和里大的那个（两级各自独立累加同一份增量），「用量小时数据保留天数」设得很短也凑得够「平时」。开关只读一次（守卫与判定同一个值）；限速档位以当前设置为准，已发出的单跟着改。设置页关掉开关或改档位时，保存当场撤掉或改写生效中的单（`SpikeThrottleService.ApplySettingsNow`，只撤只改、不发新单），不等下一轮。代价：正常的一次性大下载也可能被限速到当天结束。入站打开「不参与流量暴涨限速」（`Inbound.SkipSpikeThrottle`，默认关；2026-11-10 管理员要求，给中转节点用——后面挂着很多人，一限全体变慢到当天结束）就不判它：`UpdateInbound` 打开开关时在同一个事务里撤掉它生效中的限速单，`Run` 每轮也撤一遍（兜住别的写入路径）。与「允许服务器来源」是两个开关，管理员选定分开设——允许中转不等于不限暴涨。

### 限速的自动撤销只在管理员在场时武装

`ShapingService` 下发新的限速计划后，2 分钟内没有已登录的面板请求就整个撤掉（tc 配错会掐断 SSH）。**只有最近一次面板请求在 2 分钟之内（管理员此刻就在面板前）时才武装**：到期 / 超流量停用、月初自动恢复、流量暴涨限速这些后台改动多半发生在没人看面板的时候，武装了就会在 2 分钟后把所有人的限速拆掉。被撤销过的配置一小时后、且管理员此刻在面板前时，带着自动撤销再试一次（改动前它要等进程重启才再下发；没人在场时重试必然 2 分钟后再撤，限速变成每小时只生效 2 分钟）。**心跳不能被「页面隐藏时暂停轮询」饿死**：各页轮询在后台标签页都会停，`inbound-attention.js` 因此另有一个不看 `document.hidden` 的 30 秒心跳（`server/panelVersion`，只读内存缓存）——否则管理员保存限速后切去测速页，2 分钟后限速被整个拆掉。下发失败时连上一份「已生效」的记录一起忘掉（`shapingAppliedHash` 置空）：计划以整套拆除开头，失败时内核里那一份多半已被拆掉，配置回到它时（暴涨限速到点撤掉）必须重新下发，否则手动限速悄悄全部失效、「限速中」照样亮着。HTB 类号：入站 id 小于 9999 时就用 id（tc 按十六进制解析类号），更大的 id 从 9998 往下分配空闲号（`classSlots`），绝不分到默认类 9999——改动前一个 id ≥ 9999 的限速入站会让整份计划被拒、所有人的限速一起失效。

## 安装向导与 Caddy 拓扑

`install.sh` 的向导（`setup_wizard`）在装好面板后问一次「有没有已解析到本机的域名」，答案决定面板此后的暴露方式；改这条链路前先读 `docs/superpowers/specs/2026-09-04-caddy-domain-bootstrap-design.md`，本节只讲落地后的约束和踩过的坑。

### 端口拓扑

有域名分支（`domain_flow`）：

```
:80/:443    Caddy   ACME 证书 + 80→443 跳转（308，不是 301）+ TLS 终止
              ├─ /<随机 basePath>/*  → 127.0.0.1:<面板端口>
              └─ 其它                → 伪装站（反代或本地静态页）
127.0.0.1:<面板端口>   a-ui   明文 HTTP，外网不可达
:2886 :2996 …          xray   各入站自己终止 TLS，证书路径来自 §「设置系统」的三个 defaultXxx 项
```

无域名分支（`reality_flow`）：面板监听随机高位端口 + 随机 basePath（不装 Caddy）；443 由 xray 的 VLESS+Vision+REALITY 入站独占，伪装目标是外部大站（`REALITY_TARGETS` / `xray.js` 的 `REALITY_TARGET_PRESETS`）。

两个分支都**不对外暴露面板本来的默认端口/路径**，但管理员在面板里创建的入站端口（`:2886` 这类）该开多少还是开多少——见下方「能力边界」。

### 伪装站：反代目标的三条硬判据

选「内置静态页」时 Caddy 的 `file_server` 指向专用目录 `/var/www/a-ui-mask`（`mask_docroot`）。改动前用 `/var/www/html`：刚被停用的 apache/nginx 的站点根目录多半就是它，已有的 index.html 原样保留（伪装页变成「Apache2 Debian Default Page」配上 Caddy 的 Server 头），PHP 源码（`wp-config.php` 带数据库密码）与 `.git` 被原样送出。这次向导里才装上的 Caddy（`caddy_freshly_installed`）在写好 Caddyfile 之前失败（选伪装站时输入 `q`、写配置失败）时 `stop_fresh_caddy` 停掉并取消自启——Debian/Ubuntu 的 caddy 包装完就带着默认 :80 站点跑起来；Caddy 已在跑时回滚提示改说「80/443 现在由 Caddy 占着」并给出先停 Caddy 的命令。apt 装 Caddy（`install_caddy_apt`）每一步都查结果，失败时删掉这次写下的源列表与钥匙，否则整机此后的 `apt update` 都报错。

`MASK_SITES` 里的候选与用户自填的网址都要过 `check_mask_site`，三条判据都是被真机打出来的，不能放宽：

1. **地址不能带路径。** Caddy 的 `reverse_proxy` upstream 只接受 scheme/host/port（2.11.4 实测：`for now, URLs for proxy upstreams only support scheme, host, and port components`）。带路径的地址不在这里拦下，就会等到 `write_caddyfile` 才炸——那时旧的 web server 可能已经被停用，80/443 上什么都不监听。
2. **根路径必须直接 2xx，任何跳转（含同域）一律拒绝。** 曾经有过一版"跟随一跳、把解析后的地址拿去反代"的逻辑：它从落地起就跑不通，因为 `%{redirect_url}` 给出的绝对地址几乎必然带 `/`，写进 Caddyfile 直接校验失败；预置候选全在根路径 2xx，所以这条死代码一直没被触发。
3. **未知路径上不能跨域跳转。** `check_mask_site` 会对 `<候选>/aui-probe-<随机串>/` 单独探一次。只探根路径是不够的——伪装站被访问最多的恰恰是非根路径。`www.wikipedia.org` 就栽在这里：根路径干净的 200，任意未知路径回 `301 → https://en.wikipedia.org/<原路径>`，Caddy 把这个 `Location` 原样转发给访客，**一条响应同时说明"这不是那个站的域名"和"它在裸反代那个站"**。它已从 `MASK_SITES` 移除，不要加回来。

`write_caddyfile` 生成的伪装块还有一层防御纵深：`header_down Location "^https?://[^/]+(/.*)?$" "https://{host}$1"`，把上游任何绝对 `Location` 的 host 换成访客请求里的域名。预检只探两个路径、站点策略也会变，这层兜底覆盖剩下的路径。代价是上游若真要把访客送去第三方站点，重写后会形成重定向回环——刻意接受的取舍：一个看起来坏掉的页面，远好过一条把整套伪装当场证伪的响应。

### `a-ui bootstrap` 是脚本写库的唯一入口

安装脚本不直接碰 SQLite。所有落库动作（`webListen`/`webPort`/`webBasePath`/三个 `defaultXxx`/五项开箱默认 `ipRuleResolveDomain`+`dnsServers`+`accessLogEnable`+`ipdbUpdateTime`+`autoRegionEnable`、REALITY 模式下的入站）都经 `bootstrap.Run`（`bootstrap/bootstrap.go`），理由和「域名分流管理」里入站必须走 `ValidateInboundReplacing` 是同一个：脚本手拼的 JSON 没有任何校验，写错只会在下次重启 xray 时静默失效，而 `bootstrap` 建 REALITY 入站时走的是 `InboundService.AddInbound`，能拿到真实 xray 的校验与「域名分流管理」同一套 fail-open 策略。**不打印节点分享链接**——链接生成逻辑只存在于前端 `xray.js` 的 `genVLESSLink`，Go 侧重新实现一份必然与之漂移，节点由管理员在面板里创建后随时可复制。

`bootstrap` 靠 `webBasePath != "/"` 判断「是否已配置过」（`alreadyInitialized`，`bootstrap.go`），不靠 `webListen`——空字符串既是它的零值又是「监听所有 IP」的合法配置，两者区分不开。`a-ui update` 会用新解压的目录整个换掉 `/usr/local/a-ui/`（见「运维脚本」里的 `fetch_release`），`install.sh` 每次都会调 `setup_wizard`，全靠这条幂等判断防止升级把管理员已经配好的域名/basePath 覆盖回默认值；主动想重新配置（`a-ui` 菜单「配置域名与伪装站」，即 `install.sh --wizard-only`）才传 `-force` 绕开它。**库里已经有入站时同样不写这五项**（`panelInUse`，`-mode defaults` 也跳过）：根路径仍是 `/` 的不一定是新装——向导出现之前装的、向导当年中途失败后一直这么用着的面板重跑向导时照常配置域名，但不能顺手打开自动管理地区限制、访问日志这些（`TestRunWizardOnUsedPanelKeepsExistingDefaults`）。**`-force` 也不写那五项开箱默认（`ipRuleResolveDomain`/`dnsServers`/`accessLogEnable`/`ipdbUpdateTime`/`autoRegionEnable`）的分支**：那条路径上面板此前已被配置过、多半跑了一段时间，这几项的当前值属于管理员的既有选择——他可能正是因为磁盘紧张才关掉访问日志、因为流量计费才关掉 IP 库自动更新，而向导问的是域名和伪装站，顺手改掉解析路径、重新打开日志记录都是静默的夹带修改。代价是从旧版本升级上来、又重跑过向导的机器拿不到这几个默认值——那和「存量部署零变化」是同一件事。

**全新安装在向导之前先跑一次 `a-ui bootstrap -mode defaults`**（`config_after_install` 末尾，只在 `/etc/a-ui/a-ui.db` 原本不存在时）：只写这五项（`writeOpenBoxDefaults`，与 caddy / reality 两条路径共用），不碰根路径——之后的向导照常判定为未配置；已配置过的面板一律跳过，`-force` 也不例外。起因：向导中途失败（443 被占、证书没签下来）时两条路径都走不到写默认值那一步，管理员要求新装默认打开的「自动管理地区限制」就落空了。回退安装的旧二进制不认识这个 mode，脚本只提示、不中止。

后两项各有一条不显然的尾巴。`accessLogEnable` 改的是 xray 的 `log` 段，在 `hot_diff` 的 static 名单里，必然触发一次整进程重启——新装时 xray 还没起来，无感；保留天数不由 bootstrap 写，`defaultValueMap` 里它本来就是 7 天，写第二遍只会在将来改默认值时漏掉一处。`ipdbUpdateTime`（`bootstrap.DefaultIPDBUpdateTime` = `05:00`，与域名组订阅的 04:00 错开，两者都在半夜拉外网数据）光写进设置则**不足以让新装的机器拿到库**：`RunScheduledUpdate` 只在当天的更新时刻之后才放行，而发版包带着 ip2region 的种子库（`bin/ipdb.dat`）、不带纯真库，凌晨装机的管理员会看到一份几个月前的 ip2region 加一个空的纯真库，一直等到 05:00，界面上没有任何东西说明它在等什么。所以 `Server.startTask` 里另有一条延迟 30 秒的 `IPDBUpdateJob.RunInitial()`（`web/service/ipdb.go` 的 `RunInitialUpdate`），按「**本机从未成功向上游确认过这个源**」——`ipdbCheckedAt` 为 0，它只在拉取成功或 304 之后前进——补一次。判据刻意不是「库很旧」：那对种子库恒为真，会让每次面板启动（管理员点一下「重启面板」就是一次）都重下几十 MB。这条路径与 `RunScheduledUpdate` 一样，更新时刻留空时一个字节都不下，存量部署因此完全无感。

### 失败不锁面板

`bootstrap.Run` 里 `SetListen` **必须是最后一步**——改成 `127.0.0.1` 之后面板就只能经由 Caddy 访问，前面任何一步（Caddy 装失败、证书 60 秒未签发、伪装站预检全部不过、`a-ui bootstrap` 本身返回非零）失败都必须保持 `webListen` 原样，让面板继续监听所有 IP。真实吃过的亏：`mode=caddy` 分支一度没有清空面板自己的 `webCertFile`/`webKeyFile`——机器上若有历史遗留的证书路径，轻则 `AutoHttpsConn` 把 Caddy 转发来的明文连接误判成非 TLS、对每个请求回 307 造成死循环，重则证书文件已不存在导致 `tls.LoadX509KeyPair` 失败、`Server.Start()` 报错、`main.go` 只 `log` 一行就 `return`——进程以退出码 0 静默退出，而 `a-ui.service` 当时是 `Type=simple` 且没配 `Restart=`（现在是 `Restart=on-failure`，但退出码 0 照样不会被拉起），面板从此彻底不再监听任何地址，且**当时唯一打印过的救援命令救不回来**（它只改 `webListen`，不碰这两个证书字段）。现在 `mode=caddy` 会在写 `webListen` 之前先清空这两项。

清空只堵住了安装向导这一条路径——管理员事后在设置页把证书路径填回去，一样会掉进同一个 307 死循环，而且掉进去之后没有退路（面板打不开改不回来；重装因 `alreadyInitialized` 整体跳过 `bootstrap`，不会重新清空）。所以 `entity.CheckValid` 里还有一道硬校验：**`webListen` 是回环地址且 `webCertFile`/`webKeyFile` 任一非空时，直接拒绝保存**。这条必须排在 `tls.LoadX509KeyPair` **之前**——只填了公钥或只填了密钥时加载必定失败，报出来的 `open : no such file or directory` 指向一个空路径，完全看不出真正的问题是「这个拓扑下根本不该填」。判据只认回环地址（`isLoopbackListen`，空串不算——空串是「监听所有 IP」）：无域名安装的 REALITY 分支不装任何反代（`install.sh` 的 `reality_flow` 里 `caddy` 出现 0 次，`bootstrap` 也不传 `-listen`），面板是公网明文 HTTP，这两项是管理员给它加 HTTPS 的唯一手段，**扩大到全部就是砍掉那条分支唯一的补救途径**。回归测试在 `web/service/setting_panel_tls_test.go`，正反两面都守着。

`install.sh` 侧同样贯彻这条原则：`write_caddyfile`/`wait_for_cert` 失败都直接 `return 1`、不调用 `a-ui bootstrap`；`domain_flow` 里 `a-ui bootstrap` 写完配置后还有一次 `wait_for_panel_alive`（真的对 `127.0.0.1:<port><basepath>` 发请求探活，不只看 `systemctl restart` 的返回码——「进程起来了又立刻退出」从 systemctl 的返回码上完全看不出来，`Restart=on-failure` 也只管非零退出）。

两条救援命令由 `print_rescue_hint` 统一打印。判据是「此刻 `webListen` 是否可能已经是 `127.0.0.1`」，落成两条：

- **`a-ui bootstrap` 调用点之后**的每一条失败分支无条件打印（`print_result` 成功收尾也打）：要么这次调用本身已经把 `webListen` 改成了 `127.0.0.1`，要么这是一次覆盖已有配置的重装，更早一次成功配置里就已经改过了。
- **调用点之前**的失败分支走 `print_rescue_hint_if_force`：只有本次是 `force` 重跑（`--wizard-only`，即 `a-ui` 菜单「配置域名与伪装站」）时才打印。`force` 意味着面板此前已经被这个向导成功配置过一次，`webListen` 一定已经是 `127.0.0.1`，中途放弃并不会把它改回来。全新安装时 `webListen` 还是默认值、面板照常监听所有 IP，打印只是噪音。

这条判据一度只写了前半条，代价是一个真实的死角：`--wizard-only` 重跑时 `port_user 80` 返回的是**我们自己上一次装的 Caddy**，`handle_existing_web_server` 把它停用并 disable，`install_caddy` 对「已安装」只 `enable` 不 `start`，接着用户在选伪装站时输入 `q`——屏幕上最后一句是「已取消」，而机器上 Caddy 停着、面板在 `127.0.0.1`，**从外网彻底不可达**。所以 `domain_flow` 失败退出前还要做两件事：`restart_own_caddy_if_stopped`（先前停用的若正是我们自己的 Caddy 就把它拉回来；nginx/apache 不动——用户刚明确确认过要停它们），以及 `write_caddyfile` 成功后清掉 `stopped_web_svc` 标记（否则后续失败分支会打印「80/443 上没有任何服务在监听」这句与事实相反的话）。同理，`wait_for_cert` 失败时那句「为避免把你锁在面板外，不修改面板监听地址」在重跑场景里是**主动的错误安慰**，现在按 `force` 分岔成两套文案。

**Caddyfile 覆盖前留一份**（`write_caddyfile` 写到同目录的 `Caddyfile.a-ui-prev.*`）：之后的步骤失败（Caddy 重启失败、证书没签下来、bootstrap 失败）或被中断（等证书时 Ctrl-C、SSH 断线：`--wizard-only` 与安装提交点之后的中断处理都调 `restore_caddyfile_on_interrupt`），而面板还不在新根路径上时，换回上一份并重启 Caddy（`restore_caddyfile_if_panel_unchanged`，按 `a-ui setting -show` 的 `BasePath:` 判断）。改动前重跑向导失败后 Caddy 按新的随机根路径转发、面板还在旧的上，从外网进不去，提示却说「Caddy 用的还是上一次的配置」。bootstrap 成功后丢掉备份。

**安装提交点之后被中断**（`config_after_install` / `setup_wizard` 的交互提问上 Ctrl-C、SSH 断线）走 `interrupted_after_commit`：本来在跑的面板（`a_ui_stopped`）重新拉起，全新安装不拉（账户与端口还没设好）。改动前提交点就撤掉了中断处理，升级时一断线全部节点就停着，`Restart=on-failure` 不管被 stop 的服务。

`--wizard-only` 的退出码必须如实透出（`setup_wizard force; exit $?`），`a-ui.sh`/`a-ui_en.sh` 的 `reconfig_domain` 也必须检查它——恒返回 0 会让上面整个状态一路静默回到主菜单：

```
/usr/local/a-ui/a-ui setting -listen ""                        # 恢复监听所有 IP
ssh -L <端口>:127.0.0.1:<端口> root@<本机IP>    # 或走 SSH 隧道，端口用 /usr/local/a-ui/a-ui setting -show 查
```

### 证书同步（`/root/cert/`）

Caddy 的证书存储路径含 ACME CA 的目录名，签发机构一换就变，所以面板与各入站引用的是固定路径 `/root/cert/`，由 `a-ui-cert-sync`（systemd timer，每小时）从 Caddy 的存储同步过去。两条不能退回去的写法：

- **先按 mtime 定位最新的证书目录，再从同一个目录取 cert 与 key。** 两次独立的 `find … | head -1` 会在某次续期从 Let's Encrypt 回落到 ZeroSSL（`certificates/` 下多出第二个 CA 目录）时各自命中不同目录：轻则 cert 与 key 配不上对，重则一直命中旧目录，`cmp` 每次都判「没变」，`/root/cert/` 的证书就此冻结到过期。这与 spec §8 记的那次「acme.sh 续期成功但 nginx 从没用上新证书」是同一个形状。同步脚本末尾的 `openssl x509 -checkend` 因此必须**无条件**跑，不能只在「这次真的复制了」时跑——冻结场景的表征恰恰是什么都没变。
- **同步没成功就不写 `defaultCertFile`/`defaultKeyFile`。** `domain_flow` 在调 `bootstrap` 之前用 `[[ -s ... ]]` 验收 `/root/cert/` 下的两个文件，不满足就干脆不传这两个参数。写了一个空路径进去，管理员此后新建任何 TLS 入站都会被 `ValidateInboundReplacing` 用一个他从没输入过的路径拒掉。

### 能力边界：不提升节点自身的抗探测能力

这次改造收窄的是**面板**的暴露面（明文 HTTP、固定端口、默认根路径 `/`），**不是**已创建入站的暴露面。`:2886` 这类 vmess+ws+tls 入站改造前后一样直接监听在公网端口上，浏览器直连会得到 400 或断连，这个特征没有变化，443 上的伪装站也保护不到它们——伪装站只接管 Caddy 自己监听的 80/443。安装完成的提示文案必须如实告知这一点（`print_result` 末尾那段），不能让管理员误以为「配了域名 = 节点也变安全了」。真正把入站收编到 Caddy 之后（明文 ws 监听 127.0.0.1、按随机 path 由 Caddy 分流）是设计文档里明确写的下一期，不在本次范围。

## 登录与会话安全

设计文档在 `docs/superpowers/specs/2026-10-11-security-baseline-design.md`。这条链路上每一项的失败模式都是「看起来正常、其实没保护」，改动前先读它。

2026-11-09 全项目检查后补上的几条：

- **登录限速按「检查 + 登记」一次完成**（`login_limiter.go` 的 `Begin` 返回票据：放行、已锁定或繁忙）：失败次数 + 进行中的尝试达到 5 就拒绝（繁忙不算失败），票据以 `Fail` / `Succeed` / `Abort` 结束（handler `defer Abort`，幂等）；`Succeed` 只清除这次尝试开始**之前**记下的失败，绝不解除生效中的锁定；有尝试在进行的记录不被淘汰。改动前检查与登记是两段临界区，中间隔着约 50 ms 的 bcrypt：同一个 IP 并发 40 个错误密码有 32 个被真的验证了，一次成功的登录还会把锁清掉。**表满（10000 条全是锁定中或有在途尝试的来源）时，表外的新来源共用一个令牌桶**（连续 5 次，之后每 12 秒补 1 次，`takeOverflowToken`）：按速率限、不锁定。改动前直接放行且完全不计数——先锁满 10000 个来源（IPv6 一个 /48 就有 65536 个 /64）之后每个新来源都能无限次猜；改成锁定又会让攻击者把从新地址登录的管理员锁在门外。
- **`/login` 请求体上限 64 KB**（`MaxBytesReader`），用户名 / 密码 / 验证码超过 256 字节（`service.MaxCredentialBytes`，与写入路径共用）在碰限速、库、bcrypt 与日志之前就拒绝；失败日志只记用户名前 32 个字符加长度。`http.Server` 设 `ReadHeaderTimeout` 10 秒、`IdleTimeout` 2 分钟，**刻意不设 Read/Write 超时**（10 MB 的导入、要跑几分钟的 handler）。
- **新账号密码不能为空、首尾不能有空白**（`CheckNewCredential`，按 JS `trim` 的口径，含全角空格与 BOM）：登录页对用户名做 trim（密码不 trim），设置页与 CLI 改动前原样落库，一个带尾随空格的新密码保存成功后再也登不进来。
- **会话 cookie 的 Path 是面板根路径**（**保留末尾斜杠** `/xxx/`，根路径为 `/` 时就是 `/`；去掉斜杠的话 Caddy 把不带斜杠的 `/xxx` 交给伪装站、浏览器却照样带上 `Path=/xxx` 的 cookie），会话里记 `LOGIN_COOKIE_PATH`，对不上就作废；登录与登出顺带让旧的 `Path=/` cookie 过期。改动前 cookie 跟着访问 Caddy 后面的第三方伪装站一起发出去。升级后要重新登录一次。
- **会话密钥等任何当钥匙用的随机串走 `random.SecureSeq`**（crypto/rand，熵源失败就 panic），不用 `random.Seq`。
- **IP 库更新串行**（`ipdbUpdateMu.TryLock`：手动更新返回「IP 库更新进行中」，定时与首次更新直接跳过）；下载错误经 `common.RedactURLError` 去掉查询串、片段与账号密码再进日志与回复；控制器统一出口 `jsonMsgObj` 写日志前同样去掉。
- **`a-ui setting` 的退出码：0 成功，1 任何校验或写入失败（含 `-reset` 与打开数据库失败），2 参数解析失败**；先全部校验、再一次写入，只校验这次真要改的项（`-listen ""` 永远能用来救援），显式的 `-port 0` 拒绝；成功输出里不会出现 `failed`（安装脚本据此判断）。救援提示一律写全路径 `/usr/local/a-ui/a-ui setting …`。

**`users.password` 只能经 `crypto.HashPassword`（`util/crypto`）写入。** 写入口有三个：设置页改密码（`UserService.UpdateUser`）、`a-ui setting -username -password`（`UpdateFirstUser`）、空库建默认账号（`database.initUser`）。`crypto.CheckPassword` 对「不是 bcrypt 哈希」的值按明文比对——那条分支只为一种数据存在（升级前设置的、超过 72 字节而哈希不了的旧密码），但它意味着**任何一条新写入路径漏掉哈希，那一行都照常能登录、界面上看不出任何异常**。

**明文行的迁移在 `runWebServer` 里做，不在 `database.InitDB` 里。** `InitDB` 也被 `a-ui setting -show` 这类只读子命令调用（`TestCurrentSettingsIsReadOnly` 守着「不写库」）。迁移是启动时一次性全量做，不是「下次登录时顺手升级」——后者会让一个长期不登录的账号永远以明文躺在库里。

**会话里只有用户 id、用户名和一个指纹，绝不放 `model.User`。** 会话 cookie **只签名不加密**（`cookie.NewStore(secret)` 只给了一把签名密钥），放进去的东西在浏览器端和链路上都读得到；改动前整个 `User` 连同明文密码都在里面。指纹是 `sha256(用户名 + 库里的密码值)`，`session.GetLoginUser` **每个请求回库核对一次**：用户名或密码一变（含另一个进程经 `a-ui setting -password` 改的），此前签发的全部会话当场失效。会话存在客户端，服务端没有别的办法吊销它，所以这次查库不能为了省一次 SQLite 读而缓存掉。改密码的那个会话由 `updateUser` 重新签发，不然管理员改完就被踢出去。

**限速与日志用的来源 IP 走 `getRemoteIp`（`web/controller/util.go`），不用 `c.ClientIP()`。** gin 1.7.1 默认信任任意来源的 `X-Forwarded-For`。`getRemoteIp` 只在 TCP 对端是本机回环（即请求由本机 Caddy 转发）时才读这个头，并且取**最后一段**——那一段是 Caddy 自己追加的，前面各段访客可以随便写。无域名安装的拓扑下面板直接暴露，这个头完全不可信。`session.isSecureRequest` 对 `X-Forwarded-Proto` 是同一个判据。

**登录限速只按来源 IP 计，刻意不按用户名锁**（`web/controller/login_limiter.go`，10 分钟内 5 次失败锁 15 分钟）：只有一个管理员，按用户名锁等于让任何人都能把他锁在门外。IPv6 按 /64 计数。状态在包级变量里而不是 controller 实例上——面板「重启」是 SIGHUP 重建 `Server`，挂在实例上的话点一下重启就把锁定清掉了；真正清空它的是进程重启（`a-ui restart`），那也是管理员把自己锁住时的出路。表满时只回收已过期的记录，**绝不为了腾位置解除别人仍在生效的锁定**。

**密码错与验证码错对外是同一句话，且登录是单次请求。** 是否开启两步验证随登录页模板下发（`two_factor`），页面据此显示验证码输入框。不做成「密码对了再问验证码」的两步流程：那会在第一步告诉攻击者密码已经猜对。验证码错误同样计入限速，否则 6 位数字可以直接穷举。

**CSRF 防护靠「非只读请求必须带 `X-Requested-With: XMLHttpRequest`」**（`web/csrf.go`），没有 token。这个头由 `web/assets/js/axios-init.js` 全局加上；跨站表单加不上自定义头，跨站 fetch 想加就得先过 CORS 预检，而面板不响应预检。两条后果：**新增任何不经 axios 的非 GET 请求（原生表单、`fetch`、`sendBeacon`）都会被 403**（`TestNoStateChangingRequestBypassesAxios`）；动了 `axios-init.js` 那一行，面板上所有按钮一起 403，而 Go 侧别的测试一条都不会红（`TestAxiosSendsTheHeaderCSRFGuardRequires`）。`/logout` 仍是 GET，可被跨站触发，后果只是被登出。

**两步验证的三个 key（`twoFactorSecret` / `twoFactorPending` / `twoFactorLastStep`）刻意不进 `defaultValueMap` 与 `entity.AllSetting`**，只经 `getOptionalString` 读写：进了 `AllSetting` 就会随 `/aui/setting/all` 下发给浏览器。`twoFactorSecret` 非空即表示已开启。四条不变量：

- **先用一个有效验证码确认，才算开启**（`TwoFactorService.Enable`）。只生成密钥不算——扫码失败或验证器时间不对的话，开启后第一次登录就把管理员锁在门外。
- **已开启时拒绝重新生成密钥**（`Begin`），否则任何拿到会话的人都能悄悄把验证器换成自己的。
- **记住上一次接受的时间步，只接受更新的**。一个验证码在 ±1 步内最长有效 90 秒，不记的话可以被重放；开启时用掉的那个码也算在内。「读上次的步 → 校验 → 写回」由 `twoFactorMu` 串行化。
- **读不出开关状态时拒绝登录**（`Enabled` 返回 error），不当成没开：否则一次库锁就能让第二个因素凭空消失。

`a-ui setting -reset` 会清空 settings 表，因此**顺带关闭两步验证**；`a-ui.sh` 的 `reset_user`（菜单第 4 项）也会关闭它，并且把 `-disable2fa` 写成**独立的、允许失败的一条命令**——管理脚本永远来自 main 分支，而二进制可能是回退后的旧版本，不认识这个参数；并进同一条命令的话旧二进制会整条报错，连账号密码都重置不了。

**回退到哈希上线之前的版本后登不上面板**：旧二进制拿明文去比哈希。救法是 `a-ui setting -username x -password y`（旧二进制会写回明文，再升级时启动迁移又把它换成哈希）。回退的二次确认框（`panel-version.js`）无条件提示这一条——前端判断不了目标版本在哪一边。

## 面板版本与一键更新

侧栏底部常驻版本号（`config.GetVersion()`），有新版打红点，点开可更新或回退到最近 5 个版本。设计文档在 `docs/superpowers/specs/2026-09-05-panel-version-update-design.md`。

**版本判定不做语义化解析。** 仓库 tag 格式不统一（`0.3.4.4` 与 `v1.2.10` 并存），字符串比较会把 `v1.2.9 > v1.2.10` 判反。改用 GitHub releases 列表的天然顺序：当前版本等于第 0 条即最新，在列表里且下标 > 0 即有更新，**不在列表里则既不打红点也不显示「已是最新」**（本地开发版 `config/version` 就是这种情况）。拉 `per_page=10` 但回退列表只给前 5 条——`KnownCurrent` 用全部 10 条判定，落后 6~10 个版本的管理员恰恰最需要看到红点。

**更新必须经 `systemd-run` 起独立 transient unit 执行，不能直接 `os/exec`。** 面板的子进程与面板同在 `/system.slice/a-ui.service` 这个 cgroup 里（实测确认 xray 就在里面），而 `install.sh` 会 `systemctl stop a-ui`，默认 `KillMode=control-group` 会把更新脚本一起杀掉——脚本死在 `rm -rf /usr/local/a-ui/` 前后，留下一台面板已删一半、服务已停、且因 `Restart=no` 不会自愈的机器，只能 SSH 上去手动重装。2026-09-05 实测：`systemd-run` 的 unit 在父 service 被 stop 后存活，而**加了 `setsid` 的对照组仍被杀死**——`setsid` 改的是会话不是 cgroup，不要拿它替代。

**tag 是命令注入路径，两道防线都必须硬拒绝。** 它会被拼进 `bash -c` 的字符串并以 root 执行：先过 `^[A-Za-z0-9._-]{1,64}$`，再必须精确出现在缓存的发布列表里。第二道顺带实现了「只能回退到最近 5 个版本」。这与 `routing_validate.go` 的 fail open 取向**相反且必须相反**：那里放行的是「没法证明非法」的配置，最坏后果是 xray 拒绝启动；这里放行的是一段以 root 执行的字符串。

**英文安装包跑 `install_en.sh`**（`upgradeScriptURL`：安装目录里有 `a-ui_en.sh` 就是英文包，两个包的二进制相同、面板自己分不出来）；改动前写死 `install.sh`，英文机器点一次更新就换成中文包与中文菜单。

**`Updatable` 前置检查挡住 Docker 与本地开发**（非 Linux / 找不到 `/usr/local/a-ui/a-ui` / 找不到 systemd 单元 / 没有 `systemd-run`）。在容器里跑 `install.sh` 是纯粹的破坏。`UnsupportedReason` 要具体到哪一条没过并原样显示给管理员。

**回退有两个后果需要写进二次确认框。一是数据库不回滚**，`AutoMigrate` 只加列不删列，数据不丢但新功能失效；二是回退到密码哈希上线之前的版本后无法用现有密码登录（见「登录与会话安全」）。xray 核心不再是回退的后果——`install.sh` 的 `restore_or_install_xray` 会在解压新版面板前把机器上现有的 `xray-linux-<arch>`/geo 数据备份好再原样恢复（见「运维脚本」一节），回退到 v1.2.8 之前的面板也不再会把核心一并拖回没有 `RoutingService` 符号的 Xray 1.4.x——这是本次改造顺带修掉的一个坑，`web/assets/js/util/panel-version.js` 的二次确认框文案已同步改写，不要把这条后果加回去。另有一条不写进 UI 但要记住的偏差：`install.sh` 无论装哪个版本，它自己和 `/usr/bin/a-ui` 都是从 **main 分支**拉的最新版，所以回退得到的是「旧二进制 + 新管理脚本」——改动 `a-ui bootstrap` / `a-ui setting` 的参数时要考虑这一点。

**回退的目标版本很可能根本没有 `/server/panelVersion`——`pollUpgrade` 必须把 404 与「连不上」分开处理。** 版本管理本身是 v1.6.0 才加的接口，回退列表里更早的版本一条都没有，所以这不是边缘情况而是回退的常态。面板 stop 期间不会出现 404：装了 Caddy 的拓扑下 upstream 拒绝连接是 502，没装 Caddy 的 REALITY 拓扑下连接直接被拒、axios 连 `response` 都拿不到。因此 404 是一个可靠信号——有进程正在这个地址上服务，只是它没有这条路由，据此直接判定「面板已就绪」。把 404 并回「连不上 = 正在重启」那一支（改动前就是如此），界面会白转满 3 分钟再报一句「更新可能失败」，而回退其实早就成功了：实测 v1.6.0 → v1.5.0 从下发到新进程就绪只用 4 秒。此路径下版本号无从核对，`done` 的文案**不能**沿用「更新完成，当前版本 X」——那里显示的 `panelVersion.current` 仍是更新前的旧值，照原样显示等于报一个假版本号，改为报 `upgradeTarget` 并说明侧栏版本入口会随之消失、此后只能 `a-ui update`。

**版本缓存不落库。** 新增设置项要同步改 5 处，漏掉 `models.js` 那一处会让**整个保存配置接口失败**；为一份重启后 10 秒内自愈的缓存付这个代价不划算。`PanelVersionJob` 每 6 小时刷新，`Server.startTask` 里另有一个延迟 10 秒的首次触发——`cron.AddJob` 的首次执行在一个完整周期之后，不做延迟触发新装的面板要等 6 小时才显示版本状态。

**拉取失败保留上一次成功的数据，只写 `LastError`。** 清空会让界面从「有新版可更新」退回「尚未检查」，且 tag 白名单变空会让更新按钮全部失效——一次网络抖动就把功能整个关掉。同理 `CheckedAt` 表示「上次**成功**检查」的时刻，不被失败的刷新改写。

**前端版本区走 Vue mixin（`web/assets/js/util/panel-version.js`）。** `common_sider.html` 被四个页面共用，但每个页面各有一个 `new Vue({el:'#app'})`，data 互不相干——少给一个页面挂 mixin，那个页面就会引用 undefined。mixin 的 `data` 是函数、根实例的 `data` 是对象，Vue 的 `mergeDataOrFn` 会正确合并，不用改现有页面的写法。

## 运维脚本

四个 shell 脚本必须成对维护，改一个就要同步另一个：

- `install.sh` / `install_en.sh` — 一键安装，从 GitHub Release 下载 tar.gz 解压到 `/usr/local/a-ui/`，安装管理脚本到 `/usr/bin/a-ui`，注册 systemd。有域名分支（`setup_wizard` → `domain_flow`）还会装 Caddy（官方源优先）并让它接管 80/443。若这两个端口已被 nginx/apache/caddy 占用，脚本走 `handle_existing_web_server`：列出对方当前服务的站点、备份其配置目录到 `/root/<name>-backup-<时间戳>.tar.gz`、**停用而非卸载**（`systemctl stop`+`disable`，软件包与配置全部保留，`systemctl enable --now <name>` 一条命令即可回滚），且必须输入完整的 `yes`（不是 `y`）才继续；占用者是未识别的进程则直接中止，不做任何猜测性操作。

**`bin/xray-*` 现在是发版包里的兜底种子，不再是用户机器上实际运行的核心。** 全新安装（`bin/` 下没有旧核心可备份）由 `restore_or_install_xray` 调 `a-ui xray -update latest` 去装 GitHub 上的最新发布；更新或降级面板时，`backup_xray_assets`（`systemctl stop` **之前**执行，见函数注释）把机器上现有的 `xray-linux-<arch>`/`geoip.dat`/`geosite.dat` 备到 `/usr/local/a-ui-xray-backup-*`（刻意不用 `/tmp`：这三个文件加起来能到 60~70MB，systemd 发行版的 `/tmp` 常是内存 tmpfs，小内存 VPS 装不下就会 fail close），解压新版面板后原样恢复回去。两条路径都**不会**让实际运行的核心退回到仓库里那一份——`bin/xray-*` 只在恢复失败或首次安装时的兜底拉取也失败时才会真正派上用场（fail open，退回能用的旧版本而不是让安装失败）。`ReplaceXrayFiles`（`web/service/server.go`，供 `a-ui xray` 子命令调用）与面板「切换版本」按钮走的 `UpdateXray` 共用 `openXrayZip`/`extractXrayFiles` 这两个包级函数，区别只是前者不碰进程（一次性子进程，起的 xray 会随进程退出一起死掉）、后者会停核心再重启。

这条链路上有两处**看起来多余、实际都在防同一件事**（核心已经坏了而每一层都说成功），改动时不要顺手简化掉：`extractXrayFiles` 是**全有或全无**的——三个条目先写成同目录的 `.tmp` 再一起 `os.Rename`，中途失败一个目标文件都不动；原地写的话，写坏的核心会被安装脚本 `chmod +x`，还配上一句「将使用安装包内自带的版本」，而自带的那份恰恰已经被这次失败的写入吃掉了。安装脚本的拉取分支则在拉完之后跑一次 `xray -version`：`a-ui xray` 退出 0 只说明文件写下来了，发布包损坏与架构不匹配照样是 0，而这两种核心装上去之后 `Process.Start()` 不回传失败、`/server/status` 照样返回 `running`。

**改造之前，「发版包会覆盖用户机器上的核心」这条一直是隐性的**，直到配置热更新上线才暴露：仓库里的两个 Linux xray 二进制从 `first commit` 起就没动过，是 Xray 1.4.x 时代（go1.16.2）的构建，**里面根本没有 `RoutingService` 符号**，路由热下发在它上面必然连不上、退回整进程重启（`tryHotApply` 的失败兜底按预期工作，所以不报错、只是功能静默失效）。v1.2.8 起已把它们更新到与 `go.mod` 里 `xray-core` 同 commit 的 26.7.28。**这个坑现在连带修掉了一半**：降级面板到 v1.2.8 之前不再会把核心也拖回 Xray 1.4.x（核心不受降级影响，见上段）；仍然可能踩到它的唯一路径是一台从未装过面板、直接冷启动跑旧版仓库代码的机器。

**仍然建议 `bin/xray-linux-amd64` / `bin/xray-linux-arm64` 与 `go.mod` 的 `xray-core` 同版本，但耦合方向只有一个：面板旧、核心新是安全侧，反过来才危险。** 面板内的 `infra/conf` 负责把管理员在界面上填的配置编译成 typed message 再下发给 gRPC（`xray/api.go` 的控制面热应用）——「面板旧 + 核心新」顶多是核心的新协议/新字段用不上；「面板新 + 核心用旧版 `infra/conf` 编译」才会生成核心读不懂的配置，而且这条链路上没有任何一层会报错。`web/service/xray_hot_reload_e2e_test.go` 的 `requireXrayRoutingService` 守着测试环境这一侧：核心不提供 `RoutingService` 时它跳过并说明原因，而不是以「PID 变了」这种和真实缺陷无法区分的形式失败。核对版本用 `go version -m bin/xray-linux-arm64`（读 Go 构建信息，不需要在目标平台上执行）。**不要为了「保持同版本」去主动降级用户机器上已经在跑的核心**——那正是这次改造要防的事，`bin/xray-*` 只是种子，不是需要与用户机器同步的镜像。
- `a-ui.sh` / `a-ui_en.sh` — 安装后的管理菜单（0-17 项：安装/更新/卸载、重置账号密码、端口、启停、开机自启、BBR、acme 申请 SSL、定时任务）。同时支持 `a-ui start|stop|restart|status|log|update|clear|geo|cron` 等直接子命令。`update_geo`（`a-ui geo`，也是 geo 定时更新任务）必须**先下载到临时目录、用真实 xray 校验通过后才替换并重启**，任何一步失败都保留现有文件、不重启：它由 cron 无人值守地跑，坏数据落进 `bin/` 会让随后的重启起不来 xray、整机断网。`curl` 的 `-f` 不能省——不带它时 GitHub 的错误页照样退出 0。`update_geo_script_test.go` 用真实 xray 守着两个脚本的这条路径。证书菜单（`ssl_cert_issue_*`）：域名先过 `valid_cert_domain` 再用（改动前不校验也不加引号，直接回车时签发失败后的清理是 `rm -rf ~/.acme.sh/`，acme.sh 本体与其它所有域名的证书一起删光）；「已有证书」按 `--list` 的主域名精确比对（`acme_cert_exists`）；失败清理 `remove_acme_domain` 连 `_ecc` 目录一起删；证书装到按域名命名的 `/root/cert/<域名>.fullchain.cer` / `.key` / `.ca.cer`（改动前固定写 `/root/cert/fullchain.cer`，与 Caddy 证书同步 `a-ui-cert-sync` 及别的域名互相覆盖，证书与私钥配不上对）；拒绝 `a-ui-cert-sync` 正在管理的那个域名；`install_acme` 先下载再执行并检查 `~/.acme.sh/acme.sh`（`curl | sh` 下载失败时也退出 0）；端口不是 1-65535 的数字时真的改用 80。`cert_menu_script_test.go` 守着这些。

脚本里硬编码了仓库地址 `SienFeng/AetherUI`，fork 后需一并修改。

安装与更新（`fetch_release`）**先验证、后替换**：下载到 `/usr/local/a-ui-update-XXXXXX`（全程校验 TLS），核对 `SHA256SUMS`，`tar -tzf` 且每个条目都在 `a-ui/` 下、不含 `..`，`--no-same-owner` 解压，新二进制能跑 `a-ui -v`，**之后**才备份 xray、停面板、把旧目录挪开换上新的；换上之后到管理脚本装好之前任何一步失败都把旧目录放回去并重启面板。改动前先删旧安装再 `tar zxvf`，一个不是 tar 包的 200 响应就能让机器既没有面板也没有 xray。几条跨语言的契约，改 Go 代码时要守住：`a-ui -v` 不碰数据库、在任何初始化之前返回；`a-ui setting -show` 保留 `Port:` / `Listen:` 两行（`set_port`、`reset_config`、卸载都在解析）；`a-ui setting` 失败必须非零退出，成功时的输出里不能出现 `failed`（脚本两样都查——旧二进制失败也退出 0）。`systemctl daemon-reload` 紧跟在拷贝 unit 之后（安装、`a-ui update`、面板一键更新都走这条路）。
- **定时任务**用 `cron_replace_lines` / `cron_drop_lines` 经管道写 `crontab -`，幂等、不落临时文件（改动前固定写 `/tmp/crontabTask.tmp`，本机任何用户都能预先放一个文件让它被装成 root 的 crontab）；`crontab -l` 因为「没有 crontab」以外的原因失败时拒绝改写。
- **Caddyfile 里面板的站点块包在 `# BEGIN a-ui managed site: <域名>` … `# END a-ui managed site` 之间**（`write_caddyfile` 写、卸载按标记删，中英文完全一致）：这是 `install.sh` 与 `a-ui.sh` 之间的契约，改标记就要两边一起改。没有标记的旧安装，卸载只打印手动处理的说明。
- **改面板端口**（菜单 `set_port`）要求 1~65535、端口空闲；面板在 Caddy 后面（Caddyfile 反代到当前端口，且面板只监听回环或 Caddy 在运行）时拒绝，指向「配置域名与伪装站」菜单——只改面板端口、不改 Caddyfile 就是把自己锁在门外。
- **`update_geo` 换上新数据重启之后，等面板重新生成 `bin/config.json` 再用新数据校验一次**：热应用不写这个文件（只有 `Process.Start` 写），换数据之前那次校验用的可能是旧配置。新数据不过、旧数据过就换回旧数据再重启并返回 1。
- **救援提示里的 `a-ui setting …` 要写全路径 `/usr/local/a-ui/a-ui setting …`**：`/usr/bin/a-ui` 是管理菜单脚本，没有 `setting` 子命令。

## 已知偏差与注意事项

- **上游文档宣称的许多功能并不存在于本代码库**：无 Telegram bot（全仓库无任何相关代码）、无 Reality、无 `xtls-rprx-vision`、无客户端级流量统计与到期限制（并发限制、限速、地区限制等都是本仓库自己加的）。前端每个协议表单只编辑 `settings.xxxes[0]`，即**一个 inbound 一个用户**。README 已于本仓库删除，**判断功能是否存在一律以代码为准**。
- 用户密码以 bcrypt 哈希存储，认证链路的全部约束见「登录与会话安全」一节，涉及认证的改动请提高审查标准。
- `go.mod` 声明 `go 1.27.0`，CI（`.github/workflows/ci.yml`）用 `actions/setup-go` 的 `go-version-file: go.mod` 读同一个版本构建，不在工作流里另行硬编码。`xray-core` 锁定在 `v1.260327.1-0.20260728075948-5ca6f4b7d4dc`，与仓库里 `bin/xray-*` 那份种子核心的 26.7.28 同一个 commit。它不再只是 gRPC stats 客户端：`xray/api.go` 的控制面热应用还依赖它的 `infra/conf` 把面板发出的 JSON 编译成 typed message 再下发给 gRPC，用旧版本的解析器编译不出新协议/新字段的配置——但**这条耦合的另一端是用户机器上实际运行的核心，不再是 `bin/xray-*`**（`install.sh` 现在会保留机器上已有的核心，`bin/xray-*` 只是兜底种子），耦合方向与「仍然建议同版本」的确切含义见「运维脚本」一节。gin 仍是 1.7.1。代价是二进制体积从约 24 MB 增长到约 40 MB（darwin/arm64 本地实测约 39 MB）。
- `bin/xray-darwin-arm64` 在 `.gitignore` 中，macOS 本地跑面板需自行下载对应 Xray 二进制放入 `bin/`，否则 `RestartXray` 必然失败（面板本身仍可访问）。
- **`web.go` 的 `getHtmlTemplate` 吞掉 `ParseFS` 错误**（`// ignore`）。一个语法错误的模板会被静默跳过，直到渲染时才报 "template not found"。所以改完 `web/html/**` 光靠 `go build` 无法发现问题。`web/html_test.go` 的 `TestAllTemplatesParse` 走同样的遍历但不忽略错误，改完模板跑它即可。
- **Vue 指令写在根元素之外是死代码，且完全静默。** Vue 2 只编译 `el` 指向的那棵子树。分流页的三个 `<a-modal>` 曾整块落在 `<a-layout id="app">` 之后——页面渲染完全正常、数据也照常加载，但所有「添加 / 编辑」按钮点了毫无反应（`visible = true` 改的是没有任何绑定的数据），控制台不报任何错。弹窗要么留在 `#app` 内，要么照 `inbound_modal.html` 的做法给它自己的根元素和 `new Vue({el:'#xxx'})`。`web/html_test.go` 的 `TestVueDirectivesLiveInsideAVueRoot` 对所有顶层页面守这条不变量（用 `golang.org/x/net/html` 解析渲染结果，比对 `v-*` / `@*` / `:*` 属性的位置）。
- **ws 入站的「接收 PROXY protocol」（`acceptProxyProtocol`）开错方向是静默的。** 它让入站从连接开头读一段 PROXY protocol 头以拿到真实客户端 IP，只在本入站确实由 VLESS/Trojan 的 fallback（`xver=1/2`）或支持 PROXY protocol 的反代转发时才能开；直连的客户端不发这段头，核心会一直等、握手失败，而 `run -test` 照样 `Configuration OK`、面板照样 `running`。键名和层级同样没有保护——`infra/conf` 从不调用 `DisallowUnknownFields`，写错就是纯装饰。两条测试成对守着：`xray.TestWsAcceptProxyProtocolIsReadByCore` 钉「核心读得到」（`infra/conf.WebSocketConfig`，会在核心升级换掉解析器时变红），`web.TestWsStreamSettingsEmitsAcceptProxyProtocol` 钉「前端确实发出这个键」。
- **`web/assets/ant-design-vue@1.7.2/antd.min.css` 是被改过的 vendored 文件，不要覆盖它。** antd 1.7.2 的主色编译在 Less 产物里，而本项目没有构建链，换主色的唯一办法就是直接改这份 CSS（302 处，见 `web/assets_theme_test.go` 的映射表）。出厂的 `#1890FF` 白字只有 3.24:1，够不上 AA；现在整体换成登录页那套已核算的 `#1266D6`（5.39:1）。**hover 档（`#40a9ff` → `#0f58bc`）方向是刻意反转的**——antd 出厂在 hover 时把蓝**调浅**，而 `.ant-btn:hover` / `a:hover` / `.ant-tabs-tab:hover` 这些都是白底上的**文字**色，调浅等于降到 2.52:1；调深之后是 6.68:1。重新下载一份 antd 覆盖上去，全站配色会整体退回且**没有任何一层会报错**，`TestAntdPrimaryPaletteIsRecolored` 就是为了把这个静默失效变成一次响亮的失败。同理，这份 CSS 的 `<link>` 现在**必须带 `?{{ .cur_ver }}`**（`TestStylesheetsAreCacheBusted` 守着）：assets 下一切都是 `max-age=31536000`，此前它从不带版本号是因为它从未变过，现在它会变了。
- **in-DOM 模板里不要写 camelCase 的事件与 prop。** HTML 解析器把属性名一律转成小写：`@pressEnter` 变成 `@pressenter`，而 Vue 2.6 的 `$emit` 按原名精确匹配、antd 1.7.2 发的是 `pressEnter` / `visibleChange`（也不发连字符形式），于是监听器永远不触发、不报错。事件改用原生事件（`@keydown.enter.native`；Vue 的 `.enter` 按 `event.key` 判断，Safari 确认输入法候选的那次回车也报 `key="Enter"`（keyCode 229），要与 antd 同口径就再判 `$event.keyCode === 13 && !$event.isComposing`，见 `access_log_modal.html`）或 watch 组件的 v-model 状态，prop 写成 kebab-case。`web/html_test.go` 的 `TestNoCamelCaseAttributesInInDomTemplates`（SVG 属性除外）与 `web/routing_dom_attrs_test.go` 守着。
- **绝不要自闭合 antd 组件（`<a-icon type="x"/>`），文字会被静默吞掉。** 四个内页是 **in-DOM 模板**：服务端吐 HTML，浏览器先按 HTML 规则解析成 DOM，Vue 再编译 `el` 指向的那棵子树。而 HTML **不支持**非 void 元素自闭合——`<a-icon type="stop"/>后面的文字` 会被解析成 `<a-icon>` **开标签**，那段文字于是变成它的子节点；而 `a-icon` 这类组件不渲染默认插槽，文字就此人间蒸发，**图标、背景、tooltip、点击却统统正常**。v1.29.0 的入站风险列就是这么坏的：页面上一排只有底色没有字的小药丸，hover 还能弹出正确的 tooltip，没有任何一层报错，v1.29.1 修复。注意这条只对 in-DOM 模板成立——Vue 自己的 `parseHTML` 认自闭合，所以写在 JS 字符串模板里（如 `component/inbound_info.html`）是合法的；但本仓库两种模板混用且最终渲进同一份 HTML，与其每次先判断自己改的是哪一种，不如**一律写显式闭合**。`web/html_test.go` 的 `TestNoSelfClosingAntdComponents` 守着这条。
- **`a-tag` 的 `color` 只认那张预设色表，传别的字符串会渲染成白底白字。** ant-design-vue 1.7.2 的预设只有 `pink/red/yellow/orange/cyan/green/blue/purple/geekblue/magenta/volcano/gold/lime`；传 `'default'`（或任何不在表里的值）会被当成**自定义颜色**——`getTagClassName` 加上 `ant-tag-has-color`（该类强制 `color:#fff`、`border-color:transparent`），而 `getTagStyle` 吐出的 `background-color:default` 是无效 CSS 被浏览器丢弃、背景留在 `.ant-tag` 默认的 `#fafafa`。白底白字无边框，对比度 1.02:1，整个标签在页面上**隐形且不报错**。要中性样式就传 `undefined`（落回原生的 `rgba(0,0,0,.65) on #fafafa`，约 5.6:1）。v1.23.0 曾为了修另一个对比度问题把 `rgba(0,0,0,.25)`（1.84:1）换成 `'default'`，结果对比度反而更低。UI 重构之后全站已不再使用 `a-tag`（改用 `custom.css` 的 `.chip` / `.status-badge`），这条记在这里是因为它约束的是将来任何一处重新引入 `a-tag :color` 的写法。
- **`a-tabs` 的非活动面板仍在 DOM 里**，只是被隐藏。写选择器或做页面自动化时必须限定到 `.ant-tabs-tabpane-active`，否则会命中隐藏面板里的同名元素。
- **面板「切换版本」与 `a-ui xray -update` 只换核心，机器上已有的 `bin/geoip.dat` / `bin/geosite.dat` 一律保留**，只在目标不存在或为空时才从发布包里解出（`extractXrayFiles`，`TestExtractXrayFilesKeepsExistingGeoData` 守着）。改动前会一并覆盖：Xray 26.10.21 起发布包自带的 geosite.dat 从约 11MB 的增强版换成了约 2.3MB 的基础版，**不含 `china-list`**，引用它的配置在切换后加载失败、xray 起不来，降级回 26.9.9 又被那一版包里的增强版覆盖回来——表征像新核心有 bug，实际是数据被换了。geo 数据只由 `a-ui geo`（先校验再替换）更新。这两个文件也是仓库跟踪的发版种子：当前这份约 10.5MB、**含 OPENAI 与 CHINA-LIST 类别**，不要把它们还原成更旧或基础版的数据。
- **测试的工作目录**：`xray.GetBinaryPath()` 返回相对路径 `bin/xray-<GOOS>-<GOARCH>`，而 `go test` 的 cwd 是包目录。`web/service` 的 `TestMain` 因此 `os.Chdir` 到仓库根（这也与生产一致，systemd 的 `WorkingDirectory=/usr/local/a-ui/`）。这是**进程级副作用**：若今后在该包新增依赖包内相对路径（如 `testdata/`）的测试，请改用 `t.TempDir()` 或绝对路径。
- **面板报告的 xray 状态可能是假的，`bin/config.json` 现在也可能是假的。** `Process.Start()` 把 `cmd.Run()` 丢进 goroutine 后直接返回 nil，所以 xray 启动失败**不会**回传到面板。实测过一次配置冲突：xray 已经退出、全员断网，而 `/server/status` 仍返回 `state=running`、`errorMsg=""`。排查「面板说正常但用不了」这类问题时，**以 `pgrep` 为准，不要相信面板首页**。此前这里还建议「对 `bin/config.json` 跑一次 `xray run -test`」，热更新上线后这条不再可靠：`tryHotApply` 成功时只通过 gRPC 控制面把改动下发进正在跑的核心，**不会重写 `bin/config.json`**——该文件仍是上一次整进程重启（或面板启动）时写的那份，只有下一次真正触发重启才会被重新生成，中间这段时间它不反映核心的真实配置。确认核心当前真实状态，只能靠它的 gRPC 控制面：**路由决策**现在可以查——分流页「流量走向」的验证接口（`POST /aui/routing/rule/verify/:id`，见「域名分流管理 → 流量走向验证」）经 `RoutingService.TestRoute` 直接问正在跑的核心某个用户访问某个目标会走哪个出站；其余配置段（入站、出站内容、dns 等）仍没有现成的查询工具，只能靠重启换回一份准确的 `bin/config.json`，或读面板日志里 `热应用：` 开头的 Debug 行辅助判断。
- **xray 进程的状态读写有锁，别绕开。** `xray.Process` 的 proc/exited/exitErr/version/apiPort/config 只能经它自己的 `mu` 读写，`exec.Cmd` 只在 `Start` 起的那个 goroutine 里碰（改动前 `IsRunning`/`Stop` 直接读 `cmd.Process`/`cmd.ProcessState`，而它们由后台的 `cmd.Run` 写入）；`Start` 同步占位（`starting`），同时到达的两次 `Start` 只会起一个进程。`web/service` 的包级 `p` 与 `result` 经 `procMu`：不持 `lock` 的读取方一律用 `currentProcess()`，换进程用 `swapProcess`。这些竞争只有 `go test -race` 看得出来（`TestProcessStateIsSafeForConcurrentUse`、`TestXrayServiceStateIsSafeForConcurrentUse` 等），`make verify` 不开 `-race`。
- **`dns.servers` 认识的写法比它看起来的少得多。** 核心的分派表（`app/dns/nameserver.go:53-76`）只认 `localhost`（整串精确）、`https://` `h2c://` `https+local://` `h2c+local://` `quic+local://` `tcp://` `tcp+local://`、`fakedns` 与裸 IP 目标；**其余一律落进函数末尾那个 UDP 分支，把整个字符串当主机名去连**。所以 `udp://` `tls://` `quic://`（注意非 local 的 quic 不存在）看着天经地义，实测全部 `Configuration OK`，运行时却是一个指向不可解析主机名的 UDP 客户端——DNS 设置完全空转；而 `IP:端口` 是域名族地址，`url.Parse` 直接失败，xray **拒绝启动**（exit 23）。两侧的失败在面板上都看不见（`dns` 在 `hot_diff` 的 static 名单里必然触发整进程重启，而 `Process.Start()` 从不回传启动失败）。`entity.dnsServerSchemes` 的白名单因此必须与那张分派表一一对应，`web/service/setting_defaults_test.go` 每个形式一条用例，都在真实 xray 上 `run -test` 验证过。改动前的版本收 `udp://` `tls://` `quic://` 与 `IP:端口`，报错文案还在推荐 `IP:端口`。
- **SQLite 的自增主键 id 会被复用。** GORM 的 sqlite 驱动对 `primaryKey;autoIncrement` 生成的是 rowid 别名而非 `AUTOINCREMENT`，删掉最大 id 的行后，新插入的行会拿到同一个 id。任何「存 id 外键 + 被引用方可删除」的组合都要考虑这一点——旧引用会静默绑到新记录上，而且因为引用不再悬空，生成期的跳过防线也拦不住。分流子系统堵住了这条路：域名组与出站用 `CheckDomainGroupRefs` / `CheckOutboundRefs` 拒绝删除，入站用 `planInboundDetach` / `DetachInbound` 级联清理（两种手段的取舍见「域名分流管理 → 两道防线」）。**新增任何存 id 外键的表都要照做**。
- **cron 任务的 panic 现在会被截住，但不是所有 job 都有第二层。** `web/web.go` 的 `cron.New(...)` 已配 `cron.WithChain(cron.Recover(cronLogger{}))`：任何挂在这个 cron 实例上的任务（含每 10 秒的 xray 重启消费任务）发生 panic，都会被这层截住、由 `cronLogger` 带完整堆栈记进面板日志，不再杀掉整个面板进程。目前 `access_log_job.go` 的两个任务、`concurrency_job.go`、`shaping_job.go`、`traffic_cleanup_job.go` 在各自 `Run` 的首行加了 `defer common.Recover("<任务名>")`（`util/common/err.go`）作为更早的一层——它抢在 cron 那层之前拿到 panic，日志里能带上具体任务名，而不是只知道「某个 job 挂了」；`check_inbound_job.go`、`check_xray_running_job.go`、`ipdb_update_job.go` 的 `Run`、`subscription_job.go`、`xray_traffic_job.go` 还没有加这层，完全依赖 cron 那层通用兜底。**`ipdb_update_job.go` 的 `RunInitial` 是个不同的东西**：它由 `Server.startTask` 起的 goroutine 直接调用、根本不经过 cron，所以那层通用兜底覆盖不到，它首行的 `defer common.Recover` 不是「更早的一层」而是**唯一的一层**，去掉就是一个 panic 杀掉整个面板进程。`startTask` 里另一条同形的 goroutine（`PanelVersionJob` 的延迟首次触发）至今没有这层保护。**这不是「新 job 才有、旧 job 没有」的演进结果**——`ipdb_update_job.go`（没有这层）与 `concurrency_job.go`、`shaping_job.go`（都有）是同一个提交（`601a344`）加的，谁有谁没有只是各自实现时的疏漏，不代表任何时间线，不要据此推断「后来加的就补齐了」。**新增 job 一律照带 Recover 的写法办理**：`Run` 首行 `defer common.Recover("<任务名>")`。在这些路径上写代码仍要格外注意 nil map、越界等运行时 panic——多一层 recover 挡住的是「杀死整个进程」，挡不住「这一轮任务后续逻辑没跑完」。
- **退出计量池的 tag，它在 xray 里的 stats 计数器永远不会被回收。** `app/proxyman/outbound/outbound.go:131` 的 `RemoveHandler` 只从 handler 表里删对象，不注销计数器；`app/stats/command` 的 `StatsService` 也没有任何注销 RPC（`command.proto:85-92` 逐条核对过）。所以每个退过池的 `a-ui-meter-*` tag，它的两个计数器会留到 xray 进程退出为止，并且每次 `QueryStats` 都被返回一遍（值为 0）。好的一面是退池到下一次采集之间的残余字节不会丢；坏的一面是计数器集合只增不减。`MeterPoolService` 用**观测式**上限兜底：`RecordMetered` 数出「带计量前缀但不在当前池内」的条目数，超过 `meterStaleCounterLimit`（2000）就冻结换池（已在池内的域名照常计量），xray 任何一次整进程重启都会清空计数器、自动解冻。观测式而不是记账式，是因为它天然跨重启自愈——记账式要面板去跟踪「上一次重启是什么时候」，而那个状态它其实拿不准。
- **`DomainStat` 同一行里的 `Count` 与 `Up`/`Down` 不是同一批连接的统计量。** `Count` 来自访问日志，记的是**连接建立**时刻；`Up`/`Down` 来自每 10 秒一次的出站计数器采样，记的是**流量发生**时刻。一条 10:59 建立、传到 11:30 的连接，它的 1 次计数落在 10 点桶，字节分落在 10 点和 11 点两个桶。所以一个域名完全可能出现 `Count=0` 而 `Up=5GB` 的行——这不是 bug，把两者强行对齐需要连接级的字节数，而 xray 不提供（`common/log/access.go` 的 `AccessMessage` 没有任何长度字段，而且这条日志在连接**建立**时就写出了）。
- **半小时偏移时区下「今日」的边界切不准。** `InboundIPHour` 按 `AlignHourUTC` 对齐到 UTC 整点，而用量窗口的边界按面板时区算。整小时偏移的时区（含 UTC+8）下本地 0 点必然落在 UTC 整点上，能精确切；半小时或一刻钟偏移的时区（Asia/Kolkata、Asia/Tehran）下本地 0 点是 UTC 的半点，**边界那一个小时的字节会整块算进或算出**。刻意不改对齐方式——`database/model/sharing.go` 写了当初选 UTC 的理由：按本地时区对齐会重蹈 `TrafficBucket` 那个「管理员改一次时区、旧桶与新刻度不相交、历史整段消失」的坑。误差上界是窗口边界上的一个小时（「今日」是 1/24，「近 7 日」是 1/168）。
