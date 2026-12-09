package report_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

func run(t *testing.T, dir string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return string(out), exit.ExitCode()
	}
	t.Fatal(err)
	return "", -1
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type fixture struct{ root, repo, runfiles, cli string }

func setup(t *testing.T) fixture {
	t.Helper()
	f := fixture{root: t.TempDir(), repo: os.Getenv("REPORT_REPOSITORY"), cli: os.Getenv("PLAYWRIGHT_CLI")}
	f.runfiles = filepath.Join(f.root, "runfiles")
	write(t, filepath.Join(f.root, ".bazelrc"), nil)
	if err := os.MkdirAll(filepath.Join(f.runfiles, "_main", ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, ".bazelrc"), filepath.Join(f.runfiles, "_main", ".bazelrc")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.repo, ".github", "scripts"), filepath.Join(f.runfiles, "_main", ".github", "scripts")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "packages", "dispatch"), 0o755); err != nil {
		t.Fatal(err)
	}
	modules := filepath.Dir(filepath.Dir(filepath.Dir(f.cli)))
	if err := os.Symlink(modules, filepath.Join(f.root, "packages", "dispatch", "node_modules")); err != nil {
		t.Fatal(err)
	}
	return f
}

// blob runs the existing marker fixture, which needs no browser. The output is a real Playwright
// blob, including a failed first try where retries is one. No test program is generated here.
func (f fixture) blob(t *testing.T, name string, pass bool, retries int) []byte {
	t.Helper()
	dir := filepath.Join(f.root, "packages", "dispatch", "fixtures", name)
	fixtureDir := filepath.Join(f.repo, "tools", "bazelci", "testdata", "capture-playwright")
	write(t, filepath.Join(dir, "marker.spec.ts"), read(t, filepath.Join(fixtureDir, "marker.spec.ts")))
	config := filepath.Join(filepath.Dir(dir), "playwright.config.ts")
	write(t, config, read(t, filepath.Join(fixtureDir, "playwright.config.ts")))
	marker := t.TempDir()
	if pass {
		write(t, filepath.Join(marker, "marker"), nil)
	}
	blob := filepath.Join(t.TempDir(), "report.zip")
	out, code := run(t, filepath.Dir(dir), []string{"CAPTURE_MARKER_DIR=" + marker, "PLAYWRIGHT_BLOB_OUTPUT_FILE=" + blob},
		"bun", "--bun", f.cli, "test", filepath.Join(name, "marker.spec.ts"), "--config", config, "--reporter=blob", fmt.Sprintf("--retries=%d", retries), "--output", filepath.Join(t.TempDir(), "outputs"))
	want := 0
	if !pass && retries == 0 {
		want = 1
	}
	if code != want {
		t.Fatalf("Playwright exit %d, want %d:\n%s", code, want, out)
	}
	return read(t, blob)
}

// pack attaches a real blob to a native captured testlogs directory, then runs the production
// collector. Each invocation's first directory is d000001, but its target association differs.
func (f fixture) pack(t *testing.T, downloads, job, token, label string, attempt int, blob []byte) string {
	t.Helper()
	return f.packAs(t, downloads, 7, job, token, label, attempt, blob)
}

// packAs is pack of an invocation of run.
func (f fixture) packAs(t *testing.T, downloads string, run int64, job, token, label string, attempt int, blob []byte) string {
	t.Helper()
	native := t.TempDir()
	shape := filepath.Join(f.repo, "tools", "bazelci", "testdata", "bazel", "cold")
	if err := os.CopyFS(native, os.DirFS(shape)); err != nil {
		t.Fatal(err)
	}
	stream, err := bep.ReadFile(filepath.Join(native, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := stream.TestResults[0]
	data := read(t, filepath.Join(native, "bep.json"))
	var firstLog string
	for _, result := range stream.TestResults {
		for _, output := range result.Outputs {
			if before, after, ok := strings.Cut(output.URI, "/testlogs/"); ok {
				data = bytes.ReplaceAll(data, []byte(before+"/testlogs/"), []byte("file://"+native+"/testlogs/"))
				if result.ID == first.ID && output.Name == "test.log" {
					firstLog = filepath.Join(native, "testlogs", after)
				}
			}
		}
	}
	if firstLog == "" {
		t.Fatal("captured invocation has no first test log")
	}
	data = bytes.ReplaceAll(data, []byte(first.ID.Label), []byte(label))
	// Mark the first result as served. The blob still has to survive collection and merging.
	var rewritten bytes.Buffer
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		var event map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		id, _ := event["id"].(map[string]any)
		resultID, _ := id["testResult"].(map[string]any)
		if resultID["label"] == label {
			result := event["testResult"].(map[string]any)
			info, _ := result["executionInfo"].(map[string]any)
			if info == nil {
				info = map[string]any{}
			}
			info["cachedRemotely"] = true
			result["executionInfo"] = info
		}
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		rewritten.Write(line)
		rewritten.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(native, "bep.json"), rewritten.Bytes())
	write(t, filepath.Join(filepath.Dir(firstLog), "test.outputs", "blob-report", "report.zip"), blob)
	results := filepath.Join(downloads, fmt.Sprintf("bazel-results-%s-%d", job, attempt), token)
	m, err := bep.Bundle(bep.BundleInput{
		BEP: filepath.Join(native, "bep.json"), ExecLog: filepath.Join(native, "execution-log.binpb.zst"),
		Results: results, Cache: filepath.Join(t.TempDir(), token),
		Origin: bep.Origin{Repository: "example/legion", HeadSHA: strings.Repeat("a", 40), Event: "pull_request", RunID: run, Attempt: attempt, Job: job, Invocation: token, Architecture: "x64", Command: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Directories) == 0 || m.Directories[0].Path != "testlogs/d000001" {
		t.Fatalf("unexpected capture layout: %+v", m.Directories)
	}
	if _, err := bep.ReadArtifact(results); err != nil {
		t.Fatal(err)
	}
	return results
}

func (f fixture) merge(t *testing.T, downloads ...string) (string, string, int) {
	t.Helper()
	return f.mergeWith(t, nil, downloads...)
}

// mergeWith merges the downloads as one run's, with a --source of each of sources (<run id>=<dir>).
func (f fixture) mergeWith(t *testing.T, sources []string, downloads ...string) (string, string, int) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "merged")
	args := []string{"bash", filepath.Join(f.repo, ".github", "scripts", "dispatch-browser-report.sh")}
	for _, source := range sources {
		args = append(args, "--source", source)
	}
	text, code := run(t, f.root, []string{"RUNFILES_DIR=" + f.runfiles, "DISPATCH_BROWSER_REPORT_TOOLS=1", "GITHUB_STEP_SUMMARY=" + filepath.Join(t.TempDir(), "summary")},
		append(append(args, out), downloads...)...)
	return out, text, code
}

// stats is the merged report's row counts.
type stats struct{ Expected, Flaky, Unexpected int }

func statsOf(t *testing.T, out string) stats {
	t.Helper()
	var report struct{ Stats stats }
	if err := json.Unmarshal(read(t, filepath.Join(out, "report.json")), &report); err != nil {
		t.Fatal(err)
	}
	return report.Stats
}

// A replacement run's report reads its family (Decision 36): the replaced run 7 completed
// browser-second and uploaded no blob report of browser-first, which this run, 12, replaced. The
// report takes each target from the newest run that holds its blob report, so it holds both. Where
// run 7 also holds a failed browser-first, run 12's pass is the merged row, and run 7's failure
// still fails the report. Read as one run's, the two runs' artifacts of one name collide and are
// refused; a download that holds another run's invocation is refused.
func TestFamilyReportsTakeTheNewestCompleteSourceAndKeepOlderFailures(t *testing.T) {
	f := setup(t)
	pass := f.blob(t, "first", true, 0)
	failure := f.blob(t, "first", false, 0)
	flaky := f.blob(t, "second", false, 1)
	replaced, own := t.TempDir(), t.TempDir()
	f.packAs(t, replaced, 7, "browser-second", "second-0000", "//browser:second", 1, flaky)
	f.packAs(t, own, 12, "browser-first", "first-0000", "//browser:first", 1, pass)
	out, text, code := f.mergeWith(t, []string{"7=" + replaced}, own)
	if s := statsOf(t, out); code != 0 || s != (stats{Expected: 1, Flaky: 1}) {
		t.Fatalf("the family of runs 7 and 12: exit %d, %+v:\n%s", code, s, text)
	}
	if out, text, code := f.merge(t, own); code != 0 || statsOf(t, out) != (stats{Expected: 1}) {
		t.Fatalf("run 12's downloads alone: exit %d:\n%s", code, text)
	}

	failed := t.TempDir()
	f.packAs(t, failed, 7, "browser-first", "first-0000", "//browser:first", 1, failure)
	f.packAs(t, failed, 7, "browser-second", "second-0000", "//browser:second", 1, flaky)
	out, text, code = f.mergeWith(t, []string{"7=" + failed}, own)
	if s := statsOf(t, out); code != 1 || s != (stats{Expected: 1, Flaky: 1}) || !strings.Contains(text, "a later run clears no test failure") {
		t.Fatalf("run 7's failed browser-first beside run 12's pass: exit %d, %+v:\n%s", code, s, text)
	}
	if _, text, code := f.merge(t, own, failed); code != 1 || !strings.Contains(text, "has two blob reports at attempt 1") {
		t.Fatalf("the two runs' downloads read as one run's: exit %d:\n%s", code, text)
	}

	other := t.TempDir()
	f.packAs(t, other, 9, "browser-second", "second-0000", "//browser:second", 1, flaky)
	if _, text, code := f.mergeWith(t, []string{"8=" + other}, own); code != 1 || !strings.Contains(text, "was downloaded as run 8's, and its invocation is of run 9") {
		t.Fatalf("run 8's download holding run 9's invocation: exit %d:\n%s", code, text)
	}
}

func TestFamilyReportsKeepEachOlderSourceFailure(t *testing.T) {
	f := setup(t)
	// Each source runs the same marker spec for the same target.
	pass := f.blob(t, "first", true, 0)
	failure := f.blob(t, "first", false, 0)
	failed, intermediate, own := t.TempDir(), t.TempDir(), t.TempDir()
	f.packAs(t, failed, 7, "browser-first", "first-0000", "//browser:first", 1, failure)
	f.packAs(t, intermediate, 9, "browser-first", "first-0000", "//browser:first", 1, pass)
	f.packAs(t, own, 12, "browser-first", "first-0000", "//browser:first", 1, pass)

	for _, tc := range []struct {
		name    string
		sources []string
	}{
		{"failure then pass", []string{"7=" + failed, "9=" + intermediate}},
		{"pass then failure", []string{"9=" + intermediate, "7=" + failed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, text, code := f.mergeWith(t, tc.sources, own)
			if s := statsOf(t, out); s != (stats{Expected: 1}) {
				t.Fatalf("the selected newest source's passing row: exit %d, %+v:\n%s", code, s, text)
			}
			if !strings.Contains(text, "//browser:first: attempt 1 of run 12") {
				t.Fatalf("the selected target must come from run 12:\n%s", text)
			}
			if code != 1 || !strings.Contains(text, "a later run clears no test failure") {
				t.Fatalf("run 7's failure must survive run 9's pass beside run 12's selected pass: exit %d:\n%s", code, text)
			}
		})
	}

	t.Run("newest attempt within an older source", func(t *testing.T) {
		rerun := t.TempDir()
		f.packAs(t, rerun, 7, "browser-first", "first-0000", "//browser:first", 1, failure)
		f.packAs(t, rerun, 7, "browser-first", "first-0000", "//browser:first", 2, pass)
		out, text, code := f.mergeWith(t, []string{"7=" + rerun}, own)
		if s := statsOf(t, out); code != 0 || s != (stats{Expected: 1}) {
			t.Fatalf("run 7's passing attempt 2 supersedes its failed attempt 1: exit %d, %+v:\n%s", code, s, text)
		}
		if !strings.Contains(text, "//browser:first: attempt 1 of run 12") || strings.Contains(text, "a later run clears no test failure") {
			t.Fatalf("run 12 stays selected without retaining run 7's superseded failure:\n%s", text)
		}
	})
}

func TestPackedReportsKeepDistinctRowsAndNewestAttempts(t *testing.T) {
	f := setup(t)
	downloads := t.TempDir()
	pass := f.blob(t, "first", true, 0)
	oldFailure := f.blob(t, "first", false, 0)
	flaky := f.blob(t, "second", false, 1)
	f.pack(t, downloads, "browser-first", "first-0000", "//browser:first", 1, oldFailure)
	f.pack(t, downloads, "browser-first", "first-0000", "//browser:first", 2, pass)
	f.pack(t, downloads, "browser-second", "second-0000", "//browser:second", 1, flaky)
	out, text, code := f.merge(t, downloads)
	if code != 0 {
		t.Fatalf("merge exit %d:\n%s", code, text)
	}
	var report struct {
		Stats struct{ Expected, Flaky, Unexpected int }
	}
	if err := json.Unmarshal(read(t, filepath.Join(out, "report.json")), &report); err != nil {
		t.Fatal(err)
	}
	if report.Stats.Expected != 1 || report.Stats.Flaky != 1 || report.Stats.Unexpected != 0 {
		t.Fatalf("two distinct targets' rows or retry outcome lost: %+v\n%s", report.Stats, text)
	}
	if _, err := os.Stat(filepath.Join(out, "report-html", "index.html")); err != nil {
		t.Fatal(err)
	}
	// Equal ZIP basenames from both invocations must not overwrite either report.
	// Playwright also extracts resources and JSONL files into this directory during the merge.
	archives, err := filepath.Glob(filepath.Join(out, "blob-report", "*.zip"))
	if err != nil || len(archives) != 2 {
		t.Fatalf("kept %d blob archives (%v), want 2", len(archives), err)
	}

	t.Run("failed row still fails", func(t *testing.T) {
		failedDownloads := t.TempDir()
		f.pack(t, failedDownloads, "browser-failed", "failed-0000", "//browser:failed", 1, oldFailure)
		out, text, code := f.merge(t, failedDownloads)
		if code != 1 {
			t.Fatalf("failed row: exit %d:\n%s", code, text)
		}
		if err := json.Unmarshal(read(t, filepath.Join(out, "report.json")), &report); err != nil || report.Stats.Unexpected != 1 {
			t.Fatalf("failed row report: %+v (%v)", report.Stats, err)
		}
	})
	t.Run("invalid association refused", func(t *testing.T) {
		bad := t.TempDir()
		invocation := f.pack(t, bad, "browser-bad", "bad-0000", "//browser:bad", 1, pass)
		manifest := filepath.Join(invocation, "manifest.json")
		write(t, manifest, bytes.ReplaceAll(read(t, manifest), []byte("//browser:bad"), []byte("//browser:forged")))
		_, text, code := f.merge(t, bad)
		if code == 0 {
			t.Fatalf("invalid report association passed:\n%s", text)
		}
	})
}
