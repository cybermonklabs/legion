package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFilesystemSamplerStopsAndJoins(t *testing.T) {
	root := diagnosticRoot(t, t.TempDir())
	sampler := startFilesystemSampler(root)
	sampler.stop()
	select {
	case <-sampler.done:
	default:
		t.Fatal("stop returned before sampler joined")
	}
	sampler.stop()
	if sampler.history.attempts < 1 || sampler.history.attempts > 14400 {
		t.Fatalf("sampling attempts = %d", sampler.history.attempts)
	}
	if runtime.GOOS == "linux" && sampler.history.successes < 1 {
		t.Fatalf("live filesystem sampling failed: %+v", sampler.history)
	}
}

func TestFilesystemHistoryRetainsMinimaBeyondRing(t *testing.T) {
	var history filesystemHistory
	at := time.Unix(100, 0)
	history.record(at, filesystemReading{device: 4, blockSize: 4096, freeBlocks: 3, availableBlocks: 2, freeInodes: 1}, nil)
	for i := range 100 {
		history.record(at.Add(time.Duration(i+1)*time.Second), filesystemReading{device: 4, blockSize: 4096, freeBlocks: 100, availableBlocks: 90, freeInodes: 80}, nil)
	}
	if history.retained != 16 || history.attempts != 101 || history.successes != 101 {
		t.Fatalf("retention counters = %+v", history)
	}
	if history.minimumFree.reading.freeBlocks != 3 || history.minimumAvailable.reading.availableBlocks != 2 || history.minimumInodes.reading.freeInodes != 1 {
		t.Fatalf("minima lost: %+v", history)
	}
	if !history.minimumInodes.at.Equal(at) {
		t.Fatalf("minimum timestamp = %s", history.minimumInodes.at)
	}
}

func TestFilesystemHistoryStopsAtAttemptLimit(t *testing.T) {
	var history filesystemHistory
	for i := range 14410 {
		history.record(time.Unix(int64(i), 0), filesystemReading{blockSize: 4096}, nil)
	}
	if history.attempts != 14400 || !history.exhausted || history.retained != 16 {
		t.Fatalf("attempt bound = %+v", history)
	}
}

func TestFilesystemSamplingErrorsStayExplicit(t *testing.T) {
	root := diagnosticRoot(t, t.TempDir())
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	sampler := startFilesystemSampler(root)
	sampler.stop()
	if sampler.history.attempts != 1 || sampler.history.failures != 1 || sampler.history.successes != 0 {
		t.Fatalf("closed-root sampling = %+v", sampler.history)
	}
	var history filesystemHistory
	history.record(time.Unix(1, 0), filesystemReading{}, errFilesystemUnavailable)
	if !history.unavailable || history.failures != 1 {
		t.Fatalf("unavailable API not recorded: %+v", history)
	}
}

func TestRemainingTreeCountsNestedSourcesWithoutFollowingLinks(t *testing.T) {
	dir := t.TempDir()
	writeDiagnosticFile(t, filepath.Join(dir, "src", "nested", "source"), "abc")
	writeDiagnosticFile(t, filepath.Join(dir, "cache", "object"), "12345")
	writeDiagnosticFile(t, filepath.Join(dir, "modcache", "module"), "1234567")
	writeDiagnosticFile(t, filepath.Join(dir, "gopath", "object"), "12345678901")
	writeDiagnosticFile(t, filepath.Join(dir, "go-build-remaining", "work"), "1234567890123")
	external := t.TempDir()
	writeDiagnosticFile(t, filepath.Join(external, "not-staged"), strings.Repeat("x", 16384))
	for name, target := range map[string]string{"external": external, "loop": ".", "broken": filepath.Join(external, "absent")} {
		if err := os.Symlink(target, filepath.Join(dir, "src", name)); err != nil {
			t.Fatal(err)
		}
	}
	root := diagnosticRoot(t, dir)
	census := collectRemainingTree(root, time.Now)
	if census.issues != 0 || census.visited != 14 {
		t.Fatalf("remaining census = %+v", census)
	}
	for i, want := range []struct{ files, bytes uint64 }{{1, 3}, {1, 5}, {1, 7}, {1, 11}, {1, 13}} {
		got := census.totals[i]
		if got.files != want.files || got.logicalBytes != want.bytes {
			t.Fatalf("subtotal %d = %+v, want files=%d bytes=%d", i, got, want.files, want.bytes)
		}
	}
	if census.symlinks != 3 {
		t.Fatalf("symlinks skipped = %d", census.symlinks)
	}
	if err := os.RemoveAll(external); err != nil {
		t.Fatal(err)
	}
}

func TestRemainingTreeEntryLimit(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 4100 {
		writeDiagnosticFile(t, filepath.Join(dir, "src", fmt.Sprint(i)), "x")
	}
	root := diagnosticRoot(t, dir)
	census := collectRemainingTree(root, func() time.Time { return time.Unix(1, 0) })
	if census.visited != 4096 || census.issues&censusEntryLimit == 0 || census.totals[0].files > 4095 {
		t.Fatalf("entry bound = %+v", census)
	}
}

func TestRemainingTreeDepthLimit(t *testing.T) {
	dir := t.TempDir()
	deep := filepath.Join(dir, "src")
	for range 34 {
		deep = filepath.Join(deep, "d")
	}
	writeDiagnosticFile(t, filepath.Join(deep, "beyond-bound"), "must-not-count")
	root := diagnosticRoot(t, dir)
	census := collectRemainingTree(root, func() time.Time { return time.Unix(1, 0) })
	if census.issues&censusDepthLimit == 0 || census.totals[0].files != 0 || census.visited > 32 {
		t.Fatalf("depth bound = %+v", census)
	}
}

func TestRemainingTreeCooperativeTimeLimit(t *testing.T) {
	dir := t.TempDir()
	writeDiagnosticFile(t, filepath.Join(dir, "src", "not-reached"), "x")
	root := diagnosticRoot(t, dir)
	calls := 0
	census := collectRemainingTree(root, func() time.Time {
		calls++
		if calls == 1 {
			return time.Unix(1, 0)
		}
		return time.Unix(1, 0).Add(250 * time.Millisecond)
	})
	if census.issues&censusTimeLimit == 0 || census.visited != 0 {
		t.Fatalf("time bound = %+v", census)
	}
}

func TestRemainingTreeErrorsAndUnavailableArePartial(t *testing.T) {
	root := diagnosticRoot(t, t.TempDir())
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	census := collectRemainingTree(root, time.Now)
	if census.issues&censusMetadataError == 0 {
		t.Fatalf("closed root was not partial: %+v", census)
	}
	census = collectRemainingTree(nil, time.Now)
	if census.issues&censusUnavailable == 0 {
		t.Fatalf("unavailable census = %+v", census)
	}
}

func TestCoverageFailureReportBoundAndSafety(t *testing.T) {
	dir := t.TempDir()
	writeDiagnosticFile(t, filepath.Join(dir, "src", "https-credentials.example-fixture-secret"), "fixture-secret https://credentials.example/")
	root := diagnosticRoot(t, dir)
	observation := &coverageObservation{temporary: strings.Repeat("quoted\"\n", 20000), root: root, sampler: startFilesystemSampler(root)}
	observation.sampler.stop()
	var report bytes.Buffer
	observation.report(&report)
	if report.Len() > 8192 || report.Len() == 0 || !strings.Contains(report.String(), "output_limit") {
		t.Fatalf("bounded report = %d bytes, output marker=%v", report.Len(), strings.Contains(report.String(), "output_limit"))
	}
	if strings.Contains(report.String(), "fixture-secret") || strings.Contains(report.String(), "https://credentials.example/") {
		t.Fatal("failure report exposed a filename or file contents")
	}
}

func TestCoverageFailureReportSurvivesMissingRootAndWriteFailure(t *testing.T) {
	observation := &coverageObservation{temporary: "missing", openError: os.ErrNotExist}
	var report bytes.Buffer
	observation.report(&report)
	if report.Len() == 0 || report.Len() > 8192 || !strings.Contains(report.String(), "unavailable") {
		t.Fatalf("unavailable report = %q", report.String())
	}
	file, err := os.CreateTemp(t.TempDir(), "closed-output")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	observation.report(file)
}

func diagnosticRoot(t *testing.T, path string) *os.File {
	t.Helper()
	root, err := openDiagnosticRoot(path)
	if errors.Is(err, errFilesystemUnavailable) {
		t.Skip("filesystem diagnostic APIs unavailable on this platform")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func writeDiagnosticFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
