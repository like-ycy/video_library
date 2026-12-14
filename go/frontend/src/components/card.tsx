import { useState } from "react";
import { Button, Card, Progress } from "xwang-ui";
import type { Video } from "../types";
import { formatTimecode, formatRelativeTime } from "../format.js";
import { Icon } from "./shell";

export function Cover({ item, lazy = false }: { item: Video; lazy?: boolean }) {
  const [failed, setFailed] = useState("");
  if (!item.coverUrl || failed === item.coverUrl) {
    return (
      <span className="cover-placeholder">
        <Icon name="movie" />
        暂无封面
      </span>
    );
  }
  return (
    <img
      src={item.coverUrl}
      alt={`${item.fanha} 封面`}
      loading={lazy ? "lazy" : "eager"}
      onError={() => setFailed(item.coverUrl)}
    />
  );
}

export function VideoCard({
  item,
  kind = "movies",
  onOpen,
  onClear,
}: {
  item: Video;
  kind?: string;
  onOpen: (item: Video, play?: boolean) => void;
  onClear?: () => void;
}) {
  const progress =
    item.durationMs > 0
      ? Math.min(100, (item.watchPositionMs / item.durationMs) * 100)
      : 0;
  const poster = <Cover item={item} lazy />;
  if (kind === "continue")
    return (
      <Card className="continue-card rounded-dialog p-0 gap-0 overflow-hidden">
        <Button
          variant="ghost"
          className="continue-thumb h-auto rounded-none p-0"
          aria-label={`继续播放 ${item.fanha}`}
          onClick={() => onOpen(item, true)}
        >
          {poster}
          <span className="fanha-chip mono">{item.fanha}</span>
          <span className="continue-play">
            <Icon name="play_arrow" />
          </span>
          <Progress
            className="absolute inset-x-0 bottom-0 h-1 rounded-none"
            value={progress}
            aria-label="播放进度"
          />
        </Button>
        <div className="continue-body">
          <div className="continue-title">{item.title || "（无标题）"}</div>
          <div className="continue-meta mono">
            <span>
              {formatTimecode(item.watchPositionMs)} /{" "}
              {formatTimecode(item.durationMs)}
            </span>
            <span className="continue-pct">{Math.round(progress)}%</span>
          </div>
          <div className="continue-foot">
            <span className="muted" title={item.actress}>
              {item.actress}
            </span>
            <span>{formatRelativeTime(item.lastPlayedAt)}</span>
            {onClear && (
              <Button
                variant="ghost"
                size="sm"
                className="continue-clear"
                onClick={onClear}
              >
                清除进度
              </Button>
            )}
          </div>
        </div>
      </Card>
    );
  if (kind === "recent")
    return (
      <Card className="history-card rounded-dialog p-3">
        <Button
          variant="ghost"
          className="history-poster h-auto p-0 rounded-card"
          onClick={() => onOpen(item)}
          aria-label={`查看 ${item.fanha}`}
        >
          {poster}
        </Button>
        <div className="history-body">
          <div className="history-top">
            <span className="mono text-primary">{item.fanha}</span>
            <span className="muted">{item.actress}</span>
          </div>
          <div className="history-title">{item.title || "（无标题）"}</div>
          <Progress className="my-2" value={progress} aria-label="播放进度" />
          <div className="history-meta mono">
            <span>
              {formatTimecode(item.watchPositionMs)} /{" "}
              {formatTimecode(item.durationMs)}
            </span>
            <span>×{item.playCount}</span>
          </div>
        </div>
        <div className="history-actions">
          <Button size="sm" onClick={() => onOpen(item, true)}>
            继续
          </Button>
        </div>
      </Card>
    );
  return (
    <Card className="video-card rounded-dialog p-0">
      {/* 主区域不能用 xwang-ui Button：inline-flex + control-h 会把海报压成细条 */}
      <button
        type="button"
        className="video-card-main"
        onClick={() => onOpen(item)}
        aria-label={`查看 ${item.fanha}`}
      >
        <div className="poster">
          {poster}
          <span className="fanha-chip mono">{item.fanha}</span>
          {item.favorite && (
            <span className="fav-btn">
              <Icon name="favorite" fill />
            </span>
          )}
          <div className="poster-meta">
            <span
              className={
                item.missing || !item.scraped ? "poster-issue" : "sr-only"
              }
            >
              {item.missing ? "文件异常" : item.scraped ? "已刮削" : "未刮削"}
            </span>
            {item.rating ? (
              <span
                className="card-rating"
                aria-label={`评分 ${item.rating} 星`}
              >
                <Icon name="star" fill />
                {item.rating}
              </span>
            ) : null}
            <span className="stat">
              {item.durationMs > 0 ? formatTimecode(item.durationMs) : "—"}
            </span>
          </div>
          {progress > 0 && (
            <Progress
              className="absolute inset-x-0 bottom-0 h-1 rounded-none"
              value={progress}
              aria-label="播放进度"
            />
          )}
        </div>
        <div className="card-body">
          <div className="card-title" title={item.title}>
            {item.title || item.fanha}
          </div>
          <div className="card-meta">
            <span className="card-actress" title={item.actress}>
              {item.actress || "—"}
            </span>
            {item.releaseDate && (
              <span title={item.releaseDate}>{item.releaseDate}</span>
            )}
          </div>
        </div>
      </button>
      <button
        type="button"
        className="card-play"
        title={item.playable ? "播放" : "文件不可播放"}
        aria-label={`播放 ${item.fanha}`}
        disabled={!item.playable}
        onClick={() => onOpen(item, true)}
      >
        <Icon name="play_arrow" fill />
      </button>
    </Card>
  );
}
