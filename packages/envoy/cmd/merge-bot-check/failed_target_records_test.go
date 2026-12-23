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

func writeRecordedLeg(t *testing.T, label, class, log string, marked, cut, defects bool) recordedLeg {
	t.Helper()
	w := newLegWorkspace(t)
	write := func(name, data string) { scriptWrite(t, name, data) }
	rewrite(t, w.in.verdict, "//a:a_test", label)
	rewrite(t, w.in.verdict, `"deleted_packages":`, `"options":["--cpu=k8","--test_env=X=y"],"deleted_packages":`)
	rewrite(t, filepath.Join(w.in.inputs, "1.txt"), "//a:a_test\n", label+"\n")
	rewrite(t, w.in.rules, "//a:a_test", label)
	rewrite(t, w.in.rules, "sh_test", class)
	if defects {
		rewrite(t, w.in.rules, `"stringListValue":[]`, `"stringListValue":["external"]`)
		rewrite(t, w.in.verdict, `"targets":[`, `"targets":[{"label":"//:unrun","outcome":"INCOMPLETE","complete":false,"reasons":["no result"]},`)
	}
	// A second target reads the exact same inputs, but is not in the tree query.
	rewrite(t, w.in.verdict, `{"label":"//b:b_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"}`, `{"label":"//b:b_test","outcome":"FAIL","complete":true,"status":"FAILED"}`)
	write(filepath.Join(w.in.inputs, "2.txt"), "//b:b_test\n//a:BUILD.bazel\n//a:a_test.sh\n//a:link.txt\n//a:data\n")
	if !defects {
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
	write(filepath.Join(outputs, "1.label"), label+"\n")
	if log != "" {
		write(filepath.Join(outputs, "1.log"), log)
	}
	if cut {
		write(filepath.Join(outputs, "1.cut"), "")
	}
	write(filepath.Join(outputs, "2.label"), "//b:b_test\n")
	write(filepath.Join(outputs, "2.log"), "other test's failure\n")
	tree := filepath.Join(w.dir, "tree.txt")
	treeLabels := ""
	if marked {
		treeLabels = label + "\n"
	}
	write(tree, treeLabels)
	out := filepath.Join(w.dir, "failed-targets.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"failed-targets", "--verdict", w.in.verdict, "--inputs", w.in.inputs,
		"--tools", w.in.tools, "--executed", w.in.executed, "--rules", w.in.rules, "--workspace", w.in.workspace,
		"--outputs", outputs, "--tree", tree, "--out", out}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("failed-targets exit %d, want 0: %s%s", code, &stdout, &stderr)
	}
	var got struct {
		recordedLeg
		Targets []struct {
			Label string `json:"label"`
			recordedTarget
		} `json:"targets"`
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	got.recordedLeg.Targets = make(map[string]recordedTarget)
	for _, target := range got.Targets {
		got.recordedLeg.Targets[target.Label] = target.recordedTarget
	}
	if len(got.Targets) != 2 || len(got.recordedLeg.Targets) != 2 {
		t.Fatalf("want two failed targets: %s", b)
	}
	return got.recordedLeg
}

func TestFailedTargetsRecordsFailureRecordsAndWholeTreePaths(t *testing.T) {
	t.Parallel()
	gazelle := recordFixture(t, "gazelle")
	biome := recordFixture(t, "biome")
	textcheck := recordFixture(t, "textcheck")
	for _, tc := range []struct {
		name, label, class, log string
		marked, cut, defects    bool
		check                   func(*testing.T, recordedLeg, recordedTarget)
	}{
		{"gazelle_records", gazelleLabel, "sh_test", gazelle, true, false, false, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			want := []string{"packages/daemon/internal/launcher/BUILD.bazel", "packages/design/BUILD.bazel", "packages/dispatch/BUILD.bazel", "packages/envoy/internal/dispatch/api/BUILD.bazel", "packages/pi-legion/BUILD.bazel"}
			if !slices.Equal(target.NamedPaths, want) || len(target.Records) != 17 || !strings.Contains(target.Records[0], want[0]) {
				t.Fatalf("got %d records and paths %q, want 17 records identifying their files and %q", len(target.Records), target.NamedPaths, want)
			}
		}},
		{"biome_records", biomeLabel, "sh_test", biome, true, false, false, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			first := "packages/cipher-client/src/__tests__/renewal-cycle.test.ts"
			if len(target.Records) != 586 || !strings.Contains(target.Records[0], first) || !slices.Contains(target.NamedPaths, first) || slices.Contains(target.NamedPaths, "check") {
				t.Fatalf("got %d records and paths %q, want 586 diagnostic records and their paths", len(target.Records), target.NamedPaths)
			}
		}},
		{"go_test_records", textcheckLabel, "go_test", textcheck, false, false, false, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			if len(target.Records) != 1 || !strings.Contains(target.Records[0], "TestEveryProgramFileIsWrittenUnderTheForkLock") || !strings.Contains(target.Records[0], "internal/launcher/testpg_disk_test.go:86") || strings.Contains(target.Records[0], "4.72s") {
				t.Fatalf("records %q, want only the failed case without its duration", target.Records)
			}
		}},
		{"same_count_unmarked", gazelleLabel, "sh_test", gazelle, true, false, false, func(t *testing.T, leg recordedLeg, target recordedTarget) {
			other := leg.Targets["//b:b_test"]
			if !slices.Equal(other.Inputs, target.Inputs) || other.WholeTree || len(other.NamedPaths) != 0 || !slices.Equal(other.Records, []string{"other test's failure"}) {
				t.Fatalf("identical inputs must not mark the other target or suppress its own record: %+v", other)
			}
		}},
		{"unplaced_line_no_records", gazelleLabel, "sh_test", "tool error\n" + gazelle, true, false, false, noRecords},
		{"records_normalized", gazelleLabel, "sh_test", gazelle, true, false, false, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			changed := strings.ReplaceAll(gazelle, "1970-01-01", "2026-12-23")
			changed = "exec ${PAGER:-/usr/bin/less} \"$0\" || exit 1\nExecuting tests from //:gazelle_test\n-----------------------------------------------------------------------------\n" + changed
			gazelleRecords := func(log string) []string {
				return writeRecordedLeg(t, gazelleLabel, "sh_test", log, true, false, false).Targets[gazelleLabel].Records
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
				return writeRecordedLeg(t, biomeLabel, "sh_test", log, true, false, false).Targets[biomeLabel].Records
			}
			biomeA, biomeB := biomeRecords(biome), biomeRecords(strings.Replace(biome, "in 28s.", "in 7ms.", 1))
			if len(biomeA) != 586 || !slices.Equal(biomeA, biomeB) {
				t.Fatal("Biome's check duration changed the diagnostic records")
			}
			goRecords := func(log string) []string {
				return writeRecordedLeg(t, textcheckLabel, "go_test", log, false, false, false).Targets[textcheckLabel].Records
			}
			goLog := func(user, root, duration string) string {
				return "=== RUN   TestFail\n    test.go:7: /home/" + user + "/.cache/bazel/_bazel_" + user + "/" + root + "/execroot/_main/source.go:7\n--- FAIL: TestFail (" + duration + "s)\nFAIL\n"
			}
			a, b := goRecords(goLog("runner", "abc", "1.00")), goRecords(goLog("runner2", "xyz", "2.25"))
			if len(a) != 1 || !slices.Equal(a, b) || !strings.Contains(a[0], "source.go:7") {
				t.Fatalf("runner paths or durations changed recurrence evidence: %q versus %q", a, b)
			}
		}},
		{"cut_output_no_records", gazelleLabel, "sh_test", gazelle, true, true, false, noRecords},
		{"missing_output_no_records", gazelleLabel, "sh_test", "", true, false, false, noRecords},
		{"own_defects_and_leg_list", gazelleLabel, "sh_test", gazelle, true, false, true, func(t *testing.T, leg recordedLeg, target recordedTarget) {
			if !slices.Equal(target.Defects, []string{"external"}) || !slices.Equal(leg.Targets["//b:b_test"].Defects, []string{"no rule read"}) || leg.LegDefects == nil || len(*leg.LegDefects) != 3 || !strings.HasPrefix((*leg.LegDefects)[0], "//:unrun is INCOMPLETE") {
				t.Fatalf("wrong split between leg and target defects: leg %+v, Gazelle %q, other %q", leg.LegDefects, target.Defects, leg.Targets["//b:b_test"].Defects)
			}
		}},
		{"complete_unchanged", gazelleLabel, "sh_test", gazelle, true, false, false, func(t *testing.T, leg recordedLeg, _ recordedTarget) {
			if !leg.Complete || leg.Reason != "" || leg.LegDefects == nil || len(*leg.LegDefects) != 0 || !slices.Equal(leg.Options, []string{"--cpu=k8", "--test_env=X=y"}) {
				t.Fatalf("leg complete=%t reason=%q defects=%v options=%q", leg.Complete, leg.Reason, leg.LegDefects, leg.Options)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leg := writeRecordedLeg(t, tc.label, tc.class, tc.log, tc.marked, tc.cut, tc.defects)
			target := leg.Targets[tc.label]
			if target.WholeTree != tc.marked || (!tc.marked && len(target.NamedPaths) != 0) {
				t.Fatalf("whole_tree=%t named_paths=%q; want mark %t", target.WholeTree, target.NamedPaths, tc.marked)
			}
			tc.check(t, leg, target)
		})
	}
}

func noRecords(t *testing.T, _ recordedLeg, target recordedTarget) {
	t.Helper()
	if len(target.Records)+len(target.NamedPaths) != 0 {
		t.Fatalf("incomplete output gave records %q or paths %q", target.Records, target.NamedPaths)
	}
}
