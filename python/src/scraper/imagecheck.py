"""图片字节的最小校验：只看魔数，不解码。

为什么需要它：站点在反爬或验证码拦截时返回的是 `HTTP 200` + 一整页 HTML，
而「状态码 200 且响应非空」会把这种响应当成下载成功，写成一个名叫 `cover.jpg`
的 HTML 文件。之后每次运行都会因为「文件已存在且非空」而跳过它，坏内容被永久
缓存 —— 界面上只剩下一个解释不了的「封面空白」。

判定取向是**只否定有确凿证据的东西**：
- `sniff()` 认得的是几个常见图片容器，认不出不等于不是图片（老库可能有别的格式）；
- `looks_like_html()` 只在正文以 `<`（去掉 BOM 与空白后）开头时成立，图片不可能
  这样开头。删除文件、拒绝下载都只依据这一条，绝不依据「我不认识它」。

只读头部若干字节：既不解码也不加载整图，代价可以忽略，且不会因为某张图的
编码细节（渐进式 JPEG、带 EXIF 的 HEIC）产生误判。
"""

from __future__ import annotations

from pathlib import Path

# 头部魔数 → 格式名。只收录站点真的会给的格式：JPEG / PNG / GIF / WebP / AVIF。
_MAGIC: tuple[tuple[bytes, str], ...] = (
    (b"\xff\xd8\xff", "jpeg"),
    (b"\x89PNG\r\n\x1a\n", "png"),
    (b"GIF87a", "gif"),
    (b"GIF89a", "gif"),
    (b"BM", "bmp"),
    (b"II*\x00", "tiff"),
    (b"MM\x00*", "tiff"),
)

# 需要多字节才能判定的容器格式：RIFF....WEBP、....ftyp<品牌>。
_RIFF_MAGIC = b"RIFF"
_WEBP_MAGIC = b"WEBP"
_FTYP_MAGIC = b"ftyp"
_AVIF_BRANDS = frozenset({b"avif", b"avis", b"heic", b"heix", b"mif1", b"msf1"})

# 头部读取长度：够覆盖上面所有格式的判定窗口。
_HEADER_BYTES = 32

# 判断「是不是 HTML」时愿意往后看的长度：有些站点会在 `<` 之前塞几行空白或
# 一个 BOM，也有先输出注释再输出文档的写法。
_HTML_PEEK = 512


def sniff(data: bytes) -> str:
    """返回格式名（jpeg/png/gif/webp/heif/bmp/tiff），认不出则返回空串。"""
    for magic, name in _MAGIC:
        if data.startswith(magic):
            return name

    if len(data) >= 12 and data[:4] == _RIFF_MAGIC and data[8:12] == _WEBP_MAGIC:
        return "webp"

    if len(data) >= 12 and data[4:8] == _FTYP_MAGIC and data[8:12] in _AVIF_BRANDS:
        # AVIF / HEIC 共用 ISO-BMFF 容器，品牌在前 12 字节里。
        return "heif"

    return ""


def looks_like_html(data: bytes) -> bool:
    """正文是否像 HTML/XML 文档。

    图片文件不会以 `<` 开头，所以「去掉 BOM 与空白后第一个字节是 `<`」就是
    足够强的反证。这一条是唯一允许用来删文件或拒下载的依据。
    """
    head = data[:_HTML_PEEK].lstrip(b"\xef\xbb\xbf \t\r\n")
    return head.startswith(b"<")


def is_image_file(path: Path) -> bool:
    """路径上的文件是否存在且头几个字节像图片。

    读不出来（不存在、没权限、是目录）一律返回 False：调用方的处理都是
    「当作缺图」，失败方向必须是安全的。
    """
    try:
        with path.open("rb") as handle:
            return bool(sniff(handle.read(_HEADER_BYTES)))
    except OSError:
        return False


def looks_like_html_file(path: Path) -> bool:
    """路径上的文件是否存在且正文像 HTML。"""
    try:
        with path.open("rb") as handle:
            return looks_like_html(handle.read(_HTML_PEEK))
    except OSError:
        return False


def is_image_bytes(data: bytes) -> bool:
    """内存里的响应体是否像图片。"""
    return bool(sniff(data[:_HEADER_BYTES]))
