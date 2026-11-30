"""命令行入口。

子命令
------
scrape    刮削。job 列表从 stdin 读（NDJSON），一行一个 job。
doctor    环境自检，输出一行 JSON。
version   版本与协议信息，输出一行 JSON。

输出约定
--------
stdout 只承载 JSON（事件流或一次性查询结果），stderr 承载全部日志。
这个隔离由 scraper/__init__.py 在导入任何子模块之前建立，因此本文件可以
直接 import browser，不需要关心顺序。
"""

from __future__ import annotations

import argparse
import io
import json
import logging
import platform
import signal
import sys
import threading
from concurrent.futures import ThreadPoolExecutor, as_completed
from contextlib import suppress
from dataclasses import dataclass
from pathlib import Path
from typing import TextIO

import httpx

from . import __version__, driver_dir, env_check, imagecheck, layout, protocol
from .browser import fetch_html, open_session
from .downloader import ImageDownloader
from .models import ScrapeResult, Target, VideoMeta
from .sites import get_sites
from .sites.base import BrowserSite, HttpSite, Site, SiteUnavailable

log = logging.getLogger("scraper")

EXIT_OK = 0
EXIT_PARTIAL = 1
EXIT_USAGE = 2
EXIT_ENV = 3
EXIT_CANCELED = 4
EXIT_INTERNAL = 5

# 单条 job 各阶段在总进度中的位置。搜索页与详情页含固定的验证码等待，
# 是最慢的部分，所以权重明显偏向前面；下载只是陪跑。
_PCT_SEARCH = 0.05
_PCT_DETAIL = 0.40
_PCT_COVER = 0.55
_PCT_SHOTS_FROM = 0.55
_PCT_SHOTS_TO = 1.0


class _FetchError(Exception):
    """抓取阶段失败。reason 必须是 protocol.REASONS 中的值。"""

    def __init__(self, reason: str, detail: str = "") -> None:
        super().__init__(detail or reason)
        self.reason = reason
        self.detail = detail


class _CanceledError(Exception):
    """上层请求取消。"""


@dataclass(slots=True)
class _Outcome:
    """单条 job 的最终结果，用于汇总计数。"""

    status: str  # ok | failed | skipped
    fanha: str


# ── scrape ────────────────────────────────────────────────────────────────


def cmd_scrape(args: argparse.Namespace) -> int:
    try:
        sites = get_sites(args.site)
    except ValueError as exc:
        log.error("%s", exc)
        return EXIT_USAGE

    try:
        # stdin 固定按 UTF-8 解码，不让 locale 参与 —— 见 protocol.read_stdin_utf8。
        targets = _read_targets(io.StringIO(protocol.read_stdin_utf8()))
    except UnicodeDecodeError as exc:
        # 明确报出来。这类错误如果放过去，下面会拿着乱码路径去 mkdir，
        # 从而建出一棵谁也看不懂的目录树，而日志里没有任何线索。
        log.error("stdin 不是合法 UTF-8，无法解析 job：%s", exc)
        return EXIT_USAGE
    except ValueError as exc:
        log.error("%s", exc)
        return EXIT_USAGE

    if not targets:
        log.warning("stdin 没有收到任何 job")
        protocol.done({"ok": 0, "failed": 0, "skipped": 0})
        return EXIT_OK

    health = env_check.check()
    # 只有链上有浏览器站点时才需要 Chrome。新版站点（javranking）走纯 HTTP，
    # 显式要求 --site javranking 时不该因为没装 Chrome 而整体拒绝运行。
    if any(site.requires_browser for site in sites) and not health.chrome.found:
        protocol.fatal("chrome_missing", health.chrome.hint())
        return EXIT_ENV

    cancel = threading.Event()
    _install_signal_handlers(cancel)

    counters = {"ok": 0, "failed": 0, "skipped": 0}
    log.info(
        "开始刮削 %d 条，站点链=%s，并发=%d",
        len(targets),
        " → ".join(site.name for site in sites),
        args.concurrency,
    )
    _log_encodings()

    with httpx.Client(follow_redirects=True, timeout=args.timeout) as client:
        downloader = ImageDownloader(client, retries=args.retries)
        workers = max(1, min(args.concurrency, len(targets)))
        with ThreadPoolExecutor(max_workers=workers) as pool:
            futures = [
                pool.submit(_scrape_one, target, sites, downloader, client, cancel)
                for target in targets
            ]
            for future in as_completed(futures):
                outcome = future.result()
                counters[outcome.status] += 1

    protocol.done(counters)
    log.info("结束：%s", counters)

    if cancel.is_set():
        return EXIT_CANCELED
    return EXIT_PARTIAL if counters["failed"] else EXIT_OK


def _read_targets(stream: TextIO) -> list[Target]:
    """从 stdin 逐行读 job。任何一行不合法都直接失败，不做静默跳过 ——
    参数错误应该立刻暴露，而不是少刮几条却报成功。
    """
    targets: list[Target] = []
    for lineno, raw in enumerate(stream, 1):
        line = raw.strip()
        if not line:
            continue
        try:
            obj = json.loads(line)
        except json.JSONDecodeError as exc:
            raise ValueError(f"stdin 第 {lineno} 行不是合法 JSON：{exc}") from None
        if not isinstance(obj, dict):
            raise ValueError(f"stdin 第 {lineno} 行不是 JSON 对象")
        fanha = str(obj.get("fanha", "")).strip()
        out = str(obj.get("out", "")).strip()
        if not fanha or not out:
            raise ValueError(f"stdin 第 {lineno} 行缺少必填字段 fanha / out")
        targets.append(
            Target(
                fanha=fanha,
                out=Path(out),
                force=bool(obj.get("force", False)),
                # 可选：老版本 Go 不传它，此时事件按番号回传，行为与以前一致。
                job=str(obj.get("job", "")).strip(),
            )
        )
    return targets


def _tag(target: Target) -> str:
    """日志前缀。

    带上 job 标识而不是只有番号：同一番号的两个文件（`X.mp4` / `X-c.mp4`）会被
    并发刮削，两路日志交织在一起，只看番号根本分不清哪行属于哪个文件 ——
    而这两路恰好就是最需要区分的时候。
    """
    return f"[{target.fanha}] {target.job}" if target.job else f"[{target.fanha}]"


def _log_encodings() -> None:
    """把标准流的**原始**编码打一行日志。

    属于「平时看着多余、出问题时唯一有用」的那类信息：中文 Windows 的 locale
    是 GBK，只要链路上有一步没把编码钉死，路径就会变成「杩呴浄涓嬭浇」这种乱码。
    带上这一行，排查时不必再去猜是哪一段把编码搞丢了。
    """
    encodings = protocol.raw_encodings()
    log.info(
        "进程原始编码：stdin=%s stdout=%s stderr=%s 文件系统=%s"
        "（协议固定按 UTF-8 处理）",
        encodings["stdin"],
        encodings["stdout"],
        encodings["stderr"],
        encodings["filesystem"],
    )


def _install_signal_handlers(cancel: threading.Event) -> None:
    """收到终止信号时温和退出。

    注意这只是尽力而为：Go 侧取消用的是终止整棵进程树，Python 不一定有机会
    跑到清理逻辑。真正保证「不留残留 Chrome」的是 Go 侧的 Job Object。
    """

    def handler(signum: int, _frame: object) -> None:
        if cancel.is_set():
            raise SystemExit(EXIT_CANCELED)
        cancel.set()
        log.warning("收到信号 %s，正在结束当前任务…", signum)

    for sig in (signal.SIGINT, signal.SIGTERM):
        # 非主线程或平台不支持该信号时忽略。
        with suppress(ValueError, OSError):
            signal.signal(sig, handler)


def _scrape_one(
    target: Target,
    sites: list[Site],
    downloader: ImageDownloader,
    client: httpx.Client,
    cancel: threading.Event,
) -> _Outcome:
    if cancel.is_set():
        return _Outcome("skipped", target.fanha)

    # 每个 job 的第一行日志就是它的输出目录（绝对路径）。Windows 上出问题时，
    # 要回答的第一个问题永远是「它到底往哪写」—— 以前这份日志里根本没有答案。
    log.info("%s 开始刮削，输出目录：%s", _tag(target), target.out)

    meta: VideoMeta | None = None
    used: Site | None = None
    last: _FetchError | None = None

    for position, site in enumerate(sites):
        try:
            meta = _fetch_meta(target, site, cancel, client)
            used = site
            break
        except _CanceledError:
            return _Outcome("skipped", target.fanha)
        except _FetchError as exc:
            # last 只用来解释「为什么最终没成功」，不是「失败过」的标记：
            # 后面某个站点成功时，前面的失败不该让整条判失败。
            last = exc
        except Exception as exc:
            # 站点实现里的意外异常（驱动崩了、解析抛 TypeError）不该带走整批任务。
            # 归到 internal_error 只是为了让上游有个固定枚举，这里仍然回退 ——
            # 「这个站点这条路走不通」正是换下一个站点的理由。
            log.exception("%s %s 刮削时出现意外异常", _tag(target), site.name)
            last = _FetchError("internal_error", f"{type(exc).__name__}: {exc}")

        if position == len(sites) - 1:
            break
        # 回退是「这一次换人再试」，不是重试：站点的收录范围与反爬强度
        # 各不相同，A 站 timeout 时 B 站往往直接就能拿到。
        log.warning(
            "%s %s 失败（%s：%s），回退到 %s",
            _tag(target),
            site.name,
            last.reason,
            last.detail,
            sites[position + 1].name,
        )

    if meta is None or used is None:
        reason = last.reason if last is not None else "internal_error"
        detail = last.detail if last is not None else "所有站点都没有返回可用数据"
        log.error("%s %s：%s", _tag(target), reason, detail)
        protocol.item_failed(target.fanha, reason, detail, job=target.job)
        return _Outcome("failed", target.fanha)

    # 图片下载留在回退循环之外：到了这一步元数据已经到手，而封面/截图来自 CDN，
    # 与「哪个站点给的地址」无关 —— 换站点只会从头再解析一遍，不一定更好，
    # 真正该做的是让用户重试（下载失败本身是可重试原因）。
    try:
        _download_images(target, meta, used, downloader, cancel)
    except _CanceledError:
        return _Outcome("skipped", target.fanha)
    except _FetchError as exc:
        log.error("%s %s：%s", _tag(target), exc.reason, exc.detail)
        protocol.item_failed(target.fanha, exc.reason, exc.detail, job=target.job)
        return _Outcome("failed", target.fanha)

    return _Outcome("ok", target.fanha)


def _fetch_meta(
    target: Target, site: Site, cancel: threading.Event, client: httpx.Client
) -> VideoMeta:
    """取回元数据。浏览器的归浏览器，HTTP 的归 HTTP。"""
    if isinstance(site, HttpSite):
        return _fetch_meta_http(target, site, cancel, client)
    if isinstance(site, BrowserSite):
        return _fetch_meta_browser(target, site, cancel)
    raise _FetchError("internal_error", f"站点 {site.name} 未声明取页方式")


def _fetch_meta_http(
    target: Target, site: HttpSite, cancel: threading.Event, client: httpx.Client
) -> VideoMeta:
    """无浏览器路径：定位详情页 → 取 HTML → 解析。

    进度语义与浏览器路径保持一致（search 阶段包含索引查找），这样 UI 不必
    关心站点属于哪一类。
    """
    protocol.progress(target.fanha, "search", _PCT_SEARCH, job=target.job)

    if cancel.is_set():
        raise _CanceledError

    try:
        detail_url = site.locate(client, target.fanha)
    except SiteUnavailable as exc:
        # 站点暂时不可达：交给上层的站点链决定要不要换人，换完仍失败时
        # 归到「可重试」这一档。
        raise _FetchError("timeout", f"{site.name} 不可用：{exc}") from None
    if not detail_url:
        raise _FetchError("not_found", f"站点未收录：{target.fanha}")

    protocol.progress(target.fanha, "detail", _PCT_DETAIL, job=target.job)
    if cancel.is_set():
        raise _CanceledError

    html = _http_get_text(client, detail_url)
    meta = site.parse_detail(html, target.fanha)
    if meta is None or not meta.is_usable():
        raise _FetchError(
            "parse_failed",
            f"详情页解析不到标题或封面，站点结构可能已变化：{detail_url}",
        )
    log.info(
        "%s 解析完成（%s）：标题=%s，封面=%s，截图=%d 张",
        _tag(target),
        site.name,
        meta.title,
        meta.cover_url,
        len(meta.shot_urls),
    )
    return meta


def _http_get_text(client: httpx.Client, url: str) -> str:
    """取一个 HTML 页面。失败按协议原因分类，不做静默重试。"""
    try:
        response = client.get(url)
    except httpx.HTTPError as exc:
        raise _FetchError("timeout", f"{type(exc).__name__}: {exc}（{url}）") from None

    if response.status_code == 404:
        raise _FetchError("not_found", f"详情页不存在：{url}")
    if response.status_code != 200:
        raise _FetchError("timeout", f"详情页 HTTP {response.status_code}：{url}")
    if not response.content:
        raise _FetchError("timeout", f"详情页响应为空：{url}")

    # 站点没在 Content-Type 里带 charset，显式钉 UTF-8：中文标题走到「猜编码」
    # 上不会报错，只会静默变成乱码。
    response.encoding = "utf-8"
    return response.text


def _fetch_meta_browser(
    target: Target, site: BrowserSite, cancel: threading.Event
) -> VideoMeta:
    """用一次浏览器会话取回元数据。

    搜索页与详情页必须共用同一个会话：重建会话会丢掉已验证的 Cloudflare 通行
    状态，从而触发额外验证。这与原实现的行为一致。

    SeleniumBase 的 SB(test=True) 在无 test_name 时会吞掉 with 体内的异常
    （打印后直接 return）。因此 session 内只捕获、不外抛；所有失败在退出
    with 之后再 raise，否则会静默落到 detail_html 未赋值的路径。
    """
    protocol.progress(target.fanha, "search", _PCT_SEARCH, job=target.job)
    search_url = site.search_url(target.fanha)

    detail_html: str | None = None
    pending: BaseException | None = None

    with open_session() as sb:
        try:
            if cancel.is_set():
                raise _CanceledError

            search_html = fetch_html(sb, search_url)
            if not search_html:
                raise _FetchError("timeout", f"搜索页加载失败：{search_url}")

            detail_url = site.pick_detail_url(search_html)
            if not detail_url:
                # 搜索页没有详情链接，即站点无此记录 —— 重试也不会变好。
                raise _FetchError("not_found", f"站点未收录：{target.fanha}")

            protocol.progress(target.fanha, "detail", _PCT_DETAIL, job=target.job)
            detail_html = fetch_html(sb, detail_url)
            if not detail_html:
                raise _FetchError("timeout", f"详情页加载失败：{detail_url}")
        except BaseException as exc:
            pending = exc
            detail_html = None

    if pending is not None:
        raise pending
    if not detail_html:
        raise _FetchError("timeout", f"详情页加载失败：{search_url}")

    meta = site.parse_detail(detail_html, target.fanha)
    if meta is None or not meta.is_usable():
        raise _FetchError(
            "parse_failed", "详情页解析不到标题或封面，站点结构可能已变化"
        )
    # 把解析结果原样打进日志。图片地址是否是绝对 URL 决定了后面能不能下载成功，
    # 而它只在解析这一步产生 —— 出问题时不必再回去猜站点给了什么。
    log.info(
        "%s 解析完成：标题=%s，封面=%s，截图=%d 张",
        _tag(target),
        meta.title,
        meta.cover_url,
        len(meta.shot_urls),
    )
    return meta


def _check_out_dir(target: Target) -> None:
    """确认 job.out 的形状对得上，挡住「路径被解码坏了」这类事故。

    Go 传进来的 out 是 `<演员目录>/meta/<文件名主干>`，而演员目录里就放着待刮削
    的视频，**必然已经存在**。它不存在只有两种可能：Go 算错了，或者这个路径在
    传进来的路上被按本机 locale 解码成了乱码。

    必须在这里拦下，因为 `mkdir(parents=True)` 对乱码路径是会**成功**的：
    它会新建一整棵 `杩呴浄涓嬭浇/33333/JULIA/meta/...` 目录树，图片全写进去，
    而边车 JSON 里记的仍是正确路径。结果是磁盘上多出一棵看不懂的目录树，
    用户那边只剩一个查不出原因的「缺图」。
    """
    actress_dir = target.out.parent.parent
    if actress_dir.is_dir():
        return
    raise _FetchError(
        "internal_error",
        f"输出目录的上级目录不存在：{actress_dir} —— job={target.job or target.fanha}，"
        f"out={target.out}。这个路径不是按视频库布局算出来的，"
        f"常见原因是路径在传入时被按本机 locale 解码成了乱码"
        f"（见启动日志的「进程原始编码」）",
    )


def _download_images(
    target: Target,
    meta: VideoMeta,
    site: Site,
    downloader: ImageDownloader,
    cancel: threading.Event,
) -> None:
    tag = _tag(target)
    _check_out_dir(target)
    layout.prepare(target.out)
    log.info("%s 输出目录就绪：%s", tag, target.out)

    # 封面文件名由站点决定（javranking 只给 WebP）。写错扩展名不会报错，
    # 但会让 Go 侧的 ServeContent 按扩展名声明的类型与真实字节不符。
    cover_name = site.cover_name
    protocol.progress(target.fanha, "download_cover", _PCT_COVER, job=target.job)
    if not downloader.download(
        meta.cover_url,
        layout.cover_path(target.out, cover_name),
        overwrite=target.force,
    ):
        raise _FetchError("download_failed", f"封面下载失败：{meta.cover_url}")

    total = len(meta.shot_urls)
    for index, url in enumerate(meta.shot_urls, 1):
        if cancel.is_set():
            raise _CanceledError
        protocol.progress(
            target.fanha,
            "download_shots",
            _PCT_SHOTS_FROM + (_PCT_SHOTS_TO - _PCT_SHOTS_FROM) * index / total,
            job=target.job,
        )
        downloader.download(
            url, layout.shot_path(target.out, index), overwrite=target.force
        )

    # 报给 Go 的必须是**磁盘实况**，不是「下载函数说成功」的清单。两者在同步盘、
    # 杀软、目录被并发清理时会分叉，而边车 JSON 一旦写下这些文件名，全系统就按
    # 它们找图 —— 写进去一个不存在的路径会变成永久性的「缺图」，且无处可查。
    cover_file = _verify_cover(target, cover_name)
    shot_files = _verify_shots(target, total)

    # 封面没落盘就不算成功：cover 是全系统找图的唯一依据。宁可让这条报失败、
    # 用户重试一次，也不要留下一条查不出原因的坏记录。
    if not cover_file:
        raise _FetchError(
            "download_failed",
            f"封面写入后不在磁盘上：{layout.cover_path(target.out, cover_name)}",
        )

    # 部分截图缺失不算整条失败：元数据与封面已经拿到，仍然有价值。数量上的差异
    # 通过 total_shots 与 shot_files 长度的对比暴露给 UI。
    log.info(
        "%s 落盘完成：封面=%s，截图=%d/%d 张，目录=%s",
        tag,
        cover_file,
        len(shot_files),
        total,
        target.out,
    )

    result = ScrapeResult(
        meta=meta,
        cover_file=cover_file,
        shot_files=shot_files,
        total_shots=total,
    )
    protocol.item_done(target.fanha, result.to_payload(), job=target.job)


def _usable_image(path: Path) -> bool:
    """磁盘上的这张图能不能用：存在、非空，且不是一张伪装成图片的错误页。

    只看「存在且非空」是不够的：反爬页、验证码页、被重定向到的登录页都是
    200 + 非空正文，历史版本会把它们存成 `cover.jpg` 并永久跳过。这类文件必须
    判为不可用并删掉 —— 留着它就等于把错误永久缓存，而下次运行只会看到
    「文件已存在」，连一条日志都不会有。

    但**删文件只依据「正文像 HTML」这一条确凿证据**：认不出魔数的内容照样放行。
    用户的老库里可能躺着我们没收录的图片格式，用「我不认识它」当理由删掉别人的
    图片是不可接受的。
    """
    try:
        if not path.is_file() or path.stat().st_size == 0:
            return False
    except OSError:
        return False

    if imagecheck.is_image_file(path):
        return True

    if imagecheck.looks_like_html_file(path):
        log.error("删除伪装成图片的 HTML（下次会重新下载）：%s", path)
        with suppress(OSError):
            path.unlink()
        return False

    log.warning("无法识别为已知图片格式，但也不像 HTML，保留：%s", path)
    return True


def _verify_cover(target: Target, name: str = layout.COVER_NAME) -> str:
    """确认封面真的在磁盘上，返回相对文件名；不在或不可用则返回空串。

    `download()` 内部已经校验过一次，这里再查一遍是因为它同时覆盖「跳过已存在
    文件」那条路径 —— 那条路径只看文件在不在，不保证 Go 拿到路径之后文件还活着
    （同步盘、杀软隔离、用户手删），也不保证历史上没有写进过坏内容。
    """
    path = layout.cover_path(target.out, name)
    if _usable_image(path):
        return name
    log.error("%s 封面未落盘或不可用：%s", _tag(target), path)
    return ""


def _verify_shots(target: Target, total: int) -> list[str]:
    """返回磁盘上确实可用的截图文件名，并把缺失的逐个列进日志。

    按 `total` 遍历而不是按「哪些下载返回了 True」：跳过已存在文件、重试后成功、
    写入被清掉，这三种情况只有问磁盘才能得到一致答案。

    「可用」的判定与 Go 侧 `artExists` 一致地要求非空，并在 Python 侧多查一层
    「是不是 HTML 伪装成图片」：两个地方对同一件事给出不同答案时，会出现
    「日志说截图齐全、界面说缺图」这种自相矛盾的状态。
    """
    kept: list[str] = []
    missing: list[str] = []
    for index in range(1, total + 1):
        name = layout.shot_name(index)
        if _usable_image(target.out / name):
            kept.append(name)
        else:
            missing.append(name)
    if missing:
        log.error(
            "%s 以下截图缺失或不是图片（%d/%d 张），不会写进边车：%s",
            _tag(target),
            len(missing),
            total,
            ", ".join(missing),
        )
    return kept


# ── doctor / version ──────────────────────────────────────────────────────


def cmd_doctor(_args: argparse.Namespace) -> int:
    """环境自检。

    stdout 恒为一行 JSON（供 Go 解析），stderr 另给人一份可读摘要。
    因此不需要 `--json` 这类开关 —— 一个什么都不改变的 flag 只会误导调用方。
    """
    health = env_check.check()
    protocol.emit_object(
        {
            "v": protocol.PROTOCOL_VERSION,
            "type": "doctor",
            "scraper": __version__,
            "python": platform.python_version(),
            "platform": sys.platform,
            **health.to_payload(),
        }
    )

    if health.ok():
        log.info(
            "环境就绪：chrome=%s driver=%s(%s) 临时目录可写",
            health.chrome.path,
            health.driver.ready,
            health.driver.source,
        )
        _log_encodings()
        return EXIT_OK

    log.error(
        "环境不可用：chrome=%s driver=%s(%s) temp_writable=%s",
        health.chrome.found,
        health.driver.ready,
        health.driver.source,
        health.temp_writable,
    )
    for hint in (health.chrome.hint(), health.driver.hint()):
        if hint:
            log.error("%s", hint)
    return EXIT_ENV


def cmd_version(_args: argparse.Namespace) -> int:
    """版本与协议信息。stdout 恒为一行 JSON，stderr 给人一份可读摘要。"""
    payload = {
        "v": protocol.PROTOCOL_VERSION,
        "type": "version",
        "scraper": __version__,
        "python": platform.python_version(),
        "platform": sys.platform,
        "frozen": bool(getattr(sys, "frozen", False)),
    }
    protocol.emit_object(payload)
    log.info(
        "scraper %s（协议 v%d，Python %s，打包运行=%s）",
        payload["scraper"],
        payload["v"],
        payload["python"],
        payload["frozen"],
    )
    return EXIT_OK


# ── 入口 ──────────────────────────────────────────────────────────────────


def _build_parser() -> argparse.ArgumentParser:
    # --log-level 放在各子命令上，这样 `scraper scrape --log-level debug` 和
    # `scraper --log-level debug scrape` 都能用，Go 侧不必关心参数顺序。
    common = argparse.ArgumentParser(add_help=False)
    common.add_argument(
        "--log-level",
        default="info",
        choices=("debug", "info", "warning", "error"),
        help="日志级别（只影响 stderr）",
    )

    parser = argparse.ArgumentParser(prog="scraper", description="视频库刮削器")
    sub = parser.add_subparsers(dest="command", required=True)

    scrape = sub.add_parser(
        "scrape", parents=[common], help="刮削，job 从 stdin 读 NDJSON"
    )
    scrape.add_argument(
        "--site",
        default="javlibrary,javranking",
        help="站点链，逗号分隔，按顺序回退（默认 javlibrary,javranking）",
    )
    scrape.add_argument(
        "--concurrency",
        type=int,
        default=2,
        choices=range(1, 9),
        metavar="N",
        help="同时处理的 job 数（1-8，默认 2）",
    )
    scrape.add_argument("--timeout", type=float, default=60.0, help="单请求超时（秒）")
    scrape.add_argument(
        "--retries",
        type=int,
        default=2,
        choices=range(1, 6),
        metavar="N",
        help="单个图片下载的重试次数",
    )
    scrape.add_argument(
        "--jobs-from",
        default="-",
        help="job 来源，'-' 表示 stdin",
    )
    scrape.set_defaults(handler=cmd_scrape)

    doctor = sub.add_parser("doctor", parents=[common], help="环境自检")
    doctor.set_defaults(handler=cmd_doctor)

    version = sub.add_parser("version", parents=[common], help="版本与协议信息")
    version.set_defaults(handler=cmd_version)

    return parser


def _configure_logging(level: str) -> None:
    # 显式指向 stderr：协议占用了真正的 stdout，日志绝不能混进去。
    logging.basicConfig(
        level=level.upper(),
        stream=sys.stderr,
        format="%(asctime)s %(levelname)s %(name)s: %(message)s",
    )

    # httpx 会把每个请求打一行 INFO，而日志面板是要人盯着看的：它和 downloader
    # 自己那行「已写入 X（N 字节）← URL」说的是同一件事，却少了落盘结果。
    # 压到 WARNING，只留真正需要人介入的输出（连接失败、超时等）。
    logging.getLogger("httpx").setLevel(logging.WARNING)


def main(argv: list[str] | None = None) -> int:
    parser = _build_parser()
    args = parser.parse_args(argv)
    _configure_logging(args.log_level)

    # 只有 scrape 需要真正重定向：它必须在任何 SB(...) 构造之前完成，否则
    # browser_launcher 已经用默认目录算好了各驱动的路径。
    #
    # doctor 刻意不调 activate()：它是只读诊断，自己算出「驱动将来会落在哪里」即可。
    # 让它创建目录是个真实的问题 —— 用户只想看一眼环境，主目录里就多出一个目录。
    if args.command == "scrape":
        log.debug("驱动目录：%s", driver_dir.activate())
        log.debug("下载目录：%s", driver_dir.redirect_downloads())

    if args.command == "scrape" and args.jobs_from != "-":
        log.error("暂不支持的 job 来源：%s（只支持 '-' 即 stdin）", args.jobs_from)
        return EXIT_USAGE

    try:
        return int(args.handler(args))
    except KeyboardInterrupt:
        log.warning("被中断")
        return EXIT_CANCELED
    except SystemExit:
        raise
    except Exception as exc:
        log.exception("未捕获异常")
        protocol.fatal("internal_error", f"{type(exc).__name__}: {exc}")
        return EXIT_INTERNAL
