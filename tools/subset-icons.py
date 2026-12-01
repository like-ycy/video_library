#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.12"
# dependencies = ["fonttools[woff]>=4.50", "brotli>=1.1", "uharfbuzz>=0.37"]
# ///
"""把 Material Symbols 图标字体裁成项目真正用到的那一小撮。

为什么要做：整包 variable 字体是 3.98 MB，而全项目只用了二十几个图标。它是随
安装包分发的（不是网络下载），所以这部分体积直接加在每一个用户的下载量上。

用法
----
    tools/subset-icons.py                    # 校验：当前字体能否画出源码里的全部图标
    tools/subset-icons.py --list             # 只列出收集到的图标名
    tools/subset-icons.py --from 全量字体.woff2 --write
                                             # 重新生成 go/frontend/assets/fonts 里的字体

`--from` 需要一份完整字体。Google Fonts 的可变字体在这里取：
    https://fonts.gstatic.com/s/materialsymbolsoutlined/v*/material-symbols-outlined.woff2
（也可以直接用升级前的仓库历史版本：`git show <旧提交>:go/frontend/assets/fonts/
material-symbols-outlined.woff2 > /tmp/ms-full.woff2`）

为什么校验是必需的一步
----------------------
字体裁掉某个图标后，浏览器**不会报错**：它会把 `person` 当成六个字母原样画出
来。也就是说漏一个图标，症状是界面上出现一串英文单词，而不是一个破图标。
所以「源码里出现的每个名字都能被这一个字形替代」必须由脚本验一遍。
"""

from __future__ import annotations

import argparse
import re
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SRC = ROOT / "go" / "frontend" / "src"
FONT = ROOT / "go" / "frontend" / "assets" / "fonts" / "material-symbols-outlined.woff2"

# 图标名会出现的位置。这里刻意不匹配 `name={...}` 这种动态传值 —— 那种情况下
# 名字在运行时才知道，脚本只能提示人工确认（见 collect 的返回）。
PATTERNS = (
    re.compile(r'<Icon\s+name="([a-z0-9_]+)"'),
    re.compile(r"icon:\s*'([a-z0-9_]+)'"),
    re.compile(r'icon="([a-z0-9_]+)"'),
    re.compile(r'icon\s*=\s*"([a-z0-9_]+)"'),
)

# 连字输入需要的字符：图标名只由小写字母、数字和下划线组成，字体里这些字符
# 本身是零宽占位字形，必须一起保留，否则连字替换无从发生。
LIGATURE_CHARS = "abcdefghijklmnopqrstuvwxyz0123456789_"


def collect() -> tuple[list[str], list[str]]:
    """返回（收集到的图标名，动态传值的位置）。"""
    names: set[str] = set()
    dynamic: list[str] = []
    for path in sorted(SRC.rglob("*")):
        if path.suffix not in (".tsx", ".ts", ".js", ".jsx"):
            continue
        text = path.read_text(encoding="utf-8")
        for pattern in PATTERNS:
            names.update(pattern.findall(text))
        # name={...} 里若是三元表达式，图标名仍然是字符串字面量，可以收集；
        # 收集不到（变量传值）才提示人工确认。
        for match in re.finditer(r"<Icon\s+name=\{([^}]*)\}", text):
            expr = match.group(1)
            literals = []
            for literal in re.finditer(r"""["']([a-z0-9_]+)["']""", expr):
                # 跳过比较用的取值（preference === "light"），只留三元分支里的图标名。
                if expr[: literal.start()].rstrip().endswith(("==", "!=")):
                    continue
                literals.append(literal.group(1))
            if literals:
                names.update(literals)
                continue
            line = text.count("\n", 0, match.start()) + 1
            dynamic.append(f"{path.relative_to(ROOT)}:{line}")
    return sorted(names), dynamic


def _shape_targets(font_path: Path, names: list[str]) -> dict[str, str]:
    """用 harfbuzz 跑一遍真实排版，得到每个图标名替换成的字形名。

    不能直接按名字取字形：字体里存在别名（`auto_fix_high` 落到 `auto_fix`），
    而写错的别名会静默退化成「原样画出字母」。走一遍 shaping 才知道浏览器最终
    会拿到哪个字形。

    只返回「确实被替换成单个字形」的名字 —— 缺失的由调用方报错。
    """
    import uharfbuzz as hb
    from fontTools.ttLib import TTFont

    # uharfbuzz 不认识 woff2：先解成 ttf 再交给它。
    font = TTFont(font_path)
    font.flavor = None
    with tempfile.NamedTemporaryFile(suffix=".ttf", delete=False) as handle:
        font.save(handle.name)
        ttf = Path(handle.name)
    try:
        face = hb.Face(ttf.read_bytes())
        shaper = hb.Font(face)
        targets: dict[str, str] = {}
        for name in names:
            buf = hb.Buffer()
            buf.add_str(name)
            buf.guess_segment_properties()
            hb.shape(shaper, buf)
            glyphs = [shaper.glyph_to_string(info.codepoint) for info in buf.glyph_infos]
            if len(glyphs) == 1 and glyphs[0] != ".notdef":
                targets[name] = glyphs[0]
        return targets
    finally:
        ttf.unlink(missing_ok=True)


def check(font_path: Path, names: list[str]) -> int:
    targets = _shape_targets(font_path, names)
    missing = [name for name in names if name not in targets]
    print(f"字体：{font_path.relative_to(ROOT)}（{font_path.stat().st_size / 1024:.1f} KB）")
    print(f"源码里的图标：{len(names)} 个")
    if missing:
        print("\n以下图标在当前字体里画不出来（会被原样显示成文字）：", file=sys.stderr)
        for name in missing:
            print(f"  - {name}", file=sys.stderr)
        print(
            "\n补法：拿全量字体重新生成 —— tools/subset-icons.py --from <全量>.woff2 --write",
            file=sys.stderr,
        )
        return 1

    aliases = {name: glyph for name, glyph in targets.items() if name != glyph}
    if aliases:
        print("别名（名字与字形不同，属正常）：" + "，".join(f"{k}→{v}" for k, v in sorted(aliases.items())))
    print("全部图标都有对应字形。")
    return 0


def write_subset(source: Path, names: list[str]) -> int:
    from fontTools import subset
    from fontTools.ttLib import TTFont

    targets = _shape_targets(source, names)
    missing = [name for name in names if name not in targets]
    if missing:
        print(f"源字体里缺少这些图标，拒绝生成：{missing}", file=sys.stderr)
        return 1

    font = TTFont(source)
    options = subset.Options()
    # Material Symbols 的图标连字挂在 rlig（Required Ligatures）里，不是 liga。
    # 只保留 rlig：其他特性（rclt 等）在这个字体里是空壳，留着只会拖慢子集化。
    options.layout_features = ["rlig"]
    # 关掉布局闭包是关键的一步。打开时，子集化会把「凡是能由已保留字母拼出来的
    # 连字」全部算作可达字形 —— 字母表是全的，于是整套图标被原样拉回来，
    # 产物仍然是 3 MB 以上，白做。关掉之后由裁剪阶段按实际保留的字形收敛。
    options.layout_closure = False
    options.glyph_names = True
    options.notdef_outline = True
    options.recalc_bounds = False
    options.drop_tables = ["DSIG"]

    subsetter = subset.Subsetter(options=options)
    subsetter.populate(
        unicodes=[ord(char) for char in LIGATURE_CHARS],
        glyphs=sorted(set(targets.values())),
    )
    subsetter.subset(font)

    font.flavor = "woff2"
    font.save(FONT)
    print(f"已生成 {FONT.relative_to(ROOT)}：{FONT.stat().st_size / 1024:.1f} KB")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description="Material Symbols 图标字体子集化与校验")
    parser.add_argument("--from", dest="source", type=Path, help="完整字体路径（配合 --write）")
    parser.add_argument("--write", action="store_true", help="重新生成仓库里的字体文件")
    parser.add_argument("--list", action="store_true", help="只列出收集到的图标名")
    args = parser.parse_args()

    names, dynamic = collect()
    if args.list:
        print("\n".join(names))
        return 0
    if dynamic:
        # 动态传值的名字脚本收集不到：列出来，让人确认它们确实来自静态清单。
        print("注意：以下位置是动态图标名，脚本无法静态收集，请确认其来源已覆盖：")
        for location in dynamic:
            print(f"  - {location}")

    if args.write:
        if not args.source:
            parser.error("--write 需要 --from <完整字体>")
        if not args.source.is_file():
            parser.error(f"找不到源字体：{args.source}")
        status = write_subset(args.source, names)
        if status == 0:
            status = check(FONT, names)
        return status
    return check(FONT, names)


if __name__ == "__main__":
    raise SystemExit(main())
