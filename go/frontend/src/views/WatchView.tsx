import { useEffect, useMemo, useRef, useState } from "react";
import {
  Button,
  Input,
  Popover,
  PopoverContent,
  PopoverTrigger,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "xwang-ui";
import { call } from "../api";
import { useFeedback } from "../feedback";
import { useTasks } from "../tasks";
import type { Library, Video } from "../types";
import {
  EmptyState,
  Icon,
  PageHeader,
  RefreshButton,
} from "../components/shell";
import { VideoCard } from "../components/card";

const PAGE_SIZE = 120;
export function WatchView({
  library,
  mode,
  keyword,
  onOpen,
  navigate,
  addLibrary,
  refreshToken,
}: {
  library?: Library;
  mode: string;
  keyword: string;
  onOpen: (item: Video, play?: boolean) => void;
  navigate: (route: string) => void;
  addLibrary: () => void;
  refreshToken: number;
}) {
  const [actors, setActors] = useState<
    { actress: string; total: number; missing: number }[]
  >([]);
  const [genres, setGenres] = useState<string[]>([]);
  const [actor, setActor] = useState("");
  const [actorSearch, setActorSearch] = useState("");
  const [query, setQuery] = useState(keyword);
  const [selectedGenres, setSelectedGenres] = useState<string[]>([]);
  const [favorite, setFavorite] = useState(false);
  // 番号正序是全部影片与演员视频的默认排序。
  const [sort, setSort] = useState("fanha");
  const [desc, setDesc] = useState(false);
  const [showActors, setShowActors] = useState(mode === "actresses");
  const [page, setPage] = useState(1);
  const [items, setItems] = useState<Video[]>([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [version, setVersion] = useState(0);
  const { task } = useTasks();
  const { notify } = useFeedback();
  const request = useRef(0);
  // 演员页选中具体演员后固定按番号正序，排序控件一并停用。
  const forceFanha = mode === "actresses" && actor !== "";
  const effSort = forceFanha ? "fanha" : sort;
  const effDesc = forceFanha ? false : desc;
  // 演员名按名称正序（中文按拼音，数字段按数值）。
  const sortedActors = useMemo(
    () =>
      [...actors].sort((a, b) =>
        a.actress.localeCompare(b.actress, "zh-Hans-CN", { numeric: true }),
      ),
    [actors],
  );
  const actorKeyword = actorSearch.trim().toLowerCase();
  const visibleActors = sortedActors.filter((a) =>
    a.actress.toLowerCase().includes(actorKeyword),
  );
  useEffect(() => {
    setQuery(keyword);
    setPage(1);
  }, [keyword]);
  useEffect(() => {
    let active = true;
    if (!library?.available) return;
    Promise.all([
      call("ListActresses", library.id),
      call("ListGenres", library.id),
    ])
      .then(([a, g]) => {
        if (active) {
          setActors(a ?? []);
          setGenres(g ?? []);
        }
      })
      .catch((error) => {
        if (active) notify(`读取筛选项失败：${String(error)}`, "error");
      });
    return () => {
      active = false;
    };
  }, [
    library?.id,
    library?.available,
    version,
    refreshToken,
    task.indexVersion,
    notify,
  ]);
  useEffect(() => {
    const ticket = ++request.current;
    let active = true;
    if (!library?.available) return;
    setLoading(true);
    setError("");
    call(
      "QueryVideos",
      library.id,
      {
        Actress: mode === "actresses" ? actor : "",
        Keyword: query,
        Genres: selectedGenres,
        FavoriteOnly: favorite,
        IncludeMissing: false,
        MinDurationMs: 0,
      },
      { Field: effSort, Desc: effDesc },
      page,
      PAGE_SIZE,
    )
      .then((result) => {
        if (active && ticket === request.current) {
          setItems((old) =>
            page === 1
              ? result.items
              : [
                  ...new Map(
                    [...old, ...result.items].map((item) => [item.id, item]),
                  ).values(),
                ],
          );
          setTotal(result.total);
        }
      })
      .catch((error) => {
        if (active) setError(String(error));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [
    library?.id,
    library?.available,
    mode,
    actor,
    query,
    selectedGenres,
    favorite,
    effSort,
    effDesc,
    page,
    version,
    refreshToken,
    task.indexVersion,
  ]);
  function chooseActor(name: string) {
    setActor(name);
    setPage(1);
  }
  function changeGenres(next: string[]) {
    setSelectedGenres(next);
    setPage(1);
  }
  const title = mode === "actresses" ? "演员" : "全部影片";
  if (!library)
    return (
      <div className="page">
        <PageHeader title={title} />
        <EmptyState
          title="还没有添加视频库"
          desc="添加一个目录，结构为 演员名/视频文件.mp4"
        >
          <Button onClick={addLibrary}>添加视频库</Button>
        </EmptyState>
      </div>
    );
  if (!library.available)
    return (
      <div className="page">
        <PageHeader title={title} />
        <EmptyState title="视频库不可用" desc={library.root}>
          <Button onClick={() => navigate("settings-library")}>
            视频库管理
          </Button>
        </EmptyState>
      </div>
    );
  return (
    <div className="page watch-page">
      <PageHeader
        title={actor || title}
        sub={
          actor || query || selectedGenres.length || favorite
            ? `共 ${total} 部影片`
            : `共 ${total} 部影片 · ${actors.length} 位演员`
        }
      >
        <RefreshButton
          onClick={() => {
            setPage(1);
            setVersion((n) => n + 1);
          }}
          disabled={loading}
        />
        {mode === "actresses" && (
          <Button
            variant="secondary"
            size="sm"
            aria-expanded={showActors}
            aria-controls="actor-panel"
            onClick={() => setShowActors((value) => !value)}
          >
            {showActors ? "隐藏演员栏" : "显示演员栏"}
          </Button>
        )}
      </PageHeader>
      <div className={`watch-root${showActors ? "" : " hide-actors"}`}>
        <aside className="actor-panel" id="actor-panel" aria-label="演员列表">
          <div className="actor-panel-head">
            <Icon name="search" />
            <Input
              className="pl-8"
              aria-label="搜索演员"
              placeholder="搜索演员"
              value={actorSearch}
              onChange={(e) => setActorSearch(e.target.value)}
            />
          </div>
          <div className="actor-list">
            <button
              type="button"
              aria-pressed={!actor}
              onClick={() => chooseActor("")}
            >
              <span className="actor-avatar">
                <Icon name="person" />
              </span>
              全部演员
              <span className="actor-count">{actors.length} 位</span>
            </button>
            {actorKeyword && !visibleActors.length && (
              <p className="p-3 text-xs text-muted">没有匹配的演员</p>
            )}
            {visibleActors.map((a) => (
              <button
                type="button"
                key={a.actress}
                aria-pressed={actor === a.actress}
                title={
                  a.missing
                    ? `${a.actress} · 缺失 ${a.missing} 个文件`
                    : a.actress
                }
                onClick={() => chooseActor(a.actress)}
              >
                <span
                  className="actor-avatar"
                  aria-hidden="true"
                  data-tone={(a.actress.codePointAt(0) ?? 0) % 4}
                >
                  {Array.from(a.actress)[0]}
                </span>
                <span className="truncate">{a.actress}</span>
                <span className="actor-count">{a.total} 部</span>
              </button>
            ))}
          </div>
        </aside>
        <div className="watch-main">
          <div className="filters">
            <GenreFilter
              genres={genres}
              selected={selectedGenres}
              onChange={changeGenres}
            />
            <Button
              size="sm"
              variant={favorite ? "default" : "secondary"}
              aria-pressed={favorite}
              onClick={() => {
                setFavorite((v) => !v);
                setPage(1);
              }}
            >
              <Icon name="favorite" fill={favorite} />
              仅收藏
            </Button>
            <Select
              value={effSort}
              disabled={forceFanha}
              onValueChange={(value) => {
                setSort(value);
                setPage(1);
              }}
            >
              <SelectTrigger
                aria-label="排序"
                title={forceFanha ? "已选择演员，固定按番号正序" : undefined}
                className="w-[112px]"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {Object.entries({
                  release_date: "发布时间",
                  file_size: "文件大小",
                  duration_ms: "真实时长",
                  title: "标题",
                  fanha: "番号",
                  actress: "演员",
                  scraped_at: "刮削时间",
                }).map(([value, label]) => (
                  <SelectItem key={value} value={value}>
                    {label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Button
              variant="secondary"
              size="sm"
              disabled={forceFanha}
              title={forceFanha ? "已选择演员，固定按番号正序" : undefined}
              onClick={() => {
                setDesc((v) => !v);
                setPage(1);
              }}
            >
              <span aria-hidden="true">{desc ? "↓" : "↑"}</span>
              {desc ? "降序" : "升序"}
            </Button>
          </div>
          {error && (
            <p role="alert" className="p-4 text-danger">
              查询失败：{error}
            </p>
          )}
          <div className="video-grid" aria-busy={loading}>
            {items.map((item) => (
              <VideoCard key={item.id} item={item} onOpen={onOpen} />
            ))}
            {!loading && !error && !items.length && (
              <EmptyState
                title="没有符合条件的视频"
                desc="放宽筛选条件，或扫描视频库建立索引。"
              >
                <Button onClick={() => navigate("scan")}>去扫描入库</Button>
              </EmptyState>
            )}
          </div>
          {(loading || items.length < total) && (
            <div className="load-more">
              {loading ? (
                "加载中…"
              ) : (
                <Button
                  variant="secondary"
                  onClick={() => setPage((n) => n + 1)}
                >
                  加载更多（{items.length} / {total}）
                </Button>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function GenreFilter({
  genres,
  selected,
  onChange,
}: {
  genres: string[];
  selected: string[];
  onChange: (next: string[]) => void;
}) {
  const chip = (genre: string) => {
    const active = selected.includes(genre);
    return (
      <button
        key={genre}
        type="button"
        className="genre-chip"
        title={genre}
        aria-pressed={active}
        onClick={() =>
          onChange(
            active ? selected.filter((g) => g !== genre) : [...selected, genre],
          )
        }
      >
        {genre}
      </button>
    );
  };
  return (
    <div className="genre-filter">
      <button
        type="button"
        className="genre-chip"
        aria-pressed={!selected.length}
        onClick={() => onChange([])}
      >
        全部
      </button>
      {genres.slice(0, 5).map(chip)}
      {genres.length > 0 && (
        <Popover>
          <PopoverTrigger
            className="genre-more"
            title={selected.join("、") || "查看所有分类"}
          >
            {selected.length ? `已选 ${selected.length} 类` : "更多分类"}
            <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true">
              <path
                d="m4 6 4 4 4-4"
                stroke="currentColor"
                strokeWidth="1.6"
                fill="none"
                strokeLinecap="round"
              />
            </svg>
          </PopoverTrigger>
          <PopoverContent
            align="start"
            className="w-[380px] max-w-[90vw]"
            aria-label="影片分类"
          >
            <div className="mb-3 flex items-center justify-between">
              <strong>影片分类 · 同时匹配所选分类</strong>
              <Button
                variant="ghost"
                size="sm"
                disabled={!selected.length}
                onClick={() => onChange([])}
              >
                清空分类
              </Button>
            </div>
            <div className="genre-list">{genres.map(chip)}</div>
          </PopoverContent>
        </Popover>
      )}
    </div>
  );
}
