# video_library 更新机制改造方案

日期：2026-12-01。状态：已实施；本文保留评审时的设计，运行与发布约定见 [统一更新机制](update-mechanism.md)。源码基线：`36c4d9c`。

工作区总方案：[四项目统一更新方案](../../docs/unified-update-plan.md)。本文件保留本仓独立可读的改造范围；未来公共协议文档随核心版本同步进各仓。

## 1. 本仓目标

统一更新中心只列出 `app`、`scraper`，分别更新 Go 主程序和 Python 刮削器。只修改刮削规则时，发布 Python 包即可。ffprobe 默认从系统 PATH 探测并使用；缺失时提示安装并加入 PATH，或在设置中选择可执行文件，不提供下载和更新。

公共规则：相同的 GitHub/镜像配置覆盖检查与下载；各组件独立版本；签名清单及 SHA-256 验证；任务结束后才替换；健康确认前保留旧版；主程序和组件路径/状态来自同一解析入口。

## 2. 当前已有实现与差距

| 源码 | 核对结果 |
| --- | --- |
| [SettingsView.tsx](../go/frontend/src/views/SettingsView.tsx) | 已有组件卡片和镜像设置；关于页写明“当前请手动更新应用，自动更新尚未提供” |
| [components.go](../go/components.go) | scraper、ffprobe 定义；在线/内置组件清单、6 小时缓存、安装与路径解析；ffprobe 更新后可刷新 Prober |
| [component](../go/internal/component) | 下载、验证、暂存安装和已装版本记录；现有布局为用户目录内的版本化组件目录 |
| [app.go](../go/app.go) | 刮削与组件操作已有共享锁和占用检查，应沿用其业务约束 |
| [build.sh](../tools/build.sh) | 将主程序 `$VERSION` 写入 Python `_version.py`，与旧文档所说的完全独立版本有差距 |
| [config.env](../tools/config.env) | `COMPONENTS="scraper"`，`BUNDLED="ffprobe"`；ffprobe 尚非独立发布项 |
| [release.yml](../.github/workflows/release.yml) | 组件文件名和资产数量断言仍按现有 app/scraper 关系编写，需要一起拆分 |
| [pyinstaller.spec](../python/packaging/pyinstaller.spec) | Python onedir 包；浏览器驱动应放用户数据目录，不能更新时跟随 `_internal` 丢失 |

## 3. 改造内容

1. 接入公共 `updatecore`，补主程序完整检查、下载、替换和重启功能；component 的可靠安装能力迁入同一核心。
2. settings 统一成一个更新中心；刮削页面上的缺失组件提示仍保留，但调用同一安装服务。取消两处各自维护清单、版本和状态。
3. Python `scraper` 整目录更新，保留 NDJSON 协议检查；项目身份不能与 grabber 的 scraper 混淆。协议不兼容时要求联合升级主程序或保留旧组件。
4. 安装位置按当前来源处理：随包 `tools/scraper/` 原位更新；已有 `<data>/components/scraper-<ver>/` 首次成功更新时迁到固定 `scraper/`，记录切换后才清旧目录。
5. 从组件列表、安装/卸载 API 和更新清单中移除 ffprobe，改为外部工具检测与设置：“显式可执行文件路径优先，否则探测 PATH”。显式路径无效时报错，清空恢复自动探测；提供选择文件和重新检测。新探测任务使用保存后的配置，已有任务继续完成，避免新旧 Prober 并发额度叠加。
6. 任务锁覆盖刮削、媒体导入/探测和主程序退出；下载期间可继续相关任务，到替换时停止新准入并等待已有任务结束。
7. scraper 外置程序可主动切换到应用管理版本；ffprobe 始终由用户维护，仅显示实际路径、来源、状态及缺失提示。设置检测和业务探测使用同一解析入口；修改系统 PATH 后提示可能需重启应用。
8. 不替换整个 `VideoLib/`，只替换目标 `.app/.exe` 或指定组件目录；媒体库数据库、收藏、评分、进度、刮削结果、会话和驱动缓存不进入更新删除范围。

## 4. 独立发版

- Go：`vX.Y.Z`；Python：`scraper-vX.Y.Z`；不增加 ffprobe 发布流程。
- Python 版本以 `_version.py` 为唯一输入，保持 pyproject 的动态版本来源；Go 构建不再覆盖它。冻结程序自述、包名和清单必须一致。
- 完整安装包组合 Go + scraper；日常只更新 Go 时下载标准包。
- 移除新包中 ffprobe 的随包配置与安装入口；不删除用户现有的随包或旧组件文件。默认探测 PATH，需要沿用旧副本时可在设置中选择该文件。
- 新客户端使用固定 `updates-stable` 索引。过渡期保留兼容旧客户端的 `manifest.json`，由同一元数据生成，不强迫旧客户端解析新 Schema。
- 旧版无 Go 自更新能力，首次手动替换到过渡版后才能使用后续统一主程序更新。

## 5. 本仓验收

| 场景 | 结果 |
| --- | --- |
| 只更新 Go | scraper/ffprobe 及媒体库用户数据不变 |
| 只更新 Python | Go 版本和摘要不变；新版本及协议正确；完成一条真实刮削 |
| ffprobe 检测与配置 | PATH 可用即使用；缺失提示安装；显式路径优先，清空恢复自动探测；新任务正确切换且无并发额度泄漏 |
| 刮削/导入中请求应用 | 当前任务不中断；替换与新任务准入互斥 |
| 配置路径与已安装组件同时存在 | 展示实际生效来源；更新非生效副本不能被报告为已切换 |
| Python `_internal` 缺文件或新版失败 | 验证失败并保留/恢复旧组件 |
| 完整包、轻量包、旧版本化目录迁移 | 三种安装均可升级；配置、驱动缓存与库数据保留 |

覆盖 Windows amd64、macOS arm64/amd64。实现后的本地验证与需实机确认的项目见 [统一更新机制](update-mechanism.md)。
