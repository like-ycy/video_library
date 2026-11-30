package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// IssueKind 标示扫描中发现的问题类别。
type IssueKind string

const (
	// IssueUnparsableName 文件名提取不出番号。不中断扫描，但要列给用户看。
	IssueUnparsableName IssueKind = "unparsable_name"
	// IssueSidecar 边车 JSON 读取或解析失败。
	IssueSidecar IssueKind = "sidecar"
	// IssueDirUnreadable 演员目录存在但读不进来（权限、网络盘抖动）。
	//
	// 与「目录被删掉」必须分开：前者不能作为「这下面视频已消失」的依据，
	// 否则一个临时读失败就会让正常视频从默认列表里消失。
	IssueDirUnreadable IssueKind = "dir_unreadable"
)

// Issue 是扫描中发现的一个非致命问题。
//
// 之所以收集而不是直接返回错误：一个命名不规范的文件或一个损坏的 JSON
// 不应该让整次扫描失败 —— 用户会因此看不到其它几百条本来正常的视频。
type Issue struct {
	Kind    IssueKind
	Actress string
	Subject string // 触发问题的文件名或路径
	Message string
}

// ScanResult 是一次扫描的产出。
type ScanResult struct {
	Candidates []Candidate
	Issues     []Issue

	// Complete 是本轮「已完整枚举」的演员目录名。
	//
	// 索引层用它划定「可以判定消失」的范围：只有完整枚举过的目录里没出现的
	// 记录才允许标 missing。目录存在但读不进来时它不在这个列表里 —— 那下面的
	// 视频必须保持上次状态，否则一次网络盘抖动就能让整批正常视频消失。
	Complete []string

	// Summaries 是各演员目录的边车内容，按番号索引。
	//
	// 扫描已经读过边车（要判刮削状态与缺图），这里原样带出去，索引层就不必
	// 为同一个文件再读一遍。
	Summaries map[string]map[string]Video
}

// Scan 遍历库根下的演员目录，收集视频并标注刮削状态。
//
// ctx 只在目录之间检查：os.ReadDir 本身不可中断，而遍历几百个目录是毫秒级的事。
// 真正耗时的是导入阶段的 ffprobe，那里另有一层取消检查。
func Scan(ctx context.Context, root string) (ScanResult, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return ScanResult{}, fmt.Errorf("读取库根目录 %s: %w", root, err)
	}

	result := ScanResult{Summaries: make(map[string]map[string]Video, len(entries))}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return ScanResult{}, err
		}
		if !entry.IsDir() || entry.Name() == MetaDirName {
			continue
		}
		candidates, issues, summary, complete := scanActress(root, entry.Name())
		result.Candidates = append(result.Candidates, candidates...)
		result.Issues = append(result.Issues, issues...)
		result.Summaries[entry.Name()] = summary
		if complete {
			result.Complete = append(result.Complete, entry.Name())
		}
	}

	sort.Slice(result.Candidates, func(i, j int) bool {
		a, b := result.Candidates[i], result.Candidates[j]
		if a.Actress != b.Actress {
			return a.Actress < b.Actress
		}
		// 排序稳定，UI 每次刷新顺序才不会跳。用番号而不是文件名做次序键：
		// 文件名带修饰后缀（-c / -4k）时，两者的顺序不一致会造成困惑。
		return a.Fanha < b.Fanha
	})
	return result, nil
}

// scanActress 扫描单个演员目录。
//
// complete 表示这个目录是否被完整枚举：
//   - 目录不存在（被删掉）：算完整枚举，结果就是空集，它下面的记录确实该判消失；
//   - 目录存在但读不进来（权限被改、网络盘瞬时错误）：不算完整，调用方不得据此
//     改动任何记录的消失状态。
func scanActress(root, actress string) (candidates []Candidate, issues []Issue, summary map[string]Video, complete bool) {
	actressDir := ActressDir(root, actress)

	// 先读目录再读边车：读目录失败的两种原因（不存在 / 读不进来）必须分开处理，
	// 而边车读取失败在两种情况下都只会退化成「没有元数据」，先判断目录能省掉
	// 一条会误导人的边车 Issue。
	entries, err := os.ReadDir(actressDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil, true
		}
		return nil, []Issue{{
			Kind: IssueDirUnreadable, Actress: actress, Subject: actressDir,
			Message: fmt.Sprintf("读取演员目录失败，本次不判定该目录下的视频是否消失: %v", err),
		}}, nil, false
	}

	face, issue := loadSummary(actressDir, actress)
	if issue != nil {
		issues = append(issues, *issue)
	}

	known := make(map[string]Video, len(face.Videos))
	for _, video := range face.Videos {
		known[video.Fanha] = video
	}

	for _, entry := range entries {
		if entry.IsDir() || !IsVideoFile(entry.Name()) {
			continue
		}
		stem := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		fanha, ok := NormalizeFanha(stem)
		if !ok {
			issues = append(issues, Issue{
				Kind: IssueUnparsableName, Actress: actress, Subject: entry.Name(),
				Message: "无法从文件名提取番号，重命名后重新扫描",
			})
			continue
		}

		var size, mtime int64
		if info, statErr := entry.Info(); statErr == nil {
			size = info.Size()
			mtime = info.ModTime().Unix()
		}

		videoPath := filepath.Join(actressDir, entry.Name())
		record, scraped := known[fanha]
		candidate := Candidate{
			Actress:    actress,
			Fanha:      fanha,
			Stem:       stem,
			ActressDir: actressDir,
			VideoPath:  videoPath,
			VideoRel:   relToRoot(root, videoPath),
			VideoFile:  entry.Name(),
			FileSize:   size,
			FileMtime:  mtime,
			Scraped:    scraped,
			ArtDir:     ArtDir(actressDir, stem),
		}
		if scraped {
			candidate.MissingFiles = MissingArtFiles(actressDir, record)
			// 记录里一个图片路径都没有，同样是「没有图」—— 只比较「记录里的
			// 文件在不在」会把它算成齐全，那正是「有 json、没图片、界面却不说
			// 缺图」的由来。
			candidate.MissingArt = len(record.ArtFiles()) == 0 ||
				len(candidate.MissingFiles) > 0
		}
		candidates = append(candidates, candidate)
	}
	return candidates, issues, known, true
}

// loadSummary 读取边车 JSON。文件不存在是正常状态（尚未刮削），不产生 Issue。
func loadSummary(actressDir, actress string) (ActressSummary, *Issue) {
	path := SidecarPath(actressDir, actress)
	summary, err := ReadSummary(path)
	if err == nil {
		return summary, nil
	}
	if os.IsNotExist(err) {
		return ActressSummary{Schema: SidecarSchema, Actress: actress}, nil
	}
	return ActressSummary{Schema: SidecarSchema, Actress: actress}, &Issue{
		Kind: IssueSidecar, Actress: actress, Subject: path, Message: err.Error(),
	}
}

// MissingArtFiles 返回边车里记录、但磁盘上不存在的图片（相对演员目录，正斜杠）。
//
// 记录里提到的每个文件都要查：cover 与 screenshots 都是 Go 写进 JSON 的，少了
// 任何一个，UI 上都是「图不对」。早期实现只看封面 —— 截图整个目录丢失、封面还
// 在时仍显示「已刮削」，而用户看到的是「有 json、没有 images」，却拿不到任何提示。
//
// 返回空切片有歧义（可能图齐全，也可能记录里压根没有图片字段），调用方用
// Video.ArtFiles() 的长度区分这两者。
func MissingArtFiles(actressDir string, record Video) []string {
	var missing []string
	for _, rel := range record.ArtFiles() {
		if !artExists(actressDir, rel) {
			missing = append(missing, rel)
		}
	}
	return missing
}

// artExists 检查图片文件是否真的在磁盘上且非空。
//
// 只看 JSON 里的字段是不够的：写入字段与实际下载图片是两步，
// 上次刮削中断会留下「有记录、没图片」的状态。
func artExists(actressDir, rel string) bool {
	if rel == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(actressDir, filepath.FromSlash(rel)))
	return err == nil && !info.IsDir() && info.Size() > 0
}

// relToRoot 返回相对库根的路径，统一用正斜杠 —— 这个值会进数据库，
// 换平台读取时必须仍然可用。数据库中永不存绝对路径。
func relToRoot(root, abs string) string {
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(rel)
}
