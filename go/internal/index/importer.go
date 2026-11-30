package index

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"sync"
	"time"

	"videolib/internal/library"
	"videolib/internal/probe"
)

// ImportStats 是一次导入的统计。
type ImportStats struct {
	// Found 是本次扫描到的视频条数。
	Found int
	// Vanished 是索引里当前标记为「消失」的条数（累计值，不是本次新增）。
	//
	// 累计而不是增量：判定消失要求「所在目录被完整枚举过」，而没被完整枚举的
	// 目录会保持上次状态，所以这个数字就是「索引里有多少条暂时看不到文件」，
	// 也是界面上「N 个文件找不到」那一栏的来源。
	Vanished int
	// Probed 是本次实际跑了 ffprobe 的条数。
	Probed int
	// MediaCached 是复用了既有媒体信息、没有重复探测的条数。
	MediaCached int
	// Written 是实际写入数据库的行数。没有变化的记录不重写，因此它通常远小于
	// Found —— 热导入（什么都没变）时是 0。
	Written int
	// Issues 是扫描中发现的非致命问题（文件名无法解析、边车 JSON 损坏等）。
	Issues []library.Issue
}

// Import 把某个视频库同步进索引，幂等，可随时重跑。
//
// 它负责协调 library（文件与边车 JSON）与 probe（媒体信息），但自身不实现其中
// 任何一方的逻辑。放在索引包而不是绑定层，是为了让 app.go 保持「只做参数校验
// 与事件转发」的薄度。
func Import(
	ctx context.Context,
	store *Store,
	libID string,
	root string,
	prober *probe.Prober,
	onProgress func(done, total int),
) (ImportStats, error) {
	scan, err := library.Scan(ctx, root)
	if err != nil {
		return ImportStats{}, err
	}
	return importScan(ctx, store, libID, root, scan, prober, onProgress)
}

// Rebuild 清空派生索引后重建，个人数据（收藏、评分、进度、播放计数）原样保留。
//
// 与 Import 的唯一区别是先把旧记录丢掉，让「文件已不在磁盘上」的行彻底消失，
// 而不是留着 missing=1。user_data 是唯一无法从文件重建的数据，它的主键是业务键
// (library_id, actress, fanha)，重建后仍然对得上，所以绝不能被一起清掉 ——
// 界面上「重建会保留收藏、评分和进度」的承诺，靠的就是这里不清 user_data。
//
// 顺序是刻意的：先扫描，扫不出来就直接失败，旧索引一行都不动。反过来（先清空
// 再扫描）的话，库根临时读不到就会留下一个空索引，用户看到的是「收藏和视频全
// 没了」，而这本来只是一次读失败。
func Rebuild(
	ctx context.Context,
	store *Store,
	libID string,
	root string,
	prober *probe.Prober,
	onProgress func(done, total int),
) (ImportStats, error) {
	scan, err := library.Scan(ctx, root)
	if err != nil {
		return ImportStats{}, err
	}
	if err := store.ClearVideos(ctx); err != nil {
		return ImportStats{}, err
	}
	return importScan(ctx, store, libID, root, scan, prober, onProgress)
}

// importScan 把一次已完成扫描的结果写进索引。
func importScan(
	ctx context.Context,
	store *Store,
	libID string,
	root string,
	scan library.ScanResult,
	prober *probe.Prober,
	onProgress func(done, total int),
) (ImportStats, error) {
	stats := ImportStats{Found: len(scan.Candidates), Issues: scan.Issues}

	cached, err := store.mediaCache(ctx, libID)
	if err != nil {
		return ImportStats{}, err
	}

	items, probed, reused, err := buildPending(ctx, scan, cached, prober, onProgress)
	if err != nil {
		return ImportStats{}, err
	}
	stats.Probed = probed
	stats.MediaCached = reused

	stale := vanishedKeys(root, scan.Complete, items, cached)
	if err := store.writePending(ctx, libID, root, items, stale); err != nil {
		return ImportStats{}, err
	}
	stats.Written = countWritten(items)

	if stats.Vanished, err = store.countMissing(ctx, libID); err != nil {
		return ImportStats{}, err
	}
	return stats, nil
}

func countWritten(items []pending) int {
	written := 0
	for _, item := range items {
		if !item.unchanged {
			written++
		}
	}
	return written
}

// pending 是一条待写入索引的完整记录。
type pending struct {
	candidate library.Candidate
	meta      library.Video
	info      probe.MediaInfo

	// fileMtime 是最终写进索引的修改时间。
	//
	// 探测失败时它保持上一次的值（见 buildPending），这样下次导入仍会判定
	// 「文件变过、需要重探」；如果照抄新的 mtime，失败的结果就被固化下来，
	// 那个文件的时长/分辨率再也不会更新。
	fileMtime int64

	// unchanged 表示这一行与索引里的内容完全一致，可以跳过写入。
	unchanged bool
}

// probeWorkers 是同时启动的 ffprobe 进程数。
//
// 串行探测在几千条规模下是「每次几百毫秒 × 条数」；但并发太高在机械盘与网络盘
// 上会互相拖慢（随机读放大约束的是磁盘，不是 CPU），所以只开一个很小的窗口。
const probeWorkers = 2

// buildPending 组装待写入记录，并决定哪些需要重新探测媒体信息。
//
// 探测走一个有界 worker pool：Prober 自己有并发上限，但调用方逐个等待的话那个
// 上限永远不会被用到。所有候选都过一遍这个池子（判断是否需要探测本身没有 IO），
// 进度因此仍然是单调的 1..N。
func buildPending(
	ctx context.Context,
	scan library.ScanResult,
	cached map[mediaKey]cachedVideo,
	prober *probe.Prober,
	onProgress func(done, total int),
) ([]pending, int, int, error) {
	total := len(scan.Candidates)
	items := make([]pending, total)
	for i, candidate := range scan.Candidates {
		item := pending{
			candidate: candidate,
			// 边车内容由 Scan 带出来：同一个 JSON 不必再读第二遍。
			meta:      scan.Summaries[candidate.Actress][candidate.Fanha],
			fileMtime: candidate.FileMtime,
		}
		if previous, ok := cached[mediaKey{actress: candidate.Actress, fanha: candidate.Fanha}]; ok {
			// 先继承既有媒体信息，探测成功时再覆盖。这样即使这次探测失败或
			// 被跳过，已有时长/编码也不会丢。
			item.info = previous.info
		}
		items[i] = item
	}

	if total == 0 {
		if onProgress != nil {
			onProgress(0, 0)
		}
		return items, 0, 0, nil
	}

	available := prober.Available()
	var (
		mu     sync.Mutex
		done   int
		probed int
		reused int
	)

	work := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < probeWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				item := &items[i]
				key := mediaKey{actress: item.candidate.Actress, fanha: item.candidate.Fanha}
				previous, hasPrevious := cached[key]

				succeeded := false
				if needsProbe(item.candidate, previous, hasPrevious, available) {
					info, err := prober.Probe(ctx, item.candidate.VideoPath)
					if err != nil {
						// 探测失败可降级：少几个展示字段，不影响浏览与播放。
						// 中断整次导入则会让一个损坏文件把整个库挡在门外。
						//
						// 降级必须留痕：这条日志是「为什么这个文件的时长一直是
						// 旧的」唯一线索。mtime 也一并保持旧值，下次导入仍会重试。
						//
						// 取消导致的失败不记日志：那是用户的选择，不是文件的
						// 问题，几千条日志会把真正的失败淹掉。
						if ctx.Err() == nil {
							log.Printf("探测失败，保留上次的媒体信息：%s: %v",
								item.candidate.VideoPath, err)
						}
						if hasPrevious {
							item.fileMtime = previous.fileMtime
						}
					} else {
						item.info = info
						succeeded = true
					}
				}
				if hasPrevious && previous.sameAs(item) {
					item.unchanged = true
				}

				// 进度在锁内发：两个 worker 各自回调会让事件乱序到达前端，
				// 进度条出现「100% → 78% → 92%」的倒退。
				mu.Lock()
				if succeeded {
					probed++
				} else {
					reused++
				}
				done++
				if onProgress != nil {
					onProgress(done, total)
				}
				mu.Unlock()
			}
		}()
	}

	var dispatchErr error
	for i := range items {
		select {
		case work <- i:
		case <-ctx.Done():
			dispatchErr = ctx.Err()
		}
		if dispatchErr != nil {
			break
		}
	}
	close(work)
	wg.Wait()

	// 取消后不提交任何结果：半次扫描写进索引，等于把「没扫到的部分」当成消失。
	if dispatchErr != nil {
		return nil, 0, 0, dispatchErr
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err
	}
	return items, probed, reused, nil
}

// needsProbe 判断是否需要为该视频重新读取媒体信息。
func needsProbe(
	candidate library.Candidate,
	previous cachedVideo,
	hasPrevious bool,
	proberAvailable bool,
) bool {
	if !proberAvailable {
		return false
	}
	if !hasPrevious {
		return true
	}
	// 文件改动过必须重探；上次没拿到时长也再试一次（可能是当时探测被中断）。
	//
	// 文件大小一起比：mtime 只到秒，同一秒内被替换的文件（rsync -t、批量解压、
	// 脚本覆盖）光看 mtime 是看不出来的，而大小几乎一定会变。
	return previous.fileMtime != candidate.FileMtime ||
		previous.fileSize != candidate.FileSize ||
		previous.info.DurationMs == 0
}

// vanishedKeys 返回本轮可以判定为「消失」的记录。
//
// 判据两条，缺一不可：
//  1. 它的演员目录本轮被完整枚举过，或者那个目录已经不存在了；
//  2. 本轮扫描没有产出这条记录。
//
// 目录存在但读不进来时两条都不成立，记录保持上次的 missing 状态 —— 否则
// 移动硬盘、网络盘的一次瞬时读失败，就会让整批正常视频从默认列表里消失。
func vanishedKeys(
	root string,
	complete []string,
	items []pending,
	cached map[mediaKey]cachedVideo,
) []mediaKey {
	inScope := make(map[string]bool, len(complete))
	for _, actress := range complete {
		inScope[actress] = true
	}

	// 索引里有记录、磁盘上已经没有这个演员目录的：它下面的记录确实全没了。
	// 这类演员不会出现在 complete 里（扫描只看得到存在的目录），要单独确认。
	for key := range cached {
		if inScope[key.actress] {
			continue
		}
		if _, err := os.Stat(library.ActressDir(root, key.actress)); errors.Is(err, fs.ErrNotExist) {
			inScope[key.actress] = true
		}
	}

	found := make(map[mediaKey]struct{}, len(items))
	for _, item := range items {
		found[mediaKey{actress: item.candidate.Actress, fanha: item.candidate.Fanha}] = struct{}{}
	}

	var stale []mediaKey
	for key, row := range cached {
		if !inScope[key.actress] || row.missing {
			continue
		}
		if _, ok := found[key]; ok {
			continue
		}
		stale = append(stale, key)
	}
	return stale
}

// writePending 在单个事务里完成「标记消失 → 写入变化 → 更新库信息」。
//
// 必须在事务里：中途失败会留下「一部分标了消失、一部分还没恢复」的中间状态。
// 写入是差分的 —— 与索引内容完全一致的记录直接跳过，所以「什么都没变」的热导入
// 只写 libraries 一行，而不是把全库重写一遍。被跳过的行 `imported_at` 因此停在
// 上一次真正发生变化的时间；这一列没有任何读取方，语义上反而更准确。
func (s *Store) writePending(
	ctx context.Context,
	libID string,
	root string,
	items []pending,
	stale []mediaKey,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启导入事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if len(stale) > 0 {
		mark, err := tx.PrepareContext(ctx, `
			UPDATE videos SET missing = 1
			 WHERE library_id = ? AND actress = ? AND fanha = ? AND missing = 0`)
		if err != nil {
			return fmt.Errorf("准备消失标记语句: %w", err)
		}
		for _, key := range stale {
			if _, err := mark.ExecContext(ctx, libID, key.actress, key.fanha); err != nil {
				_ = mark.Close()
				return fmt.Errorf("标记消失 %s/%s: %w", key.actress, key.fanha, err)
			}
		}
		if err := mark.Close(); err != nil {
			return fmt.Errorf("关闭消失标记语句: %w", err)
		}
	}

	statement, err := tx.PrepareContext(ctx, upsertVideoSQL)
	if err != nil {
		return fmt.Errorf("准备写入语句: %w", err)
	}
	defer func() { _ = statement.Close() }()

	now := time.Now().Format(time.RFC3339)
	for _, item := range items {
		if item.unchanged {
			continue
		}
		if _, err := statement.ExecContext(ctx, upsertArgs(libID, item, now)...); err != nil {
			return fmt.Errorf("写入 %s/%s: %w", item.candidate.Actress, item.candidate.Fanha, err)
		}
	}

	if _, err := tx.ExecContext(ctx, upsertLibrarySQL, libID, root, now, len(items)); err != nil {
		return fmt.Errorf("更新库信息: %w", err)
	}
	return tx.Commit()
}

const upsertVideoSQL = `
INSERT INTO videos (
  library_id, actress, fanha, stem, title, release_date, site_length_min,
  duration_ms, genres, cast_list, cover_rel, shots_rel, video_rel, file_size,
  file_mtime, width, height, vcodec, acodec, missing, scraped, scraped_at, imported_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT (library_id, actress, fanha) DO UPDATE SET
  stem            = excluded.stem,
  title           = excluded.title,
  release_date    = excluded.release_date,
  site_length_min = excluded.site_length_min,
  genres          = excluded.genres,
  cast_list       = excluded.cast_list,
  cover_rel       = excluded.cover_rel,
  shots_rel       = excluded.shots_rel,
  video_rel       = excluded.video_rel,
  file_size       = excluded.file_size,
  file_mtime      = excluded.file_mtime,
  scraped_at      = excluded.scraped_at,
  imported_at     = excluded.imported_at,
  missing         = 0,
  scraped         = excluded.scraped,
  duration_ms     = CASE WHEN excluded.duration_ms > 0  THEN excluded.duration_ms ELSE videos.duration_ms END,
  width           = CASE WHEN excluded.width       > 0  THEN excluded.width       ELSE videos.width       END,
  height          = CASE WHEN excluded.height      > 0  THEN excluded.height      ELSE videos.height      END,
  vcodec          = CASE WHEN excluded.vcodec      <> '' THEN excluded.vcodec     ELSE videos.vcodec      END,
  acodec          = CASE WHEN excluded.acodec      <> '' THEN excluded.acodec     ELSE videos.acodec      END`

const upsertLibrarySQL = `
INSERT INTO libraries (id, root, last_scan_at, video_count) VALUES (?,?,?,?)
ON CONFLICT (id) DO UPDATE SET
  root         = excluded.root,
  last_scan_at = excluded.last_scan_at,
  video_count  = excluded.video_count`

func upsertArgs(libID string, item pending, now string) []any {
	c := item.candidate
	return []any{
		libID, c.Actress, c.Fanha, c.Stem,
		item.meta.Title, item.meta.ReleaseDate, item.meta.SiteLengthMin,
		item.info.DurationMs, jsonArray(item.meta.Genres), jsonArray(item.meta.Cast),
		item.meta.Cover, jsonArray(item.meta.Screenshots),
		c.VideoRel, c.FileSize, item.fileMtime,
		item.info.Width, item.info.Height, item.info.VCodec, item.info.ACodec,
		0, boolToInt(c.Scraped), item.meta.ScrapedAt, now,
	}
}

// ── 媒体信息缓存 ─────────────────────────────────────────────────────────

type mediaKey struct {
	actress string
	fanha   string
}

// cachedVideo 是索引里既有的一条记录。
//
// 用途有两件：判断是否需要重探媒体信息，以及判断这一行是否已经与本次扫描结果
// 一致（一致就不写）。字段与 upsertVideoSQL 写入的列一一对应 —— 漏一个，那一列
// 的变化就永远写不进去，界面上的表现是「改了边车、刷新不变」，很难归因。
// 新增列时必须同步改这里与 sameAs。
type cachedVideo struct {
	missing   bool
	fileSize  int64
	fileMtime int64
	info      probe.MediaInfo

	stem          string
	title         string
	releaseDate   string
	siteLengthMin *int
	genres        string
	cast          string
	cover         string
	shots         string
	videoRel      string
	scraped       bool
	scrapedAt     string
}

// sameAs 判断这条记录与待写入项是否完全一致。
func (c cachedVideo) sameAs(item *pending) bool {
	if c.missing {
		// 上一轮被判消失、这一轮又出现了：必须写一次把 missing 复位。
		return false
	}

	meta := item.meta
	if c.stem != item.candidate.Stem ||
		c.videoRel != item.candidate.VideoRel ||
		c.fileSize != item.candidate.FileSize ||
		c.fileMtime != item.fileMtime ||
		c.scraped != item.candidate.Scraped {
		return false
	}
	if c.title != meta.Title ||
		c.releaseDate != meta.ReleaseDate ||
		c.cover != meta.Cover ||
		c.scrapedAt != meta.ScrapedAt {
		return false
	}
	if c.genres != jsonArray(meta.Genres) ||
		c.cast != jsonArray(meta.Cast) ||
		c.shots != jsonArray(meta.Screenshots) {
		return false
	}
	if !sameIntPtr(c.siteLengthMin, meta.SiteLengthMin) {
		return false
	}

	// 媒体字段写库时走 CASE 合并：新值为零就保留旧值。比较必须按合并后的结果，
	// 否则「这次没探到时长」会被当成「时长变了」，每次导入都重写一遍。
	return c.info.DurationMs == merged(item.info.DurationMs, c.info.DurationMs) &&
		c.info.Width == merged(item.info.Width, c.info.Width) &&
		c.info.Height == merged(item.info.Height, c.info.Height) &&
		c.info.VCodec == merged(item.info.VCodec, c.info.VCodec) &&
		c.info.ACodec == merged(item.info.ACodec, c.info.ACodec)
}

// merged 复刻 upsertVideoSQL 的 CASE 合并语义：新值为零时沿用旧值。
func merged[T comparable](next, previous T) T {
	var zero T
	if next == zero {
		return previous
	}
	return next
}

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (s *Store) mediaCache(ctx context.Context, libID string) (map[mediaKey]cachedVideo, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT actress, fanha, stem, title, release_date, site_length_min, genres,
		        cast_list, cover_rel, shots_rel, video_rel, file_size, file_mtime,
		        duration_ms, width, height, vcodec, acodec, missing, scraped, scraped_at
		   FROM videos WHERE library_id = ?`, libID)
	if err != nil {
		return nil, fmt.Errorf("读取媒体信息缓存: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cache := make(map[mediaKey]cachedVideo)
	for rows.Next() {
		var (
			key              mediaKey
			item             cachedVideo
			missing, scraped int
		)
		if err := rows.Scan(
			&key.actress, &key.fanha, &item.stem, &item.title, &item.releaseDate,
			&item.siteLengthMin, &item.genres, &item.cast, &item.cover, &item.shots,
			&item.videoRel, &item.fileSize, &item.fileMtime,
			&item.info.DurationMs, &item.info.Width, &item.info.Height,
			&item.info.VCodec, &item.info.ACodec,
			&missing, &scraped, &item.scrapedAt,
		); err != nil {
			return nil, fmt.Errorf("解析媒体信息缓存: %w", err)
		}
		item.missing = missing != 0
		item.scraped = scraped != 0
		cache[key] = item
	}
	return cache, rows.Err()
}

func (s *Store) countMissing(ctx context.Context, libID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM videos WHERE library_id = ? AND missing = 1`, libID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("统计消失记录: %w", err)
	}
	return count, nil
}

// jsonArray 把字符串切片编码为 JSON 数组。
//
// nil 切片会被 json.Marshal 编成 "null"，之后 json_each 查询会报错。
// 统一返回 "[]"，让「没有类别」在数据库里只有一种表示。
func jsonArray(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}
