package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	lipgloss "charm.land/lipgloss/v2"
)

var (
	videoExts = map[string]bool{
		".mp4": true, ".mov": true, ".avi": true,
		".mkv": true, ".m4v": true, ".3gp": true,
	}
	photoExts = map[string]bool{
		".jpg": true, ".jpeg": true, ".png": true,
		".tiff": true, ".tif": true, ".heic": true, ".heif": true,
	}
)

type mediaFile struct {
	path     string
	date     time.Time
	fileType string // "video" or "photo"
}

type copyResult struct {
	src         string
	dst         string
	copied      bool
	skipped     bool
	emptySource bool
	reason      string // "identical", "compressed", "new file", "size mismatch", etc.
	err         error
}

type destEntry struct {
	path    string
	index   int
	ext     string
	size    int64
	modTime time.Time
}

type job struct {
	file     mediaFile
	destPath string
}

func getFileDate(path string) (time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

func daySuffix(day int) string {
	if day >= 10 && day <= 20 {
		return fmt.Sprintf("%dth", day)
	}
	switch day % 10 {
	case 1:
		return fmt.Sprintf("%dst", day)
	case 2:
		return fmt.Sprintf("%dnd", day)
	case 3:
		return fmt.Sprintf("%drd", day)
	default:
		return fmt.Sprintf("%dth", day)
	}
}

func buildDestPath(outputBase string, date time.Time, fileType string) string {
	year := fmt.Sprintf("%d", date.Year())
	month := date.Format("January")
	day := daySuffix(date.Day())

	if fileType == "photo" {
		return filepath.Join(outputBase, year, month, day, "photos")
	}
	return filepath.Join(outputBase, year, month, day)
}

func generateFilename(index int, date time.Time, fileType, ext string) string {
	return fmt.Sprintf("%s-%03d-%s%s", fileType, index, date.Format("2006-01-02"), ext)
}

func discoverMedia(dcimPath string) ([]mediaFile, error) {
	var files []mediaFile

	err := filepath.WalkDir(dcimPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}

		ext := strings.ToLower(filepath.Ext(path))
		var fileType string
		if videoExts[ext] {
			fileType = "video"
		} else if photoExts[ext] {
			fileType = "photo"
		} else {
			return nil
		}

		date, err := getFileDate(path)
		if err != nil {
			return nil
		}

		files = append(files, mediaFile{path: path, date: date, fileType: fileType})
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(files, func(i, j int) bool {
		if files[i].date.Equal(files[j].date) {
			return files[i].path < files[j].path
		}
		return files[i].date.Before(files[j].date)
	})

	return files, nil
}

func copyFile(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	written, err := io.Copy(out, in)
	if err != nil {
		os.Remove(dst)
		return err
	}

	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}

	// Verify copied size matches source.
	if written != srcInfo.Size() {
		os.Remove(dst)
		return fmt.Errorf("size mismatch: source %d bytes, copied %d bytes", srcInfo.Size(), written)
	}

	os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime())
	return nil
}

// compressedTagCheck is called to recognize videos compressed by this tool.
// It is a variable so tests can stub the ffprobe call.
var compressedTagCheck = checkCompressedTag

// parseDestIndex extracts the sequence number from a destination filename such
// as video-001-2026-12-21.mp4 (or a legacy ..._compressed.mp4 variant).
func parseDestIndex(name, fileType, dateStr string) (int, bool) {
	prefix := fileType + "-"
	if !strings.HasPrefix(name, prefix) {
		return 0, false
	}
	rest := name[len(prefix):]
	dash := strings.IndexByte(rest, '-')
	if dash <= 0 || dash >= len(rest)-1 {
		return 0, false
	}
	num := rest[:dash]
	for _, r := range num {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	index, err := strconv.Atoi(num)
	if err != nil || index < 1 {
		return 0, false
	}
	rest = rest[dash+1:]
	if !strings.HasPrefix(rest, dateStr) {
		return 0, false
	}
	rest = rest[len(dateStr):]
	if strings.HasPrefix(rest, "_compressed") {
		rest = rest[len("_compressed"):]
	}
	if !strings.HasPrefix(rest, ".") || len(rest) < 2 || strings.Contains(rest[1:], ".") {
		return 0, false
	}
	return index, true
}

func listDayDestinations(destDir, fileType string, date time.Time) ([]destEntry, error) {
	dirEntries, err := os.ReadDir(destDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	dateStr := date.Format("2006-01-02")
	var out []destEntry
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		index, ok := parseDestIndex(name, fileType, dateStr)
		if !ok {
			continue
		}
		info, err := de.Info()
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", filepath.Join(destDir, name), err)
		}
		out = append(out, destEntry{
			path:    filepath.Join(destDir, name),
			index:   index,
			ext:     strings.ToLower(filepath.Ext(name)),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].index != out[j].index {
			return out[i].index < out[j].index
		}
		return out[i].path < out[j].path
	})
	return out, nil
}

// planDayGroup maps each source file for one day and type to a destination
// path. Existing destinations are matched by recording time plus size (plain
// copy) or compressed tag (video), never by card position alone. Unmatched
// files are numbered after the highest existing file in that day's folder.
func planDayGroup(outputBase string, group []mediaFile) ([]job, error) {
	if len(group) == 0 {
		return nil, nil
	}
	destDir := buildDestPath(outputBase, group[0].date, group[0].fileType)
	entries, err := listDayDestinations(destDir, group[0].fileType, group[0].date)
	if err != nil {
		return nil, fmt.Errorf("reading destination %s: %w", destDir, err)
	}

	maxIndex := 0
	for _, e := range entries {
		if e.index > maxIndex {
			maxIndex = e.index
		}
	}

	used := make([]bool, len(entries))
	matched := make([]bool, len(group))
	planned := make([]job, len(group))

	for i, mf := range group {
		srcInfo, err := os.Stat(mf.path)
		if err != nil || srcInfo.Size() == 0 {
			continue
		}
		ext := strings.ToLower(filepath.Ext(mf.path))

		// Prefer an uncompressed exact copy with the same recording time.
		match := -1
		for j, e := range entries {
			if used[j] || e.ext != ext || !e.modTime.Equal(srcInfo.ModTime()) {
				continue
			}
			if e.size == srcInfo.Size() {
				match = j
				break
			}
		}
		// Otherwise match an in-place compressed copy (videos only).
		if match < 0 && group[0].fileType == "video" {
			for j, e := range entries {
				if used[j] || e.ext != ext || !e.modTime.Equal(srcInfo.ModTime()) {
					continue
				}
				if e.size > 0 && compressedTagCheck(e.path) {
					match = j
					break
				}
			}
		}
		if match >= 0 {
			used[match] = true
			matched[i] = true
			planned[i] = job{file: mf, destPath: entries[match].path}
		}
	}

	next := maxIndex + 1
	for i, mf := range group {
		if matched[i] {
			continue
		}
		srcInfo, err := os.Stat(mf.path)
		if err == nil && srcInfo.Size() == 0 {
			planned[i] = job{file: mf}
			continue
		}
		ext := strings.ToLower(filepath.Ext(mf.path))
		name := generateFilename(next, mf.date, mf.fileType, ext)
		planned[i] = job{file: mf, destPath: filepath.Join(destDir, name)}
		next++
	}
	return planned, nil
}

// planJobs groups discovered files by day and type, then plans a destination
// for every file in chronological order.
func planJobs(outputBase string, files []mediaFile) ([]job, error) {
	type dayKey struct {
		date     string
		fileType string
	}
	groups := make(map[dayKey][]mediaFile)
	for _, f := range files {
		k := dayKey{date: f.date.Format("2006-01-02"), fileType: f.fileType}
		groups[k] = append(groups[k], f)
	}

	var jobs []job
	for _, group := range groups {
		planned, err := planDayGroup(outputBase, group)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, planned...)
	}
	return jobs, nil
}

// checkCompressedTag runs a lightweight ffprobe to see if a file on disk
// carries our "camera-sync/compressed" metadata comment. Only called when
// sizes don't match, so the extra exec is rare.
func checkCompressedTag(path string) bool {
	cmd := exec.Command("ffprobe",
		"-v", "quiet",
		"-print_format", "json",
		"-show_entries", "format_tags=comment",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	var data struct {
		Format struct {
			Tags map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &data); err != nil {
		return false
	}
	return data.Format.Tags["comment"] == compressedByUs
}

func processFile(ctx context.Context, mf mediaFile, destPath string, dryRun bool) copyResult {
	// Check source file integrity — reject 0-byte files.
	srcInfo, err := os.Stat(mf.path)
	if err != nil {
		return copyResult{src: mf.path, dst: destPath, err: fmt.Errorf("cannot stat source: %w", err)}
	}
	if srcInfo.Size() == 0 {
		// Aborted/unfinalized recording. Nothing to copy — report it as an
		// empty source rather than a failure so it doesn't fail the run.
		return copyResult{src: mf.path, dst: destPath, emptySource: true, reason: "0-byte recording on card"}
	}
	if destPath == "" {
		return copyResult{src: mf.path, err: fmt.Errorf("no destination path planned")}
	}
	destDir := filepath.Dir(destPath)

	// If destination exists, verify its integrity against source.
	if dstInfo, err := os.Stat(destPath); err == nil {
		if dstInfo.Size() == srcInfo.Size() {
			return copyResult{src: mf.path, dst: destPath, skipped: true, reason: "identical"}
		}
		// Size mismatch — check if destination was compressed by us before
		// assuming it's corrupt. Only probe video files with non-zero size.
		if dstInfo.Size() > 0 && isVideoPath(destPath) && compressedTagCheck(destPath) {
			return copyResult{src: mf.path, dst: destPath, skipped: true, reason: "compressed"}
		}
		// Genuinely incomplete/corrupt — needs (re-)copy.
		if dryRun {
			return copyResult{src: mf.path, dst: destPath, copied: true,
				reason: fmt.Sprintf("size mismatch: src %s, dst %s", formatBytes(srcInfo.Size()), formatBytes(dstInfo.Size()))}
		}
		os.Remove(destPath)
	} else {
		// Destination doesn't exist yet.
		if dryRun {
			return copyResult{src: mf.path, dst: destPath, copied: true, reason: "new file"}
		}
	}

	// Check for cancellation before starting a potentially large copy.
	if ctx.Err() != nil {
		return copyResult{src: mf.path, err: ctx.Err()}
	}

	if err := os.MkdirAll(destDir, 0755); err != nil {
		return copyResult{src: mf.path, err: err}
	}

	if err := copyFile(mf.path, destPath); err != nil {
		return copyResult{src: mf.path, err: err}
	}

	return copyResult{src: mf.path, dst: destPath, copied: true}
}

// syncResult summarizes a sync run and returns the paths of the video files that
// were copied (not skipped), for downstream compression.
type syncResult struct {
	copied        int32
	skipped       int32
	failed        int32
	empty         int32
	total         int
	elapsed       time.Duration
	copiedVideos  []string // destination paths of video files that were actually copied this run
	discoverStart time.Time
	totalDiscover time.Duration
}

// runSync performs discovery and the copy phase. It returns the paths of video
// files that were newly copied this session. When dryRun is true it performs
// the same mapping and verification but never copies or deletes anything.
func runSync(ctx context.Context, cfg config, dryRun bool) (syncResult, error) {
	res := syncResult{discoverStart: time.Now()}

	if _, err := os.Stat(cfg.Source); os.IsNotExist(err) {
		return res, fmt.Errorf("source path does not exist: %s", cfg.Source)
	}

	lipgloss.Print(timestamp() + " " + infoStyle.Render("Discovering media files..."))
	files, err := discoverMedia(cfg.Source)
	if err != nil {
		return res, fmt.Errorf("scanning: %w", err)
	}
	res.totalDiscover = time.Since(res.discoverStart).Round(time.Millisecond)
	lipgloss.Println(" " + successStyle.Render(fmt.Sprintf("found %d files", len(files))) +
		" " + dimStyle.Render(fmt.Sprintf("(%s)", res.totalDiscover)))
	fmt.Println()

	if len(files) == 0 {
		lipgloss.Println(warnStyle.Render("No media files found."))
		return res, nil
	}

	// Group by date+type and plan destinations against what already exists.
	jobs, err := planJobs(cfg.Destination, files)
	if err != nil {
		return res, fmt.Errorf("planning destinations: %w", err)
	}

	jobCh := make(chan job, len(jobs))
	resultCh := make(chan copyResult, len(jobs))
	var wg sync.WaitGroup

	for i := 0; i < cfg.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				if ctx.Err() != nil {
					resultCh <- copyResult{src: j.file.path, dst: j.destPath, err: ctx.Err()}
					continue
				}
				resultCh <- processFile(ctx, j.file, j.destPath, dryRun)
			}
		}()
	}

	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	go func() {
		wg.Wait()
		close(resultCh)
	}()

	progressLabel := "Syncing"
	if dryRun {
		progressLabel = "Verifying"
	}

	var copied, skipped, failed, empty atomic.Int32
	total := len(jobs)
	processed := 0
	syncStart := time.Now()
	var printMu sync.Mutex
	var copiedVideos []string

	for r := range resultCh {
		processed++
		printMu.Lock()

		switch {
		case r.emptySource:
			empty.Add(1)
			fmt.Print("\r\033[K")
			lipgloss.Println(timestamp() + " " + warnStyle.Render("EMPTY") + " " +
				dimStyle.Render(filepath.Base(r.src)) + " " +
				dimStyle.Render("("+r.reason+")"))
		case r.err != nil:
			failed.Add(1)
			fmt.Print("\r\033[K")
			lipgloss.Println(timestamp() + " " + errorStyle.Render("FAIL") + " " +
				dimStyle.Render(filepath.Base(r.src)) + " " + errorStyle.Render(r.err.Error()))
		case r.copied:
			copied.Add(1)
			fmt.Print("\r\033[K")
			if dryRun {
				detail := ""
				if r.reason != "" {
					detail = " " + dimStyle.Render("("+r.reason+")")
				}
				lipgloss.Println(timestamp() + " " + copiedStyle.Render("NEED") + detail +
					" " + dimStyle.Render(r.src) + " " + dimStyle.Render("->") + " " + valueStyle.Render(r.dst))
			} else {
				lipgloss.Println(timestamp() + " " + copiedStyle.Render("COPY") + " " +
					dimStyle.Render(r.src) + " " + dimStyle.Render("->") + " " + valueStyle.Render(r.dst))
			}
			if isVideoPath(r.dst) {
				copiedVideos = append(copiedVideos, r.dst)
			}
		case r.skipped:
			skipped.Add(1)
			fmt.Print("\r\033[K")
			switch r.reason {
			case "compressed":
				lipgloss.Println(timestamp() + " " + successStyle.Render("  OK") + " " +
					dimStyle.Render("Compressed:") + " " + valueStyle.Render(r.dst))
			default:
				lipgloss.Println(timestamp() + " " + successStyle.Render("  OK") + " " +
					dimStyle.Render("Synced:") + " " + valueStyle.Render(r.dst))
			}
		}

		elapsed := time.Since(syncStart)
		bar := renderSyncProgressBar(processed, total, 30, elapsed)
		// Swap label for dry-run.
		bar = strings.Replace(bar, "Syncing:", progressLabel+":", 1)
		fmt.Print("\r" + bar)

		printMu.Unlock()
	}

	elapsed := time.Since(syncStart)
	bar := renderSyncProgressBar(total, total, 30, elapsed)
	bar = strings.Replace(bar, "Syncing:", progressLabel+":", 1)
	fmt.Print("\r\033[K" + bar)
	fmt.Println()
	fmt.Println()

	res.copied = copied.Load()
	res.skipped = skipped.Load()
	res.failed = failed.Load()
	res.empty = empty.Load()
	res.total = total
	res.elapsed = time.Since(res.discoverStart).Round(time.Millisecond)
	res.copiedVideos = copiedVideos
	return res, nil
}

func isVideoPath(path string) bool {
	return videoExts[strings.ToLower(filepath.Ext(path))]
}
