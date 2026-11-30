# video_library 多维优化探测

审查日期：2026-11-27（Asia/Shanghai）。基线：`07d9004`；初始工作区无未提交修改。核对了 `2c4191e` 结构统一、后续发布修正及当前 `xwang-ui v0.6.0` 界面。结论针对当前源码，不将既存问题一概归因于最近迁移。

覆盖索引/重建、异常扫描、缓存、文件访问、Python 图片下载、前端资源、打包与测试。只交付文档；所有破坏性复现都使用临时 SQLite、临时目录和模拟响应，未操作真实视频库，临时测试源码已清理。

## 优先级概览

P1 应优先处理数据丢失、错误消失状态和文件访问边界；P2 为缓存正确性、性能和发布可靠性改进。

| 编号 | 优先级 | 问题 | 证据 | 工作量 |
| --- | --- | --- | --- | --- |
| VL-01 | P1 | 重建索引清空用户数据，与界面“保留”承诺相反 | SQLite 复现、代码确认 | 中 |
| VL-02 | P1 | 部分目录不可读被当成文件消失；扫描未提供取消检查 | 临时目录复现、代码确认 | 中 |
| VL-03 | P2 | 媒体缓存只比较秒级 mtime，探测失败还可能固化旧信息 | 定向复现、代码确认 | 中 |
| VL-04 | P1 | 媒体路径校验未约束符号链接，可读取库外文件 | HTTP handler 复现 | 中 |
| VL-05 | P2 | 图片下载把非空 HTML 当成功图片，并在后续永久跳过 | httpx 模拟响应复现 | 小到中 |
| VL-06 | P2 | 图标字体约 4 MB，明显大于主 JS；长列表仍持续累计 DOM | 构建实测、代码确认 | 小到中 |
| VL-07 | P2 | 导入反复解析边车、逐文件串行探测、无变化时仍全量写入 | 代码确认；收益待测 | 中 |
| VL-08 | P2 | 共享归档断言仍有 SIGPIPE，复用打包和本地验证缺少严格契约 | Shell 复现、代码确认 | 中 |

建议先 VL-01/02，随后 VL-04/05/03；VL-06 可以独立进行。VL-07 在索引语义修正后优化，VL-08 在下一次发布前处理。

## VL-01：重建不能清空承诺保留的收藏、评分和进度

**依据**

- `go/frontend/src/views/SettingsView.tsx:292-309`：确认框明确写着“收藏、评分和进度按业务键保留”。
- `go/app.go:610-618`：`RebuildIndex` 先调用 `store.Reset`，成功后才导入。
- `go/internal/index/store.go:158-174`：`Reset` 对 `videos` 和 `user_data` 都执行 DELETE。
- `go/internal/index/store.go:1-10` 说明 `user_data` 无法从视频文件重建；业务键原本就是为保留用户数据设计的。

**复现**：在临时索引中导入一个文件并保存收藏，再调用同一个 `Store.Reset`。查询 `user_data` 的记录数为 0。该结果与界面承诺直接矛盾；并且如果后续目录不可读，重建还会在旧索引已清空后失败。

**解决方案**：把“重建派生索引”和“清空个人数据”拆开，前者保留全部用户数据。新索引先在 staging 表/数据库构建并校验，成功后事务切换；失败保留旧索引及收藏进度。若产品需要清空个人数据，应是独立、明确说明后果的操作，不应复用 `Reset`。

**验收**：收藏、评分、播放进度和播放计数在正常重建后不变；拔盘、扫描错误、取消和数据库写入失败时旧索引仍可恢复。提示文案与实际保留范围一致。

## VL-02：部分扫描失败不能作为“文件已消失”的依据

**依据**

- `go/internal/library/scanner.go:39-54,81-86`：演员目录读取失败只加入 `Issues`，扫描仍返回成功和其余候选。
- `go/internal/index/importer.go:39-64,201-225`：只要扫描返回的顶层 error 为 nil，就将全库先置 `missing=1`，再恢复本次发现的条目。
- `go/internal/library/scanner.go:39-139` 的目录遍历不接收 context；`go/app.go:564,606` 的扫描与导入不能在目录阶段及时取消。

**复现**：临时库先成功导入一个演员目录下的文件，再将该目录权限设为不可读并执行 `Import`。返回非致命问题 2 条，同时原来实际仍在磁盘的文件被置为 missing。测试结束已恢复权限并清理目录。

**影响**：移动硬盘/网络目录的临时读失败会让正常视频从默认列表消失，用户可能误以为被删除；取消慢扫描的响应也受目录访问阻塞影响。

**解决方案**：扫描结果携带完成范围和失败范围；只对已完整枚举的目录判定消失，失败目录保持上次状态并标为“未确认/暂不可访问”。读取文件信息失败不能默认为有效的零值信息。为目录遍历增加 context，目录之间、批次之间检查取消；对底层系统调用不可中断的情况明确保持任务状态，不提前发布部分结果。

**验收**：一个目录不可读时其他目录正常更新，失败目录不误报消失；真实删除在完整重扫后才置 missing；取消后不提交半次扫描；重试恢复可见状态且不会丢失个人数据。

## VL-03：缓存应区分“发现文件”和“成功探测文件”

**依据**

- `go/internal/library/scanner.go:104-107` 记录 `ModTime().Unix()`，只有秒级精度。
- `go/internal/index/importer.go:167-182` 的 `needsProbe` 只比较 mtime 或旧时长是否为 0，不比较文件大小或相对路径。
- `go/internal/index/importer.go:133-156,243-253`：探测失败时保留旧媒体信息，但本次文件大小、mtime 仍入库；下次可能认为旧信息已对应新文件。

**复现**：向 `needsProbe` 传入秒级 mtime 一致、文件大小已变化、旧时长非零的候选，返回 false。探测失败后的旧信息固化路径由源码确认，本次未模拟真实 ffprobe 失败全过程。

**解决方案**：记录最后一次成功探测的 `{relativePath,size,mtimeNs,probeVersion}`；另设探测成功/失败/待重试状态。失败时可以暂时展示旧数据，但不得把它标记为新文件的有效缓存。对修改后失败的文件采用有界退避重试，避免每次刷新都启动 ffprobe。

**验收**：同秒覆盖但大小改变、保留 mtime 的文件替换、同作品切换文件版本、探测失败后恢复，都能重新探测；未变化文件热扫描不启动额外 ffprobe。界面可区分缓存旧值和已确认的新值。

## VL-04：媒体服务应约束解析后的文件路径

**依据**

- `go/internal/media/handler.go:111-127` 的 `safeJoin` 只做字符串路径清理与前缀检查。
- `go/internal/media/handler.go:77-104` 后续直接 `os.Open(full)`，会跟随符号链接；路由也没有只允许已入库媒体文件的约束。
- `go/internal/media/server.go:27-44` 提供绑定 127.0.0.1 的随机端口服务。

**复现**：临时库中的 `link.txt` 指向同一测试根内、库目录外的 `outside.txt`。对 handler 请求 `/media/lib/link.txt` 返回 200，并读到库外内容。未打开公网服务，也未读取任何真实私有文件。

**解决方案**：在共同文件打开入口使用库根约束的文件系统操作，验证链接最终目标仍在允许范围；若确实支持链接到外部媒体，需要显式登记允许目标。按媒体条目 ID 解析实际资源可以进一步缩小访问集合，图片与视频入口遵循相同规则。仅先 `EvalSymlinks` 再普通 open 仍有检查到使用之间的竞态，应优先采用根目录约束或不跟随链接的打开方案。

**验收**：库内合法文件、库内合法链接、外部链接、链接目录、编码后的路径和链接在检查后变化；库外目标均不能被默认返回，正常 Range 播放不回归。

## VL-05：图片成功条件应包含内容验证和容量限制

**依据**

- `python/src/scraper/downloader.py:42-48`：已有非空文件直接算成功。
- `python/src/scraper/downloader.py:59-108`：只检查 HTTP 200、响应非空和落盘长度；没有图片类型/解码检查；`client.get` 将整个响应读入内存。
- 临时文件使用固定的 `dest.name + '.part'`，相同目标并发写入时也缺少独立临时文件。

**复现**：用 `httpx.MockTransport` 返回 HTTP 200、`Content-Type: text/html` 和非空 HTML。第一次下载返回 true 并保存成 `cover.jpg`；第二次仍返回 true，HTTP 请求累计只有 1 次，错误内容被缓存。

**解决方案**：流式下载并限制最大字节数；结合响应类型、文件魔数及轻量图片解码验证，不只信 Content-Type。写入唯一临时文件，验证通过后原子替换；对旧图片在首次使用/维护时验证并允许重下。网络重试区分可重试状态与确定性错误，避免反复下载同一错误 HTML。

**验收**：正常 JPEG/PNG/WebP、200 HTML、空响应、截断图片、超限响应、同一目标并发和覆盖失败；失败时保留原有有效图，错误缓存可以自动恢复。无需访问真实抓取站点即可完成这些回归。

## VL-06：优先缩小图标字体，再按规模优化列表

**依据**

- 本机 `npm run build` 的 `material-symbols-outlined-*.woff2` 为 **3,981.20 kB**，主 JS 为 **425.58 kB**（gzip 133.15 kB）。这是实际构建文件大小，非启动耗时测量。
- `go/frontend/assets/fonts/fonts.css:27-32` 整包字体使用 `font-display: block`；`go/frontend/src/styles/app.css:18` 的图标类使用该字体。
- `go/frontend/src/views/WatchView.tsx:119-136` 加载下一页时持续追加数据，`233-237` 直接枚举演员按钮；已有 250 ms 搜索防抖和请求代次检查，不应重复把这些写成缺失能力。

**解决方案**：先盘点 `Icon` 使用的有限图标，生成字体子集或静态 SVG，保持与 xwang-ui 的视觉规范一致。使用 SVG 时不再承担整包图标字体的加载成本。长列表在实际 DOM/内存数据超过阈值后增加虚拟化或分页，不必为小列表引入复杂缓存框架。

**验收**：比较构建前后资源大小、图标首次出现时间和断网冷启动；所有页面图标完整，无方框或文字闪现。连续加载数千项时测量 DOM 数量和滚动长任务，避免只以 JS 包大小判断性能。

## VL-07：减少热导入中的重复 I/O 和全量写放大

**依据**

- `go/internal/library/scanner.go:70` 已读取边车，`go/internal/index/importer.go:43-48,81-113` 又按演员读取一次。
- `go/internal/index/importer.go:129-162` 逐个等待 ffprobe；即使 `Prober` 有并发限制器，当前循环本身仍是串行。
- `go/internal/index/importer.go:201-225` 对所有旧行置 missing 后再全部 upsert，无变化热导入也全量写入。
- `go/internal/index/store.go:98-110` 单连接、TRUNCATE journal 会让导入写入期间的查询等待。

**解决方案**：扫描结果直接携带已解析元数据；先修正 VL-02/03，再以文件快照和边车版本比较决定增量更新范围。探测用小规模有界 worker pool，仍保留按磁盘类型降低并发的选项；合并进度事件。事务中只处理发生变化的条目和已完整扫描范围内的缺失状态，避免无条件改写全库。是否切换 WAL 要结合数据库真实落点、拔盘和备份策略验证，不能单凭“WAL 更快”直接替换。

**验收**：100/1,000/10,000 条目的冷导入、无变化热导入、少量修改场景，记录边车读取次数、ffprobe 次数、SQL 写入行数、事务时间和同时浏览延迟。失败/取消后的结果一致性必须保持，不以削弱检查换速度。

## VL-08：让打包复用与验证流程具有可核对的输入版本

**依据**

- 四仓的 `common.sh/build.sh/build.ps1/package.sh/package.ps1` 与打包契约逐字相同，现有包名/目录无需再次重构。
- `tools/package.sh:118,179` 在 `pipefail` 下用 `printf ... | grep -q`。本机 20,000 行同构归档名单实测有匹配仍返回 141；整包的 Python 条目较多，是实际需要覆盖的边界。
- `tools/build.sh:29-33,89-99`：`--package-only` 跳过编译却仍执行组件和 prebuild 钩子；若组件或 tag 改变，新清单源文件不代表已编译的旧 App 具有同一份内置清单。
- `.github/workflows/release.yml:118-123` 使用 `wails@latest`，Go 缓存则在 `98-103` 明确关闭；此处不能套用其他仓库“缓存路径漏配”的结论。
- 当前 `git ls-files '*_test.go'` 为 0，但本机 `go test ./...` 能运行本地已有测试；验证能力不随干净 checkout 分发。`python/tests/` 也被 `.gitignore:77` 忽略，本机 Python 测试通过不表示干净 checkout 具备同样覆盖。

**解决方案**：归档名单用文件或 here-string 检查；删除共享脚本重复组件函数定义并同步四仓。为构建记录 App 版本、目标平台、源码提交和内置清单摘要；复用打包必须校验这些输入一致，变更组件清单后需要重编 App，而非只重写生成文件。固定 Wails CLI 版本；发布前执行可在干净 checkout 重现的 Go/Python/frontend smoke 验证。遵守当前不强制提交忽略测试的规则，提供受版本管理的验证入口/合成样本策略时需与仓库政策保持一致。

**验收**：长名单有/无目标两类断言、旧 App 配新组件、不同 tag 复用、连续 tag/非 tag 本地构建、断网安装和 Windows/macOS 解压启动。不能仅看归档名称正确就认为内容版本正确。

**跨仓同步：修法与实测边界已定稿（2026-11-27，grabber 仓已落地）**

grabber 仓已按同一份文件改完，可直接作为四仓模板：断言统一改成「先落名单 → here-string」，即先 `names="$(unzip -Z1 "$zip")"`，再 `grep -q "^${PRODUCT}/tools/" <<<"$names"`。here-string 不经过写端进程，`grep -q` 一命中就退出也不会再顶出 141。

- 复现边界（4000 条目归档、tools 条目排在最前、总量远超管道缓冲）：旧写法 `printf '%s\n' "$names" | grep -q …` 在匹配**存在**时返回 1，即漏检；新写法返回 0。触发条件是「shell 内建 echo/printf 往管道灌大变量 + 匹配在前」，随条目数增长放大。
- 另一条边界：由 `unzip -Z1` 直接产出、不经变量回灌的写法，本机未复现 141（unzip 自己承担了写端行为），但仍一并改成 here-string——判定结果不应取决于写端是谁、缓冲多大。
- 本仓实际位置：`.github/workflows/release.yml:241` 是 `printf '%s\n' "$names" | grep -q '^VideoLib/tools/'`（标准包不含 tools，**漏检方向**：真带 tools 也静默通过）；`tools/package.sh:118,179` 同样是 `printf '%s\n' … | grep -q`，本仓为模板 B，两处都会执行。
- 四仓 `tools/package.sh` 在改动前逐字一致，同步时可用 grabber 仓那份直接覆盖，改完跑 `bash -n` 与 `shellcheck -S warning`。
- 本项目是模板 B，整包的 Python 条目多、tools 条目往往排在前段，是四处断言里最容易被漏检的一处，优先级最高。
- 验收补充：除「长名单早/晚命中」外，各造一份 tools 在前、tools 在后的归档，确认漏检方向（本该 die 却静默通过）与误报方向（本该通过却 die）都不再出现。

## 已完成验证与限制

| 检查 | 结果 |
| --- | --- |
| `go/` 下 `go test ./...` | 退出码 0，本机摘要 176 passed / 14 packages；包含本地已有测试，不代表干净 checkout 自带同等覆盖 |
| `go/` 下 `go vet ./...` | 退出码 0 |
| `python/` 下 `uv run pytest -q` | 85 passed |
| `go/frontend/` 下 `npm run build` | 成功；实际资源体积见 VL-06 |
| 临时 `TestParentAuditIndex` | 确认 Reset 清空用户数据、不可读目录被置 missing、同秒大小变化不重新探测 |
| 临时 `TestParentAuditSymlink` | handler 返回库外链接目标，HTTP 200 |
| 本地 httpx 模拟下载 | HTML 被保存并复用为有效图片，两次调用只发生一次请求 |
| `bash -n tools/*.sh`、四仓模板比较 | 通过、一致；长名单管道机制复现为 141 |

未执行真实站点、验证码流程、用户视频库压测、Windows 实机、桌面 WebView 视觉检查和正式安装升级。没有修改 SeleniumBase 版本或浏览器兼容逻辑；性能优化的实际收益需用文中的固定场景测量。

---

# 复核意见（2026-11-30）

复核基线仍是 `07d9004`。逐条对照源码、并按报告给的复现路径在本机重跑了一遍。
结论：**八条没有一条是编的**，事实层面基本准确；分歧集中在「严重度」与「修在哪一层」。
下面只记录判断上的改动与最终的修复落点，原报告正文保持原样以便对照。

## 一、判定调整

| 编号 | 原优先级 | 复核判定 | 调整理由 |
| --- | --- | --- | --- |
| VL-01 | P1 | **成立，应最先修** | 三处证据互相打架：`Reset` 删 user_data，而包注释、设置页文案、业务键设计都指向「重建后用户数据幸存」。不是取舍，是口径没同步 |
| VL-02 | P1 | 成立，但场景只有一个 | 库根 `ReadDir` 失败会让 `Scan` 直接返回 error、`Import` 早退，反而是安全的；只有「库根可读、某演员目录读不到」才命中。`Scan` 无 ctx 的实际影响可忽略（耗时在 ffprobe，那里已有 ctx） |
| VL-03 | P2 | **成立，前半段提到 P1** | 「探测失败仍写入新 mtime」比 mtime 精度更致命：失败被固化后永不重试。修它只要一行 |
| VL-04 | P1 | 技术成立，**威胁模型被夸大** | 服务只绑 127.0.0.1 随机端口；利用前提是「库里已存在指向库外的符号链接」，而能满足这个前提的人已经能直接读那个文件。价值在「防误伤」而非「防攻击」，P3 |
| VL-05 | P2 | 成立，但**修点不在 downloader** | 「已存在非空即成功」是刻意的增量续传语义，不该推翻；漏洞在写入前没有内容校验。流式下载与 `.part` 并发是过度设计（同 job 内下载串行、dest 由番号+序号决定） |
| VL-06 | P2 | 事实准确，**收益被高估** | 桌面应用从本地嵌入资源加载，不是网络下载；真正收益是安装包体积（整包 32 MB 里它占 1/8）。全项目只用 25 个图标名 |
| VL-07 | P2 | 事实准确，**排序错** | 边车被读两次是 N 次毫秒级 IO，属整洁问题；唯一有量级收益的是 `buildPending` 串行 await ffprobe —— `prober.New(path, 4)` 的信号量因此形同虚设 |
| VL-08 | P2 | 混合条，**最该先修的被排后** | `--package-only` 仍跑 prebuild 钩子、CI 用 `@latest` 这两个比 SIGPIPE 更实际。SIGPIPE 本机实测：真实整包 101 条目 → `exit=0`（不触发），造 20000 行才 141 |

## 二、对原报告的事实性修正

- **VL-08 的 SIGPIPE 当前不可能触发。** 真实整包 101 个条目（`unzip -Z1` 实测），
  远低于 64 KB 管道缓冲，`printf | grep -q` 不会提前 EPIPE。但 `package.sh` 上方那段
  注释本身就是在解决同一个坑（`unzip | grep -q`），却只改了一半 —— 属于「同类坑没
  除干净」，值得顺手改，但「下一次发布前必须处理」言过其实。
- **VL-08 的「整包 Python 条目较多」与实测不符。** 当前整包 101 条目、组件是
  onedir 形态，不是几千个碎文件。20,000 行的复现是构造出来的边界，不是本仓现状。
- **VL-07 的「重复解析边车」量级很小**：N 个演员 × 几 KB JSON，整次导入是毫秒级，
  它是代码整洁问题，不是性能问题。
- **VL-06 的长列表部分**：`PAGE_SIZE = 120`，无限滚动确实会累积 DOM，但那是「滚几
  千条之后」才出现的退化；用分页上限比引入虚拟化便宜得多，本轮未动。
- **VL-02 引用的 Issue 类别**：目录读失败被记成 `IssueSidecar`，语义错位，本轮新增
  了 `dir_unreadable`。
- **「测试不入库」不影响 CI 可信度**：CI 里根本没有 test 步骤，因此不存在「测试假
  绿」。它是既定仓库政策（`.gitignore` 明确写了「克隆后 `go test` 显示 no test
  files 属预期」），本轮未改。
- 补充一条原报告没提的：`store_test.go` 里既有 `TestUserDataSurvivesReimport`，也有
  `TestRebuildIndexClearsData`，但后者只断言 `videos` 清空，**没有任何测试保护
  user_data** —— 这正是 VL-01 能活到今天的原因。

## 三、修复记录（2026-11-30）

| 编号 | 落点 | 行为变化 |
| --- | --- | --- |
| VL-01 | `go/internal/index/store.go`、`importer.go`、`go/app.go`、`go/frontend`（无改动，文案现在与实现一致） | `Reset` → `ClearVideos`，只删 `videos`；新增 `index.Rebuild`：**先扫描、扫不出来直接失败**，成功后才清空再导入。失败时旧索引一行不动 |
| VL-02 | `go/internal/library/scanner.go`、`importer.go` | `ScanResult` 新增 `Complete`（已完整枚举的演员目录）；新增 `IssueDirUnreadable`；目录不存在（被删）算「完整枚举的空集」，读不进来则不进 `Complete`。消失判定改为逐条：只在范围内、且本轮没扫到的记录才置 missing |
| VL-03 | `go/internal/index/importer.go` | `needsProbe` 增加文件大小比较（同秒替换可检出）；**探测失败时不覆盖 `file_mtime`**，下次导入仍会重试 |
| VL-04 | `go/internal/media/handler.go` | 打开文件改走 `os.OpenRoot`（Go 1.26），符号链接越界直接失败；`safeJoin` 保留但降级为「字符串整理」，注释写明它不是访问边界 |
| VL-05 | `python/src/scraper/imagecheck.py`（新增）、`downloader.py`、`cli.py` | 写入前做内容判定：正文以 `<` 开头（HTML/XML）直接判失败、不落盘；认不出魔数但不像 HTML 的内容照旧保存并留 warning。`_verify_cover` / `_verify_shots` 改为「存在 + 非空 + 不是 HTML 伪装页」，只有确认为 HTML 时才删除以便重下 |
| VL-06 | `tools/subset-icons.py`（新增）、`go/frontend/assets/fonts/material-symbols-outlined.woff2` | 图标字体 **3,981 KB → 21 KB**（63 字形，25 个图标 + 连字输入字母）。保留 `FILL/GRAD/opsz/wght` 四个轴，实机截图核对填充态与描边态 |
| VL-07 | `go/internal/library/scanner.go`、`importer.go` | 扫描结果携带边车内容，导入不再二次读；ffprobe 改 2 并发的有界 worker pool（进度仍单调 1..N）；写库改差分：内容一致的行直接跳过，热导入写入 0 行（新增 `ImportStats.Written`） |
| VL-08 | `tools/package.sh`、`tools/build.sh`、`tools/build.ps1`、`.github/workflows/release.yml` | 断言统一改 here-string，删除 `package.sh` 里重复定义的第二份组件函数；`--package-only` 不再跑 `component.sh` / `prebuild.sh`（否则源码清单与二进制清单分叉）；CI 的 wails CLI 改为按 `go.mod` 版本安装（本机解析得 `v2.16.0`）；新增「图标字体覆盖」校验步骤 |

### 验证

- `gofmt -l` 干净、`go vet ./...`、`go build ./...`、`go test ./...` 全部通过（新增
  6 条本地测试：重建保留用户数据、扫描失败不动旧索引、不可读目录不误判消失、目录
  被删仍判消失、热导入零写入、同秒大小变化重探；媒体侧新增符号链接越界用例）。
- `uv run ruff check`、`uv run pytest -q`：85 passed（含新增的「200 + HTML 不算图片」）。
- `npm run build`：`material-symbols-outlined-*.woff2` 21.22 kB（原 3,981.20 kB），
  主 JS 425.58 kB 不变；内嵌浏览器逐图标截图核对，无「原样显示成英文单词」的退化。
- `bash -n tools/*.sh`、`shellcheck -S warning tools/package.sh tools/build.sh` 通过；
  here-string 在 20,000 行名单下有/无匹配两个方向均判定正确。

## 四、遗留与待确认

1. **`tools/build.ps1` 的改动未在本机执行**（无 pwsh）。改法与 `build.sh` 对称，
   下次在 Windows 上跑一次 `build.ps1 -PackageOnly` 即可确认。
2. **`package.ps1` 与 `package.sh` 的断言强度仍不对等**：.sh 会断言「标准包不含
   tools/」「整包包含每个组件」，.ps1 只断言顶层目录。属跨仓同步事项，未在本轮扩大。
3. **`testdata/` 与 `python/tests/` 仍按仓库政策不入库**，因此新增的行为测试只在本地
   生效；若将来希望 CI 拦住 VL-01 这类回归，需要先决定测试是否纳入版本管理（会与
   现行 `.gitignore` 冲突，需单独决策）。
4. **VL-06 的长列表部分未做**：连续加载数千条时仍只靠 `PAGE_SIZE = 120` 分页累积
   DOM。是否要加「加载更多」上限或虚拟化，建议先量 DOM 数量再决定。
5. **ffprobe 并发度取 2 是保守值**，尚未在机械盘/网络盘上实测冷导入耗时；如实测
   显示 HDD 上变慢，应把它做成按盘类型可配。
