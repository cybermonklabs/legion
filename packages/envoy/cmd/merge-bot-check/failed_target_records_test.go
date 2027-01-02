package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/partcommandtest"
)

const (
	gazelleLabel   = "//:gazelle_test"
	biomeLabel     = "//.github/scripts:check_biome_tree"
	biomeLiveLabel = "//scripts/conflicts:lint"
	textcheckLabel = "//packages/daemon/internal/textcheck:textcheck_test"
	biomeTag       = "biome-output"
)

var biomeTags = []string{biomeTag}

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
	tags                 []string
	marked, cut, defects bool
}

func writeRecordedLeg(t *testing.T, in recordedLegInput) recordedLeg {
	t.Helper()
	w := newLegWorkspace(t)
	write := func(name, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rewrite(t, w.in.verdict, "//a:a_test", in.label)
	rewrite(t, w.in.verdict, `"deleted_packages":`, `"options":["--cpu=k8","--test_env=X=y"],"deleted_packages":`)
	pkg, _, _ := strings.Cut(strings.TrimPrefix(in.label, "//"), ":")
	write(filepath.Join(w.in.workspace, pkg, "BUILD.bazel"), "")
	builds := "//" + pkg + ":BUILD.bazel\n//b:BUILD.bazel\n"
	rewrite(t, filepath.Join(w.in.inputs, "1.txt"), "//a:a_test\n", in.label+"\n"+builds)
	rewrite(t, w.in.rules, "//a:a_test", in.label)
	rewrite(t, w.in.rules, "sh_test", in.class)
	tags := slices.Clone(in.tags)
	if in.defects {
		tags = append(tags, "external")
		rewrite(t, w.in.verdict, `"targets":[`, `"targets":[{"label":"//:unrun","outcome":"INCOMPLETE","complete":false,"reasons":["no result"]},`)
	}
	if len(tags) > 0 {
		list, err := json.Marshal(tags)
		if err != nil {
			t.Fatal(err)
		}
		rewrite(t, w.in.rules, `"stringListValue":[]`, `"stringListValue":`+string(list))
	}
	rewrite(t, w.in.verdict, `{"label":"//b:b_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"}`, `{"label":"//b:b_test","outcome":"FAIL","complete":true,"status":"FAILED"}`)
	write(filepath.Join(w.in.inputs, "2.txt"), "//b:b_test\n"+builds+"//a:BUILD.bazel\n//a:a_test.sh\n//a:link.txt\n//a:data\n")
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

func decodeRecordedLeg(t *testing.T, b []byte) recordedLeg {
	t.Helper()
	var got struct {
		recordedLeg
		Targets []struct {
			Label string `json:"label"`
			recordedTarget
		} `json:"targets"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	got.recordedLeg.Targets = make(map[string]recordedTarget)
	for _, target := range got.Targets {
		got.recordedLeg.Targets[target.Label] = target.recordedTarget
	}
	if len(got.Targets) != len(got.recordedLeg.Targets) {
		t.Fatalf("repeated failed target: %s", b)
	}
	return got.recordedLeg
}

func runRecordedPart(t *testing.T, gazelleLog, otherLog string) recordedLeg {
	t.Helper()
	fixture := partcommandtest.Prepare(t, "../..")
	tmp, uploads, logs := t.TempDir(), t.TempDir(), t.TempDir()
	gazelleName := filepath.Join("gazelle_test", "test.log")
	partcommandtest.Write(t, logs, gazelleName, gazelleLog)
	partcommandtest.Write(t, logs, filepath.Join("pkg", "other_test", "test.log"), otherLog)
	attempts := fmt.Sprintf(`[{"run":1,"shard":1,"attempt":1,"status":"FAILED","uri":%q}]`, "file://"+filepath.Join(logs, gazelleName))
	settings := mergebot.BuildSettings{Bucket: "bucket", Prefix: "out/legion/", BazelOptions: []string{"--test_output=errors"},
		WriterPin: map[string]mergebot.WriterPin{mergebot.BuildArchNative: {URL: partcommandtest.WriterURL, SHA256: fixture.Digest}}}
	command := settings.PartCommand("mbb-1-part", mergebot.BuildArchNative, 1, 1, fixture.Commit, strings.Repeat("b", 40))
	cmd := exec.CommandContext(t.Context(), "bash", "-c", command)
	cmd.Dir = fixture.Checkout
	cmd.Env = append(partcommandtest.GitEnv(), "PATH="+fixture.Bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+tmp, "FAKE_UPLOADS="+uploads,
		"SPECIMEN_LOGS="+logs, "SPECIMEN_ARCHIVE="+fixture.Archive, "SPECIMEN_EMPTY_INPUTS=false", "SPECIMEN_OTHER=true",
		"SPECIMEN_ATTEMPTS="+attempts, "SPECIMEN_FAILURE=null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the part command: %v\n%s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(uploads, mergebot.BuildFailedObject))
	if err != nil {
		t.Fatalf("the part command uploaded no failed-target file: %v", err)
	}
	return decodeRecordedLeg(t, b)
}

func TestFailedTargetsRecordsFailureRecordsAndWholeTreePaths(t *testing.T) {
	t.Parallel()
	gazelle := recordFixture(t, "gazelle")
	biome := recordFixture(t, "biome")
	biomeLive := recordFixture(t, "biome-live")
	biomeSpaced := recordFixture(t, "biome-spaced")
	textcheck := recordFixture(t, "textcheck")
	for _, tc := range []struct {
		name  string
		input recordedLegInput
		check func(*testing.T, recordedLeg, recordedTarget)
	}{
		{"gazelle_records", recordedLegInput{label: gazelleLabel, class: "sh_test", log: gazelle, marked: true}, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			want := []string{"packages/daemon/internal/launcher/BUILD.bazel", "packages/design/BUILD.bazel", "packages/dispatch/BUILD.bazel", "packages/envoy/internal/dispatch/api/BUILD.bazel", "packages/pi-legion/BUILD.bazel"}
			if !slices.Equal(target.NamedPaths, want) || len(target.Records) != 17 {
				t.Fatalf("got %d records and paths %q, want 17 records identifying their files and %q", len(target.Records), target.NamedPaths, want)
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
		{"biome_records", recordedLegInput{label: biomeLabel, class: "sh_test", log: biome, tags: biomeTags, marked: true}, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			if len(target.Records) != 586 || len(target.NamedPaths) != 70 || !slices.Contains(target.NamedPaths, "knip.jsonc") ||
				!slices.Contains(target.NamedPaths, "scripts/e2e/lib/start-settings.test.ts") {
				t.Fatalf("got %d records and %d paths %q, want 586 diagnostics of 70 files", len(target.Records), len(target.NamedPaths), target.NamedPaths)
			}
			var headers []string
			for line := range strings.Lines(biome) {
				line = strings.TrimSuffix(line, "\n")
				if head := strings.TrimRight(line, "━ "); strings.HasSuffix(line, "━") && strings.Contains(head, " ") && !strings.HasPrefix(head, " ") {
					headers = append(headers, head+"\n")
				}
			}
			assertRecordHeaders(t, target.Records, headers)
			named := make(map[string]bool)
			for _, record := range target.Records {
				file, _, _ := strings.Cut(record, " ")
				file, _, _ = strings.Cut(file, ":")
				named[file] = true
				if strings.Contains(record, "━") || strings.Contains(record, "Checked 8743 files") || strings.HasSuffix(record, "\n") {
					t.Fatalf("record keeps Biome's frame: %q", record)
				}
			}
			for _, path := range target.NamedPaths {
				if !named[path] {
					t.Fatalf("named path %q has no diagnostic", path)
				}
			}
			if len(named) != len(target.NamedPaths) {
				t.Fatalf("diagnostics name %d files, paths %d", len(named), len(target.NamedPaths))
			}
			const first = "packages/cipher-client/src/__tests__/renewal-cycle.test.ts:152:17 lint/complexity/useLiteralKeys  FIXABLE\n\n" +
				"  i The computed expression can be simplified without the use of a string literal.\n"
			if !strings.HasPrefix(target.Records[0], first) || !strings.HasSuffix(target.Records[0], "    154 154 │     };") {
				t.Fatalf("first diagnostic %q", target.Records[0])
			}
			const toolLine = "  tool error: runner waited 28s at /tmp/worker-7/result\n"
			const firstNote = "  i The computed expression can be simplified without the use of a string literal.\n"
			const checkNote = "  × Some errors were emitted while running checks.\n"
			for name, log := range map[string]string{
				"a diagnostic left out":                      strings.Replace(biome, "Found 207 infos.", "Found 208 infos.", 1),
				"a tool error":                               strings.Replace(biome, biomeLabel+":\n", biomeLabel+":\ninternal error\n", 1),
				"an indented tool line in a diagnostic":      strings.Replace(biome, firstNote, firstNote+toolLine, 1),
				"an indented tool line after the checks":     strings.Replace(biome, checkNote, checkNote+toolLine, 1),
				"a more indented tool line after the checks": strings.Replace(biome, checkNote, checkNote+"  "+toolLine, 1),
				"a note of another failure after the checks": strings.Replace(biome, checkNote, checkNote+"  i These paths were provided but ignored:\n", 1),
			} {
				if log == biome {
					t.Fatalf("%s: the fixture has no line to change", name)
				}
				if got := writeRecordedLeg(t, recordedLegInput{label: biomeLabel, class: "sh_test", log: log, tags: biomeTags, marked: true}).Targets[biomeLabel]; len(got.Records)+len(got.NamedPaths) != 0 {
					t.Errorf("%s gave %d records and paths %q", name, len(got.Records), got.NamedPaths)
				}
			}
			spaced := strings.Replace(biome, "\nknip.jsonc format ", "\ndocs/my notes.json format ", 1)
			got := writeRecordedLeg(t, recordedLegInput{label: biomeLabel, class: "sh_test", log: spaced, tags: biomeTags, marked: true}).Targets[biomeLabel]
			if spaced == biome || len(got.Records) != 586 || len(got.NamedPaths) != 70 ||
				!slices.Contains(got.NamedPaths, "docs/my notes.json") || slices.Contains(got.NamedPaths, "knip.jsonc") {
				t.Fatalf("a path with a space: got %d records and %d paths %q, want 586 diagnostics of 70 files with docs/my notes.json", len(got.Records), len(got.NamedPaths), got.NamedPaths)
			}
		}},
		{"biome_live_target_records", recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: biomeLive, tags: biomeTags}, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			assertRecordHeaders(t, target.Records, []string{"scripts/conflicts/probe.ts:1:26 lint/suspicious/noExplicitAny\n", "scripts/conflicts/probe.ts format\n"})
			if len(target.NamedPaths) != 0 || strings.Contains(strings.Join(target.Records, "\n"), "Executing tests from") {
				t.Fatalf("a target that reads no whole tree: got paths %q and records %q, want no paths and no frame", target.NamedPaths, target.Records)
			}
			marked := writeRecordedLeg(t, recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: biomeLive, tags: biomeTags, marked: true}).Targets[biomeLiveLabel]
			if !slices.Equal(marked.Records, target.Records) || !slices.Equal(marked.NamedPaths, []string{"scripts/conflicts/probe.ts"}) {
				t.Fatalf("marked: got records %q and paths %q, want the same records and scripts/conflicts/probe.ts", marked.Records, marked.NamedPaths)
			}
		}},
		{"biome_spaced_path_records", recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: biomeSpaced, tags: biomeTags, marked: true}, func(t *testing.T, _ recordedLeg, target recordedTarget) {
			assertRecordHeaders(t, target.Records, []string{"scripts/conflicts/probe.ts:1:26 lint/suspicious/noExplicitAny\n", "scripts/conflicts/probe file.ts format\n", "scripts/conflicts/probe.ts format\n"})
			if want := []string{"scripts/conflicts/probe file.ts", "scripts/conflicts/probe.ts"}; !slices.Equal(target.NamedPaths, want) {
				t.Fatalf("got paths %q, want %q", target.NamedPaths, want)
			}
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
		{"leg_handoff", recordedLegInput{label: gazelleLabel, class: "sh_test", log: gazelle, marked: true}, func(t *testing.T, leg recordedLeg, own recordedTarget) {
			part := runRecordedPart(t, gazelle, "other test's failure\n")
			got, other := part.Targets[gazelleLabel], part.Targets[partcommandtest.OtherLabel]
			if len(part.Targets) != 2 || !got.WholeTree || other.WholeTree {
				t.Fatalf("part targets %+v; want %s on //:tree and %s not", part.Targets, gazelleLabel, partcommandtest.OtherLabel)
			}
			if len(own.Records) == 0 || !slices.Equal(got.Records, own.Records) || !slices.Equal(got.NamedPaths, own.NamedPaths) {
				t.Fatalf("part gave %s %d records and paths %q; want its own log's %d records and paths %q",
					gazelleLabel, len(got.Records), got.NamedPaths, len(own.Records), own.NamedPaths)
			}
			if want := leg.Targets["//b:b_test"].Records; len(want) != 1 || !slices.Equal(other.Records, want) || len(other.NamedPaths) != 0 {
				t.Fatalf("part gave %s records %q and paths %q; want its own log's records %q", partcommandtest.OtherLabel, other.Records, other.NamedPaths, want)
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
}

func TestBiomeRecordsFollowTheDeclaredTag(t *testing.T) {
	t.Parallel()
	advice := recordFixture(t, "biome-advice")
	summaryFirst := recordFixture(t, "biome-summary-first")
	interleaved := recordFixture(t, "biome-interleaved")
	config := recordFixture(t, "biome-config")
	truncated := recordFixture(t, "biome-truncated")
	elided := recordFixture(t, "biome-elided")
	const dispatchLint = "//scripts/dispatch:lint"
	for _, tc := range []struct {
		name  string
		input recordedLegInput
		check func(*testing.T, recordedTarget)
	}{
		{"advice_lines_records", recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: advice, tags: biomeTags, marked: true}, func(t *testing.T, target recordedTarget) {
			assertRecordHeaders(t, target.Records, []string{
				"scripts/conflicts/probe.tsx:2:10 lint/a11y/useAriaPropsSupportedByRole\n",
				"scripts/conflicts/probe.tsx:2:10 lint/a11y/useValidAriaRole  FIXABLE\n",
				"scripts/conflicts/probe.tsx:2:30 lint/a11y/useValidAriaValues\n",
			})
			if !strings.Contains(target.Records[1], "  i Unsafe fix: Remove the invalid role attribute.\n     Check the list of all valid role attributes.\n") ||
				!strings.HasSuffix(target.Records[2], "\n  - false\n  - true\n  - mixed") {
				t.Fatalf("records lost an advice line: %q", target.Records)
			}
			if !slices.Equal(target.NamedPaths, []string{"scripts/conflicts/probe.tsx"}) {
				t.Fatalf("got paths %q, want scripts/conflicts/probe.tsx", target.NamedPaths)
			}
		}},
		{"truncated_diagnostic_records", recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: truncated, tags: biomeTags, marked: true}, func(t *testing.T, target recordedTarget) {
			assertRecordHeaders(t, target.Records, []string{"scripts/conflicts/probe-wide.ts format\n"})
			if !strings.HasSuffix(target.Records[0], "\n  94 more lines truncated") {
				t.Fatalf("the record lost Biome's truncation line: %q", target.Records[0])
			}
		}},
		{"elided_frame_records", recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: elided, tags: biomeTags, marked: true}, func(t *testing.T, target recordedTarget) {
			assertRecordHeaders(t, target.Records, []string{"scripts/conflicts/probe-unreach.ts:3:3 lint/correctness/noUnreachable\n"})
			if !strings.Contains(target.Records[0], "\n   > 4 │   n = n + 2;\n        ...\n  > 26 │   n = n + 24;\n") {
				t.Fatalf("the record lost Biome's elided frame line: %q", target.Records[0])
			}
		}},
		{"summary_first_records", recordedLegInput{label: dispatchLint, class: "sh_test", log: summaryFirst, tags: biomeTags, marked: true}, func(t *testing.T, target recordedTarget) {
			assertRecordHeaders(t, target.Records, []string{"scripts/dispatch/probe.ts:1:26 lint/suspicious/noExplicitAny\n", "scripts/dispatch/probe.ts format\n"})
			if !slices.Equal(target.NamedPaths, []string{"scripts/dispatch/probe.ts"}) {
				t.Fatalf("got paths %q, want scripts/dispatch/probe.ts", target.NamedPaths)
			}
			const summary = "Checked 36 files in 345ms. No fixes applied.\nFound 1 error.\nFound 1 warning.\n"
			last := strings.Replace(strings.Replace(summaryFirst, summary, "", 1), "\ncheck ━", "\n"+summary+"check ━", 1)
			got := writeRecordedLeg(t, recordedLegInput{label: dispatchLint, class: "sh_test", log: last, tags: biomeTags, marked: true}).Targets[dispatchLint]
			if !strings.HasPrefix(summaryFirst, summary) || strings.HasPrefix(last, "Checked") || !strings.Contains(last, "\n"+summary+"check ━") || !slices.Equal(got.Records, target.Records) {
				t.Fatalf("the summary after the diagnostics gave records %q, want %q", got.Records, target.Records)
			}
		}},
		{"interleaved_streams_no_records", recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: interleaved, tags: biomeTags, marked: true}, func(t *testing.T, target recordedTarget) {
			noRecords(t, recordedLeg{}, target)
		}},
		{"configuration_failure_no_records", recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: config, tags: biomeTags, marked: true}, func(t *testing.T, target recordedTarget) {
			noRecords(t, recordedLeg{}, target)
		}},
		{"tool_line_in_diagnostic", recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: advice, tags: biomeTags, marked: true}, func(t *testing.T, own recordedTarget) {
			const wrapped = "  i Unsafe fix: Remove the invalid role attribute.\n     Check the list of all valid role attributes.\n"
			const tool = "    tool error: cleanup failed\n"
			frame := advice[strings.Index(advice, " │ "):]
			frame = frame[:strings.Index(frame, "\n")+1]
			for _, tc := range []struct {
				name, log string
				kept      bool
			}{
				{"after_frame", strings.Replace(advice, frame, frame+tool, 1), false},
				{"after_blank", strings.Replace(advice, wrapped+"  \n", wrapped+"  \n"+tool, 1), false},
				{"after_message_kept", strings.Replace(advice, wrapped, wrapped+tool, 1), true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if tc.log == advice || len(own.Records) == 0 {
						t.Fatalf("the planted line did not go into the diagnostics of %d records", len(own.Records))
					}
					got := writeRecordedLeg(t, recordedLegInput{label: biomeLiveLabel, class: "sh_test", log: tc.log, tags: biomeTags, marked: true}).Targets[biomeLiveLabel]
					if !tc.kept {
						noRecords(t, recordedLeg{}, got)
					} else if len(got.Records) != len(own.Records) || !strings.Contains(got.Records[1], wrapped+strings.TrimSuffix(tool, "\n")) {
						t.Fatalf("a line under a message's continuation was not kept in its record: %q", got.Records)
					}
				})
			}
		}},
		{"bare_header_no_records", recordedLegInput{label: dispatchLint, class: "sh_test", log: summaryFirst, tags: biomeTags, marked: true}, func(t *testing.T, own recordedTarget) {
			const header = "scripts/dispatch/probe.ts:9:1 lint/suspicious/noDebugger ━━━━━━━━━━━━━━━━━━━━\n\n"
			log := strings.Replace(strings.Replace(summaryFirst, "Found 1 warning.\n", "Found 2 warnings.\n", 1), "\ncheck ━", "\n"+header+"check ━", 1)
			if len(own.Records) != 2 || strings.Count(log, "Found 2 warnings.\n") != 1 || !strings.Contains(log, "\n"+header+"check ━") {
				t.Fatalf("the bare header was not planted after %d records", len(own.Records))
			}
			noRecords(t, recordedLeg{}, writeRecordedLeg(t, recordedLegInput{label: dispatchLint, class: "sh_test", log: log, tags: biomeTags, marked: true}).Targets[dispatchLint])
		}},
		{"cut_after_last_message_no_records", recordedLegInput{label: dispatchLint, class: "sh_test", log: summaryFirst, tags: biomeTags, marked: true}, func(t *testing.T, own recordedTarget) {
			const message = "  × Formatter would have printed the following content:\n"
			i := strings.LastIndex(summaryFirst, message)
			if len(own.Records) != 2 || i < 0 || !strings.HasPrefix(summaryFirst, "Checked 36 files in 345ms. No fixes applied.\nFound 1 error.\nFound 1 warning.\n") {
				t.Fatalf("the fixture's %d records do not end in the message %q under counts that agree", len(own.Records), message)
			}
			noRecords(t, recordedLeg{}, writeRecordedLeg(t, recordedLegInput{label: dispatchLint, class: "sh_test", log: summaryFirst[:i+len(message)], tags: biomeTags, marked: true}).Targets[dispatchLint])
		}},
		{"cut_after_check_header_no_records", recordedLegInput{label: dispatchLint, class: "sh_test", log: summaryFirst, tags: biomeTags, marked: true}, func(t *testing.T, own recordedTarget) {
			i := strings.Index(summaryFirst, "\ncheck ━")
			end := strings.Index(summaryFirst[i+1:], "\n")
			if len(own.Records) != 2 || i < 0 || end < 0 {
				t.Fatalf("the fixture's %d records have no closing check header", len(own.Records))
			}
			noRecords(t, recordedLeg{}, writeRecordedLeg(t, recordedLegInput{label: dispatchLint, class: "sh_test", log: summaryFirst[:i+1+end+1], tags: biomeTags, marked: true}).Targets[dispatchLint])
		}},
		{"untagged_checked_line_whole_log", recordedLegInput{label: "//a:ordinary_test", class: "sh_test", log: "ok 1 - parses the config\nChecked 1 file in 12ms. No fixes applied.\nnot ok 2 - snapshot differs\n"}, func(t *testing.T, target recordedTarget) {
			if want := []string{"ok 1 - parses the config\nChecked 1 file in 12ms. No fixes applied.\nnot ok 2 - snapshot differs"}; !slices.Equal(target.Records, want) {
				t.Fatalf("got records %q, want the whole log %q", target.Records, want)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := writeRecordedLeg(t, tc.input).Targets[tc.input.label]
			if target.WholeTree != tc.input.marked {
				t.Fatalf("whole_tree=%t; want %t", target.WholeTree, tc.input.marked)
			}
			tc.check(t, target)
		})
	}
}

func TestFailedTargetRecordsRejectIncompleteFraming(t *testing.T) {
	t.Parallel()
	const gazelle = "==================== Test output for //:gazelle_test:\n" +
		"--- BUILD.bazel\n+++ BUILD.bazel\n@@ -1 +1 @@\n-old\n+new\n"
	const goFailure = "=== RUN   TestFail\n    test.go:7: wrong result\n--- FAIL: TestFail (0.01s)\nFAIL\n"
	for _, tt := range []struct{ name, label, class, log string }{
		{"unclosed_bazel_console_frame", gazelleLabel, "sh_test", gazelle},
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

// TestFailureRecordsNormalizeEveryWorkspaceName reads the execution root of a workspace by any
// name Bazel allows, as it reads _main: a record must not hold the job's own output base.
func TestFailureRecordsNormalizeEveryWorkspaceName(t *testing.T) {
	t.Parallel()
	records := func(root, workspace string) []string {
		log := "=== RUN   TestFail\n    test.go:7: /home/runner/.cache/bazel/_bazel_runner/" + root + "/execroot/" + workspace + "/pkg/source.go:7\n--- FAIL: TestFail (0.01s)\nFAIL\n"
		return writeRecordedLeg(t, recordedLegInput{label: textcheckLabel, class: "go_test", log: log}).Targets[textcheckLabel].Records
	}
	want := []string{"TestFail\n    test.go:7: <execroot>/pkg/source.go:7"}
	for _, workspace := range []string{"_main", "widgets", "release-tools.v2", "Widgets_2", "rules_widgets+"} {
		for _, root := range []string{"abc", "xyz"} {
			if got := records(root, workspace); !slices.Equal(got, want) {
				t.Errorf("workspace %q under output base %q: records %q, want %q", workspace, root, got, want)
			}
		}
	}
}

// TestFailureRecordsNormalizeEachRunnerWorkDirectory reads the work directory of a GitHub-hosted
// runner and of a self-hosted one the same way: a record must hold neither machine's own path.
func TestFailureRecordsNormalizeEachRunnerWorkDirectory(t *testing.T) {
	t.Parallel()
	records := func(prefix string) []string {
		log := "=== RUN   TestFail\n    test.go:7: open " + prefix + "pkg/data.json: no such file\n--- FAIL: TestFail (0.01s)\nFAIL\n"
		return writeRecordedLeg(t, recordedLegInput{label: textcheckLabel, class: "go_test", log: log}).Targets[textcheckLabel].Records
	}
	want := []string{"TestFail\n    test.go:7: open <runner>/pkg/data.json: no such file"}
	for _, prefix := range []string{
		"/home/runner/work/acme/widgets/",
		"/home/runner/work/_temp/",
		"/home/runner-2/work/acme/widgets/",
		"/opt/actions-runner/_work/acme/widgets/",
		"/srv/ci/runners/builder-7/_work/_temp/",
	} {
		if got := records(prefix); !slices.Equal(got, want) {
			t.Errorf("work directory %q: records %q, want %q", prefix, got, want)
		}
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
