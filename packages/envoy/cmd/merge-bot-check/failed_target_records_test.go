package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	gazelleLabel   = "//:gazelle_test"
	biomeLabel     = "//.github/scripts:check_biome_tree"
	textcheckLabel = "//packages/daemon/internal/textcheck:textcheck_test"
)

type recordedTarget struct {
	Inputs     []string `json:"inputs"`
	WholeTree  bool     `json:"whole_tree"`
	Records    []string `json:"records"`
	NamedPaths []string `json:"named_paths"`
	Defects    []string `json:"defects"`
}

type recordedLeg struct {
	Complete   bool                      `json:"complete"`
	Reason     string                    `json:"reason"`
	Options    []string                  `json:"bazel_options"`
	LegDefects *[]string                 `json:"leg_defects"`
	Targets    map[string]recordedTarget `json:"-"`
}

func recordFixture(t *testing.T, name string) string {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "whole-tree", name+".log.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type recordedLegInput struct {
	label, class, log    string
	marked, cut, defects bool
}

func writeRecordedLeg(t *testing.T, in recordedLegInput) recordedLeg {
	t.Helper()
	w := newLegWorkspace(t)
	write := func(name, data string) { scriptWrite(t, name, data) }
	rewrite(t, w.in.verdict, "//a:a_test", in.label)
	rewrite(t, w.in.verdict, `"deleted_packages":`, `"options":["--cpu=k8","--test_env=X=y"],"deleted_packages":`)
	rewrite(t, filepath.Join(w.in.inputs, "1.txt"), "//a:a_test\n", in.label+"\n")
	rewrite(t, w.in.rules, "//a:a_test", in.label)
	rewrite(t, w.in.rules, "sh_test", in.class)
	if in.defects {
		rewrite(t, w.in.rules, `"stringListValue":[]`, `"stringListValue":["external"]`)
		rewrite(t, w.in.verdict, `"targets":[`, `"targets":[{"label":"//:unrun","outcome":"INCOMPLETE","complete":false,"reasons":["no result"]},`)
	}
	rewrite(t, w.in.verdict, `{"label":"//b:b_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"}`, `{"label":"//b:b_test","outcome":"FAIL","complete":true,"status":"FAILED"}`)
	write(filepath.Join(w.in.inputs, "2.txt"), "//b:b_test\n//a:BUILD.bazel\n//a:a_test.sh\n//a:link.txt\n//a:data\n")
	if !in.defects {
		f, err := os.OpenFile(w.in.rules, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(`{"type":"RULE","rule":{"name":"//b:b_test","ruleClass":"sh_test"}}` + "\n")
		if closeErr := f.Close(); err != nil || closeErr != nil {
			t.Fatalf("append rule: %v; close: %v", err, closeErr)
		}
	}
	outputs := filepath.Join(w.dir, "outputs")
	write(filepath.Join(outputs, "1.label"), in.label+"\n")
	if in.log != "" {
		write(filepath.Join(outputs, "1.log"), in.log)
	}
	if in.cut {
		write(filepath.Join(outputs, "1.cut"), "")
	}
	write(filepath.Join(outputs, "2.label"), "//b:b_test\n")
	write(filepath.Join(outputs, "2.log"), "other test's failure\n")
	tree := filepath.Join(w.dir, "tree.txt")
	treeLabels := ""
	if in.marked {
		treeLabels = in.label + "\n"
	}
	write(tree, treeLabels)
	got := getRecordedLeg(t, w, "--outputs", outputs, "--tree", tree)
	if len(got.Targets) != 2 {
		t.Fatalf("want two failed targets: %+v", got)
	}
	return got
}

func getRecordedLeg(t *testing.T, w legWorkspace, options ...string) recordedLeg {
	t.Helper()
	out := filepath.Join(w.dir, "failed-targets.json")
	var stdout, stderr bytes.Buffer
	args := []string{"failed-targets", "--verdict", w.in.verdict, "--inputs", w.in.inputs,
		"--tools", w.in.tools, "--executed", w.in.executed, "--rules", w.in.rules, "--workspace", w.in.workspace, "--out", out}
	code := run(t.Context(), append(args, options...), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("failed-targets exit %d, want 0: %s%s", code, &stdout, &stderr)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return decodeRecordedLeg(t, b)
}

func decodeRecordedLeg(t *testing.T, data []byte) recordedLeg {
	t.Helper()
	var got struct {
		recordedLeg
		Targets []struct {
			Label string `json:"label"`
			recordedTarget
		} `json:"targets"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	got.recordedLeg.Targets = make(map[string]recordedTarget)
	for _, target := range got.Targets {
		got.recordedLeg.Targets[target.Label] = target.recordedTarget
	}
	if len(got.Targets) != len(got.recordedLeg.Targets) {
		t.Fatalf("repeated failed target: %s", data)
	}
	return got.recordedLeg
}

func TestFailedTargetsRecordsFailureRecordsAndWholeTreePaths(t *testing.T) {
	t.Parallel()
	gazelle := recordFixture(t, "gazelle")
	biome := recordFixture(t, "biome")
	textcheck := recordFixture(t, "textcheck")
	gazellePaths := []string{"packages/daemon/internal/launcher/BUILD.bazel", "packages/design/BUILD.bazel", "packages/dispatch/BUILD.bazel", "packages/envoy/internal/dispatch/api/BUILD.bazel", "packages/pi-legion/BUILD.bazel"}

	for _, tc := range []struct {
		name  string
		input recordedLegInput
		check func(*testing.T, recordedLeg, recordedTarget)
	}{
		{"gazelle_records", recordedLegInput{label: gazelleLabel, class: "sh_test", log: gazelle, marked: true}, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			if !slices.Equal(target.NamedPaths, gazellePaths) || len(target.Records) != 17 {
				t.Fatalf("got %d records and paths %q, want 17 records identifying their files and %q", len(target.Records), target.NamedPaths, gazellePaths)
			}
			var headers []string
			var name string
			for line := range strings.Lines(gazelle) {
				if fileHeader, ok := strings.CutPrefix(line, "--- "); ok {
					name, _, _ = strings.Cut(fileHeader, "\t")
				} else if strings.HasPrefix(line, "@@ ") {
					headers = append(headers, name+"\n"+line)
				}
			}
			assertRecordHeaders(t, target.Records, headers)
			newFile := "--- /dev/null\t1970-01-01 00:00:00 +0000\n+++ packages/new/BUILD.bazel\t1970-01-01 00:00:00 +0000\n@@ -0,0 +1 @@\n+new rule\n"
			newTarget := writeRecordedLeg(t, recordedLegInput{label: gazelleLabel, class: "sh_test", log: newFile, marked: true}).Targets[gazelleLabel]
			if !slices.Equal(newTarget.NamedPaths, []string{"packages/new/BUILD.bazel"}) ||
				!slices.Equal(newTarget.Records, []string{"packages/new/BUILD.bazel\n@@ -0,0 +1 @@\n+new rule"}) {
				t.Fatalf("new BUILD file lost its path or record: %+v", newTarget)
			}
		}},
		{"biome_records", recordedLegInput{label: biomeLabel, class: "sh_test", log: biome, marked: true}, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			var headers, paths []string
			for line := range strings.Lines(biome) {
				if line[0] == ' ' {
					continue
				}
				header, _, ok := strings.Cut(line, "━")
				header = strings.TrimSpace(header)
				if !ok || header == "check" {
					continue
				}
				headers = append(headers, header+"\n")
				file, _, _ := strings.Cut(strings.Fields(header)[0], ":")
				paths = append(paths, file)
			}
			slices.Sort(paths)
			paths = slices.Compact(paths)
			if len(headers) != 586 || len(paths) != 70 || !slices.Contains(paths, "scripts/e2e/lib/start-settings.test.ts") {
				t.Fatalf("fixture changed: %d diagnostic headers and %d files", len(headers), len(paths))
			}
			if !slices.Equal(target.NamedPaths, paths) {
				t.Fatalf("named paths %q, want %q", target.NamedPaths, paths)
			}
			assertRecordHeaders(t, target.Records, headers)
		}},
		{"go_test_records", recordedLegInput{label: textcheckLabel, class: "sh_test", log: textcheck}, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			if len(target.Records) != 1 || !strings.HasPrefix(target.Records[0], "TestEveryProgramFileIsWrittenUnderTheForkLock\n") || !strings.Contains(target.Records[0], "internal/launcher/testpg_disk_test.go:86") || strings.Contains(target.Records[0], "4.72s") {
				t.Fatalf("records %q, want only the failed case without its duration", target.Records)
			}
			noProgressInRecords(t, target.Records)
		}},
		{"same_count_unmarked", recordedLegInput{label: gazelleLabel, class: "sh_test", log: gazelle, marked: true}, func(t *testing.T, leg recordedLeg, target recordedTarget) {
			other := leg.Targets["//b:b_test"]
			if !slices.Equal(other.Inputs, target.Inputs) || other.WholeTree || len(other.NamedPaths) != 0 || !slices.Equal(other.Records, []string{"other test's failure"}) {
				t.Fatalf("identical inputs must not mark the other target or suppress its own record: %+v", other)
			}
		}},
		{"unplaced_line_no_records", recordedLegInput{label: gazelleLabel, class: "sh_test", log: "tool error\n" + gazelle, marked: true}, noRecords},
		{"records_normalized", recordedLegInput{label: gazelleLabel, class: "sh_test", log: gazelle, marked: true}, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			changed := strings.ReplaceAll(gazelle, "1970-01-01", "2026-12-23")
			changed = "exec ${PAGER:-/usr/bin/less} \"$0\" || exit 1\nExecuting tests from //:gazelle_test\n-----------------------------------------------------------------------------\n" + changed
			gazelleRecords := func(log string) []string {
				return writeRecordedLeg(t, recordedLegInput{label: gazelleLabel, class: "sh_test", log: log, marked: true}).Targets[gazelleLabel].Records
			}
			if len(target.Records) != 17 || !slices.Equal(target.Records, gazelleRecords(changed)) {
				t.Fatal("Gazelle dates or Bazel frame lines changed the records")
			}
			changed = strings.Replace(changed, `+        ":postgres_locale",`, `+        ":postgres_other",`, 1)
			got := gazelleRecords(changed)
			if len(got) != 17 || got[0] == target.Records[0] || !slices.Equal(got[1:], target.Records[1:]) {
				t.Fatal("changing one line in a Gazelle hunk must change that record alone")
			}
			biomeRecords := func(log string) []string {
				return writeRecordedLeg(t, recordedLegInput{label: biomeLabel, class: "sh_test", log: log, marked: true}).Targets[biomeLabel].Records
			}
			biomeA, biomeB := biomeRecords(biome), biomeRecords(strings.Replace(biome, "in 28s.", "in 7ms.", 1))
			if len(biomeA) != 586 || !slices.Equal(biomeA, biomeB) {
				t.Fatal("Biome's check duration changed the diagnostic records")
			}
			noProgressInRecords(t, biomeA)
			goRecords := func(log string) []string {
				return writeRecordedLeg(t, recordedLegInput{label: textcheckLabel, class: "go_test", log: log}).Targets[textcheckLabel].Records
			}
			goLog := func(user, root, duration string) string {
				return "=== RUN   TestFail\n    test.go:7: /home/" + user + "/.cache/bazel/_bazel_" + user + "/" + root + "/execroot/_main/source.go:7 and /home/" + user + "/work/legion/legion/tools/file.go:2\n--- FAIL: TestFail (" + duration + "s)\nFAIL\n"
			}
			a := goRecords(goLog("runner", "abc", "1.00"))
			b := goRecords(goLog("runner2", "xyz", "2.25") + "FAIL\tacme.example/pkg\t2.25s\n")
			want := []string{"TestFail\n    test.go:7: <execroot>/source.go:7 and <runner>/tools/file.go:2"}
			if !slices.Equal(a, want) || !slices.Equal(b, want) {
				t.Fatalf("normalized Go records %q and %q, want %q", a, b, want)
			}
			noProgressInRecords(t, a)
		}},
		{"cut_output_no_records", recordedLegInput{label: gazelleLabel, class: "sh_test", log: gazelle, marked: true, cut: true}, noRecords},
		{"missing_output_no_records", recordedLegInput{label: gazelleLabel, class: "sh_test", marked: true}, noRecords},
		{"own_defects_and_leg_list", recordedLegInput{label: gazelleLabel, class: "sh_test", log: gazelle, marked: true, defects: true}, func(t *testing.T, leg recordedLeg, target recordedTarget) {
			if !slices.Equal(target.Defects, []string{"external"}) || !slices.Equal(leg.Targets["//b:b_test"].Defects, []string{"no rule read"}) || leg.LegDefects == nil || len(*leg.LegDefects) != 3 || !strings.HasPrefix((*leg.LegDefects)[0], "//:unrun is INCOMPLETE") {
				t.Fatalf("wrong split between leg and target defects: leg %+v, Gazelle %q, other %q", leg.LegDefects, target.Defects, leg.Targets["//b:b_test"].Defects)
			}
			const want = `//:unrun is INCOMPLETE, complete false: no result; //:unrun has the status "", none of FAILED, FAILED_TO_BUILD, FLAKY, REMOTE_FAILURE, TIMEOUT; ` +
				"//:unrun is left out, as it did not fail; no rule of //b:b_test was read, so whether it can read a state no input shows is unknown; " +
				"//:gazelle_test can read a state no input shows (external)"
			if leg.Complete || leg.Reason != want {
				t.Errorf("defects leg: complete %t, reason %q; want incomplete, reason %q", leg.Complete, leg.Reason, want)
			}
		}},
		{"complete_unchanged", recordedLegInput{label: gazelleLabel, class: "sh_test", log: gazelle, marked: true}, func(t *testing.T, leg recordedLeg, _ recordedTarget) {
			if !leg.Complete || leg.Reason != "" || leg.LegDefects == nil || len(*leg.LegDefects) != 0 || !slices.Equal(leg.Options, []string{"--cpu=k8", "--test_env=X=y"}) {
				t.Fatalf("leg complete=%t reason=%q defects=%v options=%q", leg.Complete, leg.Reason, leg.LegDefects, leg.Options)
			}
			w := newLegWorkspace(t)
			rewrite(t, w.in.rules, `"stringListValue":[]`, `"stringListValue":["external"]`)
			without := getRecordedLeg(t, w, "--tree", filepath.Join(w.dir, "unreadable-tree.txt"))
			got := without.Targets["//a:a_test"]
			if without.Complete || without.Reason != "//a:a_test can read a state no input shows (external)" || len(without.Targets) != 1 ||
				got.WholeTree || len(got.Records) != 0 || len(got.NamedPaths) != 0 {
				t.Errorf("unreadable tree and no outputs must preserve the original incomplete evidence: %+v", without)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leg := writeRecordedLeg(t, tc.input)
			target := leg.Targets[tc.input.label]
			if target.WholeTree != tc.input.marked || (!tc.input.marked && len(target.NamedPaths) != 0) {
				t.Fatalf("whole_tree=%t named_paths=%q; want mark %t", target.WholeTree, target.NamedPaths, tc.input.marked)
			}
			tc.check(t, leg, target)
		})
	}
	t.Run("leg_handoff", func(t *testing.T) {
		w := newLegWorkspace(t)
		checkout, err := filepath.EvalSymlinks(w.in.workspace)
		if err != nil {
			t.Fatal(err)
		}
		scriptGit(t, checkout, "commit", "-q", "-m", "recorded leg")
		base := scriptGit(t, checkout, "rev-parse", "HEAD")
		temp := t.TempDir()
		const otherLog = "the b_test assertion failed\nexpected 4, got 3\n"
		for name, text := range map[string]string{
			"leg/ordinary/verdict.json": `{"outcome":"FAIL","complete":true,"reasons":[],"deleted_packages":[],"targets":[
{"label":"` + scriptOtherTarget + `","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"],"status":"FAILED"},
{"label":"` + gazelleLabel + `","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"],"status":"FAILED"}]}`,
			"leg/ordinary/oom-kills.json":          `{"vmstat":{"before":0,"after":0},"cgroup":{"before":0,"after":0},"control":"not_run (exit 127)"}`,
			"ci-targets/ci-executed.json":          `{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":[]}`,
			"bazel-testlogs/b/b_test/test.log":     otherLog,
			"bazel-testlogs/gazelle_test/test.log": gazelle,
			"leg/ordinary/job.log":                 "Current runner version: '2.338.2'\n" + gazelle + otherLog + "Cleaning up orphan processes\n",
		} {
			scriptWrite(t, filepath.Join(temp, name), text)
		}
		file, _ := runLegFailedTargets(t, checkout, temp, base)
		leg := decodeRecordedLeg(t, file)
		if !leg.Complete || leg.Reason != "" || leg.LegDefects == nil || len(*leg.LegDefects) != 0 || len(leg.Targets) != 2 {
			t.Fatalf("want a complete recorded leg with two failed targets, got %+v", leg)
		}
		target, ok := leg.Targets[gazelleLabel]
		if !ok {
			t.Fatalf("the handoff lost %s: %+v", gazelleLabel, leg.Targets)
		}
		if !target.WholeTree || !slices.Equal(target.NamedPaths, gazellePaths) || len(target.Records) != 17 {
			t.Errorf("Gazelle handoff: whole_tree=%t, %d records, named_paths=%q; want true, 17 records, %q", target.WholeTree, len(target.Records), target.NamedPaths, gazellePaths)
		}
		other, ok := leg.Targets[scriptOtherTarget]
		if !ok || other.WholeTree || len(other.NamedPaths) != 0 || !slices.Equal(other.Records, []string{strings.TrimSuffix(otherLog, "\n")}) {
			t.Errorf("the unmarked target lost its own output or received another target's: %+v", other)
		}
	})
}

func TestFailedTargetRecordsRejectIncompleteFraming(t *testing.T) {
	t.Parallel()
	const gazelle = "==================== Test output for //:gazelle_test:\n" +
		"--- BUILD.bazel\n+++ BUILD.bazel\n@@ -1 +1 @@\n-old\n+new\n"
	const biomeFirst = "a.ts:1:1 lint/suspicious/noDoubleEquals ━━━━━\n\n  ! First diagnostic.\n\n"
	const biomeNext = "b.ts:1:1 lint/suspicious/noDoubleEquals ━━━━━\n\n"
	const summary = "Checked 2 files in 7ms. No fixes applied.\nFound 2 warnings.\n"
	const goFailure = "=== RUN   TestFail\n    test.go:7: wrong result\n--- FAIL: TestFail (0.01s)\nFAIL\n"
	for _, tt := range []struct{ name, label, class, log string }{
		{"unclosed_bazel_console_frame", gazelleLabel, "sh_test", gazelle},
		{"biome_missing_diagnostic_body", biomeLabel, "sh_test", summary + biomeFirst + biomeNext},
		{"biome_unrecognized_diagnostic_body", biomeLabel, "sh_test", summary + biomeFirst + biomeNext + "  command failed unexpectedly\n"},
		{"biome_unrecognized_after_message", biomeLabel, "sh_test", summary + biomeFirst + biomeNext + "  ! Second diagnostic.\n  command failed unexpectedly\n"},
		{"biome_missing_diagnostic", biomeLabel, "sh_test", summary + biomeFirst},
		{"biome_absolute_diagnostic", biomeLabel, "sh_test", "Checked 1 file in 7ms. No fixes applied.\nFound 1 warning.\n" + strings.Replace(biomeFirst, "a.ts:", "/tmp/execroot/_main/a.ts:", 1)},
		{"go_invalid_summary", textcheckLabel, "go_test", goFailure + "FAIL\tinfrastructure error\n"},
		{"go_duplicate_summary", textcheckLabel, "go_test", goFailure + "FAIL\tacme.example/pkg\t0.01s\nFAIL\tacme.example/pkg\t0.01s\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			leg := writeRecordedLeg(t, recordedLegInput{label: tt.label, class: tt.class, log: tt.log, marked: true})
			noRecords(t, leg, leg.Targets[tt.label])
		})
	}
}

func TestFailureRecordsKeepEachExecrootPathSuffix(t *testing.T) {
	t.Parallel()
	records := func(paths string) []string {
		log := "=== RUN   TestFail\n    test.go:7: PATH=" + paths + "\n--- FAIL: TestFail (0.01s)\nFAIL\n"
		return writeRecordedLeg(t, recordedLegInput{label: textcheckLabel, class: "go_test", log: log}).Targets[textcheckLabel].Records
	}
	first := records("/a/execroot/_main/pkg/alpha:/b/execroot/_main/bin")
	same := records("/c/execroot/_main/pkg/alpha:/d/execroot/_main/bin")
	newFailure := records("/c/execroot/_main/pkg/beta:/d/execroot/_main/bin")
	if len(first) != 1 || !slices.Equal(first, same) || len(newFailure) != 1 || slices.Equal(first, newFailure) {
		t.Fatalf("execroot normalization lost a path suffix: first %q, same %q, new %q", first, same, newFailure)
	}
}

func TestFailureRecordsPreserveFallbackText(t *testing.T) {
	t.Parallel()
	const label = "//a:ordinary_test"
	withIndent := writeRecordedLeg(t, recordedLegInput{label: label, class: "sh_test", log: "  mismatch \n"}).Targets[label].Records
	plain := writeRecordedLeg(t, recordedLegInput{label: label, class: "sh_test", log: "mismatch\n"}).Targets[label].Records
	if !slices.Equal(withIndent, []string{"  mismatch "}) || !slices.Equal(plain, []string{"mismatch"}) {
		t.Fatalf("whole log changed: got %q and %q", withIndent, plain)
	}
}

func TestFailureRecordsPreserveBazelConsoleBody(t *testing.T) {
	t.Parallel()
	const label = "//a:ordinary_test"
	const omission = "Test log too large (123 > 100), skipping...\n"
	console := func(body string) string {
		return "==================== Test output for " + label + ":\n" + body + strings.Repeat("=", 80) + "\n"
	}
	records := func(log string) []string {
		return writeRecordedLeg(t, recordedLegInput{label: label, class: "sh_test", log: log}).Targets[label].Records
	}
	t.Run("omission_is_not_test_output", func(t *testing.T) {
		if got := records(console(omission)); len(got) != 0 {
			t.Errorf("Bazel's omission notice became failure evidence: %q", got)
		}
		if got := records(omission); !slices.Equal(got, []string{strings.TrimSuffix(omission, "\n")}) {
			t.Errorf("unframed test text was not retained: %q", got)
		}
	})
	t.Run("extra_blank_line_is_test_output", func(t *testing.T) {
		raw := records("mismatch\n\n")
		framed := records(console("mismatch\n\n"))
		short := records(console("mismatch\n"))
		if !slices.Equal(raw, []string{"mismatch\n"}) || !slices.Equal(raw, framed) || !slices.Equal(short, []string{"mismatch"}) {
			t.Fatalf("body changed between raw %q, framed %q, and shorter framed %q", raw, framed, short)
		}
	})
}

func assertRecordHeaders(t *testing.T, records, headers []string) {
	t.Helper()
	if len(records) != len(headers) {
		t.Fatalf("got %d records, want %d", len(records), len(headers))
	}
	for i, header := range headers {
		if !strings.HasPrefix(records[i], header) {
			t.Fatalf("record %d starts %q, want header %q", i+1, records[i], header)
		}
	}
}

func noRecords(t *testing.T, _ recordedLeg, target recordedTarget) {
	t.Helper()
	if len(target.Records)+len(target.NamedPaths) != 0 {
		t.Fatalf("incomplete output gave records %q or paths %q", target.Records, target.NamedPaths)
	}
}

func noProgressInRecords(t *testing.T, records []string) {
	t.Helper()
	for _, record := range records {
		for line := range strings.Lines(record) {
			if strings.ContainsAny(line, "\x16\x0f\x0e") || strings.HasPrefix(line, "=== ") || strings.HasPrefix(line, "Checked ") || strings.HasPrefix(line, "Found ") {
				t.Fatalf("record retains a progress line or marker: %q", line)
			}
		}
	}
}
