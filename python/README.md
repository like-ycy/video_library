# scraper — 视频库刮削器

一个无状态的一次性抓取工具。由 Go 侧以子进程方式调用，通过 stdin 收 job、
通过 stdout 回 NDJSON 事件。

## 边界

**做**：绕过站点反爬、解析详情页、下载封面与截图、输出结构化元数据。

**不做**：写边车 JSON、写任何索引或汇总文件、提取番号、读数据库、认识 UI。
这些全部归 Go 侧。因此本模块不依赖视频库的目录布局知识——它只认一个 `out` 目录。

## 用法

```bash
uv sync

# 环境自检（stdout 恒为一行 JSON，stderr 另给人一份可读摘要）
uv run scraper doctor
uv run scraper version

# 刮削：job 列表从 stdin 读，一行一个 JSON 对象
#
# out 的形状是 <演员目录>/meta/<文件名主干>，**演员目录必须已存在**
# （里面就放着待刮削的视频）。它不存在说明这个路径不是按库布局算出来的，
# 刮削器会直接判该条失败，而不是凭空 mkdir 出一棵目录树。
mkdir -p '/tmp/lib/演员A'
printf '%s\n' \
  '{"fanha":"ipzz-001","out":"/tmp/lib/演员A/meta/ipzz-001","job":"演员A/ipzz-001"}' \
  '{"fanha":"ipzz-002","out":"/tmp/lib/演员A/meta/ipzz-002","job":"演员A/ipzz-002"}' \
  | uv run scraper scrape --site javlibrary,javranking --concurrency 2
```

`--site` 是**站点链**（逗号分隔，按顺序回退），默认 `javlibrary,javranking`：

| 站点 | 取页方式 | 备注 |
|---|---|---|
| `javlibrary` | seleniumbase（过 Cloudflare） | 收录最全，每条约 20 秒固定等待 |
| `javranking` | 纯 httpx | 无验证码；首次运行下载 18MB 搜索索引（ETag 缓存后可复用），之后每条只需一次详情页 |

`javranking` 不需要 Chrome；只写它时（`--site javranking`）不会因为没装浏览器而
拒绝运行。封面文件名按站点给出的格式走（该站只给 WebP，落 `cover.webp`）。

网页的 18 岁确认保存在浏览器的 localStorage，HTTP 刮削无需读取这份状态。
首次搜索需要等待索引下载；当前解析兼容 v1 对象与 v3 紧凑数组格式。索引格式
无法识别时会明确报错，不会把整份索引误判成「未收录」，也不会覆盖有效缓存。

`job` 是 Go 侧给出的不透明标识，刮削器只负责在每条事件里原样回显（可选；
手工调用时可以不传，事件会按番号回传）。

## stdin / stdout 的编码是钉死的

协议是 NDJSON，即 **UTF-8 字节**，进程 locale 不参与决定它怎么编解码：

- **stdin**：`protocol.read_stdin_utf8()` 直接读底层 buffer 并按 UTF-8 解码，
  读到非 UTF-8 字节就报错退出。
- **stdout**：协议 JSON 直接写二进制 buffer。

这条纪律不是洁癖。中文 Windows 的 locale 是 GBK，Go 写来的 UTF-8 路径
`D:\迅雷下载\JULIA` 会被 GBK 解成 `D:\杩呴浄涓嬭浇\JULIA` —— 一个**合法但错误**
的字符串。`mkdir(parents=True)` 会高高兴兴把这棵乱码目录树建出来，图片全写进去，
而边车 JSON 里记的是正确路径，用户那边只剩一个查不出原因的「缺图」。

`PYTHONIOENCODING` / `PYTHONUTF8` 是**进程级**设置，有效性依赖启动环境，
不能作为协议正确性的前提；`scrape` 启动时会打印一行
「进程原始编码：stdin=… 文件系统=…」，用于确认实际生效的编码。

## 退出码

| 码 | 含义 |
|---|---|
| 0 | 全部成功 |
| 1 | 部分失败（仍会输出 `done` 事件，计数反映真实结果） |
| 2 | 参数或输入格式错误 |
| 3 | 环境问题（Chrome / 驱动缺失） |
| 4 | 被取消 |
| 5 | 未捕获异常 |

## stdout / stderr 纪律

**stdout 只承载 NDJSON 协议，其余一切输出走 stderr。**

`seleniumbase` 会往 stdout 打印大量日志。协议流一旦被污染，Go 侧的逐行 JSON
解析立刻失败。`protocol.py` 在任何第三方库被导入之前把 `sys.stdout` 指向 `stderr`，
并保留私有通道用于协议输出。

因此 `protocol` 模块**必须最先被导入**。`cli.py` 与 `__main__.py` 都显式保证了这一点。

## 关于 `browser.py`

`fetch_html()` 与 `SB(...)` 构造参数逐字复制自既有生产代码，未做任何修改。
改动其中任何一个 sleep 数值都可能让验证码流程失效。详见该文件顶部注释。

## 驱动落地目录（`driver_dir.py`）

seleniumbase 会自行下载浏览器驱动，但它默认写到**自己包内**的 `drivers/`：

```python
DRIVER_DIR = os.path.dirname(os.path.realpath(drivers.__file__))
```

源码运行时那是 `.venv/.../seleniumbase/drivers/`，可写，没问题。但打包后那是
`<产物>/_internal/seleniumbase/drivers/`，两个后果：

- 装在受保护位置（如 `Program Files`）时不可写 → 驱动装不进去，刮削失败
- 覆盖安装或重新打包时驱动随产物一起丢 → 下次还要重下一次

所以 `driver_dir.activate()` 在启动时把它重定向到用户数据目录：

| 平台 | 目录 |
|---|---|
| Windows | `%LOCALAPPDATA%\videolib\drivers`（缺省时回退 `%APPDATA%`） |
| macOS | `~/.videolib/drivers` |
| Linux | `~/.videolib/drivers` |

与 Go 侧 `internal/config` 同一套路径策略：Windows 在 AppData 下，其它平台统一 `~/.videolib`，不用 `~/Library/Application Support`。

走 seleniumbase 自己的入口（`override_driver_dir()` → `settings.NEW_DRIVER_DIR`），
不硬改路径。两个硬约束：

- **先建目录再设置**：判断里带 `os.path.exists`，目录不存在就当没设置、静默退回
- **必须在构造 `SB(...)` 之前**：晚了就按默认目录算好了路径

`scraper doctor` 报出的 `driver.dir` 是**实际生效**的位置（读 `NEW_DRIVER_DIR`），
可直接用它确认重定向是否成功。

`doctor` 本身是**只读**的：它只报出驱动将来会落在哪里，不创建任何目录。
创建目录只发生在 `scrape`（真正要用驱动时）。诊断命令不该有副作用 —— 否则用户
只是想看一眼环境，主目录里就凭空多出一个目录。

## 工作目录与下载目录

seleniumbase 会在**进程 CWD** 下创建 `downloaded_files/`，并在 import 时就
把路径固化成 `os.path.abspath(".")/downloaded_files`。macOS 以 `.app` 启动时
CWD 往往是只读的 `/`，症状：

```text
OSError: [Errno 30] Read-only file system: b'downloaded_files'
```

处理分两层（与驱动目录同一类问题）：

1. **入口 `ensure_writable_cwd()`**：在导入 seleniumbase 之前保证 CWD 可写，
   不可写则切到用户数据目录（`~/.videolib`）。
2. **`scrape` 时 `redirect_downloads()`**：把已导入模块里的下载路径补丁到
   `data_dir()/downloaded_files`，作为第二道保险。

Go 侧 `Runner.WorkDir` 也会把子进程工作目录设到应用数据目录，避免依赖
父进程 CWD。

### 本地验证不要污染主目录

验证驱动流程需要真的下载一次（约 35MB，耗时约 1 分钟）。用环境变量把数据目录
指到项目内，就不会写到 `~/.videolib` 或 `%LOCALAPPDATA%`：

```bash
# PowerShell
$env:VIDEOLIB_DATA_DIR = "$pwd\..\.probe\sandbox"; uv run scraper doctor

# bash
VIDEOLIB_DATA_DIR=../.probe/sandbox uv run scraper doctor
```

## 打包

```bash
uv run pyinstaller packaging/pyinstaller.spec --noconfirm \
    --distpath build/pyi/dist --workpath build/pyi/work
```

产物为 `build/pyi/dist/scraper/`（**onedir，不是 onefile**）。onefile 会让驱动目录每次落在
新的临时路径，且极易被杀软误报。详见 `docs/architecture.md` §9.1。
