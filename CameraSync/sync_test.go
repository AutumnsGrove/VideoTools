package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTestRecording(t *testing.T, path, data string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func readTestRecording(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func testDay() time.Time {
	return time.Date(2026, time.December, 21, 13, 45, 0, 0, time.Local)
}

func TestParseDestIndex(t *testing.T) {
	cases := []struct {
		name     string
		fileType string
		date     string
		want     int
		ok       bool
	}{
		{"video-001-2026-12-21.mp4", "video", "2026-12-21", 1, true},
		{"photo-012-2026-12-21.heic", "photo", "2026-12-21", 12, true},
		{"video-003-2026-12-21_compressed.mp4", "video", "2026-12-21", 3, true},
		{"video-1000-2026-12-21.mov", "video", "2026-12-21", 1000, true},
		{"video-000-2026-12-21.mp4", "video", "2026-12-21", 0, false},
		{"video-abc-2026-12-21.mp4", "video", "2026-12-21", 0, false},
		{"video-001-2026-12-22.mp4", "video", "2026-12-21", 0, false},
		{"photo-001-2026-12-21.mp4", "video", "2026-12-21", 0, false},
		{"._video-001-2026-12-21.mp4", "video", "2026-12-21", 0, false},
		{"video-001-2026-12-21.mp4.tmp", "video", "2026-12-21", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseDestIndex(tc.name, tc.fileType, tc.date)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseDestIndex(%q, %q, %q) = (%d, %v), want (%d, %v)",
				tc.name, tc.fileType, tc.date, got, ok, tc.want, tc.ok)
		}
	}
}

func TestPlanDayGroupNumbersAfterHighestExisting(t *testing.T) {
	base := t.TempDir()
	root := t.TempDir()
	day := testDay()
	destDir := buildDestPath(base, day, "video")

	writeTestRecording(t, filepath.Join(destDir, "video-001-2026-12-21.mp4"), "earlier-one", day)
	writeTestRecording(t, filepath.Join(destDir, "video-003-2026-12-21.mp4"), "earlier-three", day.Add(time.Hour))

	newTime := day.Add(6 * time.Hour)
	src := filepath.Join(root, "DJI_20261221193033_0311_D.MP4")
	writeTestRecording(t, src, "new-recording", newTime)

	jobs, err := planDayGroup(base, []mediaFile{{path: src, date: newTime, fileType: "video"}})
	if err != nil {
		t.Fatalf("planDayGroup: %v", err)
	}
	want := filepath.Join(destDir, "video-004-2026-12-21.mp4")
	if len(jobs) != 1 || jobs[0].destPath != want {
		t.Fatalf("planned %+v, want dest %s", jobs, want)
	}
	if got := readTestRecording(t, filepath.Join(destDir, "video-001-2026-12-21.mp4")); got != "earlier-one" {
		t.Fatalf("existing video-001 was modified: %q", got)
	}
}

func TestPlanDayGroupMatchesExistingPlainCopy(t *testing.T) {
	base := t.TempDir()
	root := t.TempDir()
	day := testDay()
	destDir := buildDestPath(base, day, "video")
	existing := filepath.Join(destDir, "video-001-2026-12-21.mp4")
	writeTestRecording(t, existing, "same-recording", day)

	src := filepath.Join(root, "DJI_20261221133856_0309_D.MP4")
	writeTestRecording(t, src, "same-recording", day)

	jobs, err := planDayGroup(base, []mediaFile{{path: src, date: day, fileType: "video"}})
	if err != nil {
		t.Fatalf("planDayGroup: %v", err)
	}
	if len(jobs) != 1 || jobs[0].destPath != existing {
		t.Fatalf("planned %+v, want existing %s", jobs, existing)
	}
}

func TestPlanDayGroupMatchesCompressedAndNumbersNewRecording(t *testing.T) {
	orig := compressedTagCheck
	defer func() { compressedTagCheck = orig }()

	base := t.TempDir()
	root := t.TempDir()
	day := testDay()
	destDir := buildDestPath(base, day, "video")
	existing := filepath.Join(destDir, "video-001-2026-12-21.mp4")
	writeTestRecording(t, existing, "compressed", day)
	compressedTagCheck = func(path string) bool { return path == existing }

	src1 := filepath.Join(root, "DJI_20261221133856_0309_D.MP4")
	src2 := filepath.Join(root, "DJI_20261221193033_0311_D.MP4")
	t2 := day.Add(6 * time.Hour)
	writeTestRecording(t, src1, "raw-recording-one", day)
	writeTestRecording(t, src2, "raw-recording-two-is-longer", t2)

	jobs, err := planDayGroup(base, []mediaFile{
		{path: src1, date: day, fileType: "video"},
		{path: src2, date: t2, fileType: "video"},
	})
	if err != nil {
		t.Fatalf("planDayGroup: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("planned %d jobs, want 2", len(jobs))
	}
	if jobs[0].destPath != existing {
		t.Fatalf("first source mapped to %s, want existing %s", jobs[0].destPath, existing)
	}
	want := filepath.Join(destDir, "video-002-2026-12-21.mp4")
	if jobs[1].destPath != want {
		t.Fatalf("second source mapped to %s, want %s", jobs[1].destPath, want)
	}
}

func TestRunSyncKeepsSecondSameDayRecordingAfterPrune(t *testing.T) {
	srcRoot := t.TempDir()
	destRoot := t.TempDir()
	t1 := testDay()
	t2 := t1.Add(6 * time.Hour)

	src1 := filepath.Join(srcRoot, "DCIM", "DJI_001", "DJI_20261221133856_0309_D.MP4")
	writeTestRecording(t, src1, "first recording", t1)

	cfg := defaultConfig()
	cfg.Source = srcRoot
	cfg.Destination = destRoot
	cfg.Workers = 2

	sr, err := runSync(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("first runSync: %v", err)
	}
	if sr.copied != 1 || sr.failed != 0 {
		t.Fatalf("first sync copied=%d failed=%d, want 1/0", sr.copied, sr.failed)
	}
	firstDest := filepath.Join(buildDestPath(destRoot, t1, "video"), "video-001-2026-12-21.mp4")
	if got := readTestRecording(t, firstDest); got != "first recording" {
		t.Fatalf("first dest = %q", got)
	}

	// Simulate pruning/removing the first recording from the card, then
	// recording a second one on the same day.
	if err := os.Remove(src1); err != nil {
		t.Fatalf("remove first source: %v", err)
	}
	src2 := filepath.Join(srcRoot, "DCIM", "DJI_001", "DJI_20261221193033_0311_D.MP4")
	writeTestRecording(t, src2, "second recording body", t2)

	sr, err = runSync(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("second runSync: %v", err)
	}
	if sr.copied != 1 || sr.failed != 0 {
		t.Fatalf("second sync copied=%d failed=%d, want 1/0", sr.copied, sr.failed)
	}
	if got := readTestRecording(t, firstDest); got != "first recording" {
		t.Fatalf("first recording was overwritten: %q", got)
	}
	secondDest := filepath.Join(buildDestPath(destRoot, t2, "video"), "video-002-2026-12-21.mp4")
	if got := readTestRecording(t, secondDest); got != "second recording body" {
		t.Fatalf("second dest = %q", got)
	}

	audit, err := runVerify(cfg, 2)
	if err != nil {
		t.Fatalf("runVerify: %v", err)
	}
	if audit.fail != 0 || audit.pass != 1 {
		t.Fatalf("audit pass=%d fail=%d, want 1/0", audit.pass, audit.fail)
	}
}

func TestRunVerifyMatchesCompressedByRecordingTime(t *testing.T) {
	orig := compressedTagCheck
	defer func() { compressedTagCheck = orig }()

	srcRoot := t.TempDir()
	destRoot := t.TempDir()
	day := testDay()

	src := filepath.Join(srcRoot, "DCIM", "DJI_001", "DJI_20261221133856_0309_D.MP4")
	writeTestRecording(t, src, "raw video body that is longer", day)

	dest := filepath.Join(buildDestPath(destRoot, day, "video"), "video-001-2026-12-21.mp4")
	writeTestRecording(t, dest, "compressed body", day)
	compressedTagCheck = func(path string) bool { return path == dest }

	cfg := defaultConfig()
	cfg.Source = srcRoot
	cfg.Destination = destRoot
	cfg.Workers = 1

	audit, err := runVerify(cfg, 1)
	if err != nil {
		t.Fatalf("runVerify: %v", err)
	}
	if audit.fail != 0 || audit.pass != 1 {
		t.Fatalf("audit pass=%d fail=%d, want 1/0", audit.pass, audit.fail)
	}
	if len(audit.results) != 1 || audit.results[0].status != verifyCompressed {
		t.Fatalf("verify results = %+v, want verifyCompressed", audit.results)
	}
}
