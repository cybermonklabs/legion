package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

type legWorkspace struct {
	dir string
	in  failedTargetsInput
}

func newLegWorkspace(t *testing.T) legWorkspace {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("ws/BUILD.bazel", "")
	write("ws/MODULE.bazel", `ext = use_extension("//bazel:ext.bzl", "ext")
ext.pin(file = "//:tool.pin")
`)
	write("ws/tool.pin", "1.0\n")
	write("ws/bazel/BUILD.bazel", "")
	write("ws/bazel/ext.bzl", `def _impl(ctx):
    ctx.read(Label("//bazel:deps.lock.json"))
`)
	write("ws/bazel/deps.lock.json", "{}\n")
	write("ws/a/BUILD.bazel", "")
	write("ws/a/a_test.sh", "exit 1\n")
	write("ws/a/data/one.txt", "1\n")
	write("ws/a/data/two.txt", "2\n")
	write("ws/b/BUILD.bazel", "")
	write("ws/b/real.txt", "real\n")
	write("ws/skip/BUILD.bazel", "")
	write("ws/.github/workflows/ci.yaml", "on: push\n")
	write("ws/tools/BUILD.bazel", "")
	write("ws/tools/x.go", "package main\n")
	if err := os.Symlink("../b/real.txt", filepath.Join(dir, "ws/a/link.txt")); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(dir, "ws")
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write("leg/verdict.json", `{"outcome":"FAIL","complete":true,"reasons":[],"deleted_packages":["skip","elsewhere"],"targets":[
{"label":"//b:b_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"},
{"label":"//a:a_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"],"status":"FAILED"}]}`)
	write("leg/inputs/1.txt", "//a:a_test\n//a:BUILD.bazel\n//a:a_test.sh\n//a:link.txt\n//a:data\n@@rules_shell+//shell:sh_test.bzl\n")
	write("leg/tools.txt", "//tools:x.go\n//tools:BUILD.bazel\n")
	write("leg/ci-executed.json", `{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":["//tools:x"]}`)
	write("leg/rules.jsonl", `{"type":"RULE","rule":{"name":"//a:a_test","ruleClass":"sh_test","attribute":[{"name":"tags","stringListValue":[]},{"name":"local","type":"BOOLEAN","booleanValue":false}]}}`+"\n")
	leg := filepath.Join(dir, "leg")
	return legWorkspace{dir: dir, in: failedTargetsInput{
		verdict: filepath.Join(leg, "verdict.json"), inputs: filepath.Join(leg, "inputs"),
		tools: filepath.Join(leg, "tools.txt"), executed: filepath.Join(leg, "ci-executed.json"),
		rules: filepath.Join(leg, "rules.jsonl"), workspace: ws,
	}}
}

func TestFailedTargetsNamesEveryFileTheFailedTargetReads(t *testing.T) {
	t.Parallel()
	w := newLegWorkspace(t)
	file := failedTargetsFile(w.in)
	if !file.Complete || file.Reason != "" {
		t.Fatalf("file incomplete: %s", file.Reason)
	}
	if len(file.Targets) != 1 || file.Targets[0].Label != "//a:a_test" || file.Targets[0].Status != "FAILED" {
		t.Fatalf("targets %+v, want //a:a_test FAILED alone", file.Targets)
	}
	want := []string{".github/workflows/ci.yaml", "a/BUILD.bazel", "a/a_test.sh", "a/data", "a/data/one.txt", "a/data/two.txt",
		"a/link.txt", "b/real.txt", "tools/BUILD.bazel", "tools/x.go"}
	if got := file.Targets[0].Inputs; !slices.Equal(got, want) {
		t.Fatalf("inputs %q, want %q", got, want)
	}
	if !slices.Equal(file.Packages, []string{"", "a", "b", "bazel", "tools"}) {
		t.Fatalf("packages %q, want the deleted package skip left out", file.Packages)
	}
	for _, name := range []string{"MODULE.bazel", "go.mod", "tool.pin", "deps.lock.json"} {
		if !slices.Contains(file.GlobalNames, name) {
			t.Errorf("global names %q omit %s", file.GlobalNames, name)
		}
	}
	b, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		changed string
		verdict mergebot.CauseVerdict
	}{{"b/real.txt", mergebot.CauseLeaves}, {"tool.pin", mergebot.CauseLeaves}, {"b/other.txt", mergebot.CauseLands}} {
		cause := mergebot.FindCause([]mergebot.FailedJob{{TargetsFile: b}}, []mergebot.MemberChange{{Number: 7, Files: []string{tc.changed}}})
		if verdict, _ := cause.Verdict(); verdict != tc.verdict {
			t.Errorf("a change to %s: %s, want %s (%+v)", tc.changed, verdict, tc.verdict, cause)
		}
	}
}

func TestFailedTargetsIsIncompleteWhenItCannotShowEveryInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		edit   func(t *testing.T, w legWorkspace)
		reason string
	}{
		{"the target did not run to a result", func(t *testing.T, w legWorkspace) {
			rewrite(t, w.in.verdict, `"outcome":"FAIL","complete":true,"reasons":["TestSummary`, `"outcome":"INCOMPLETE","complete":false,"reasons":["TestSummary`)
		}, "//a:a_test is INCOMPLETE"},
		{"the verdict is incomplete", func(t *testing.T, w legWorkspace) {
			rewrite(t, w.in.verdict, `{"outcome":"FAIL","complete":true`, `{"outcome":"FAIL","complete":false`)
		}, "the verdict is FAIL, complete false"},
		{"the verdict names no status for the target", func(t *testing.T, w legWorkspace) {
			rewrite(t, w.in.verdict, `"reasons":["TestSummary reports FAILED"],"status":"FAILED"`, `"reasons":["TestSummary reports FAILED"]`)
		}, `has the status ""`},
		{"the verdict names no deleted packages", func(t *testing.T, w legWorkspace) {
			rewrite(t, w.in.verdict, `"deleted_packages":["skip","elsewhere"],`, ``)
		}, "the verdict names no deleted packages"},
		{"no query names the target's inputs", func(t *testing.T, w legWorkspace) {
			if err := os.Remove(filepath.Join(w.in.inputs, "1.txt")); err != nil {
				t.Fatal(err)
			}
		}, "no query names the inputs of //a:a_test"},
		{"an input is not in the checkout", func(t *testing.T, w legWorkspace) {
			rewrite(t, filepath.Join(w.in.inputs, "1.txt"), "//a:a_test.sh", "//a:gone.sh")
		}, "a/gone.sh, which the checkout does not hold"},
		{"the tools' inputs were not queried", func(t *testing.T, w legWorkspace) {
			if err := os.Remove(w.in.tools); err != nil {
				t.Fatal(err)
			}
		}, "the tools' query is unreadable"},
		{"the verdict names no failed target", func(t *testing.T, w legWorkspace) {
			rewrite(t, w.in.verdict, `"outcome":"FAIL","complete":true,"reasons":["TestSummary`, `"outcome":"PASS","complete":true,"reasons":["TestSummary`)
		}, "names no failed target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLegWorkspace(t)
			tc.edit(t, w)
			file := failedTargetsFile(w.in)
			if file.Complete || !strings.Contains(file.Reason, tc.reason) {
				t.Fatalf("complete %t, reason %q; want incomplete naming %q", file.Complete, file.Reason, tc.reason)
			}
		})
	}
}

func TestFailedTargetsCommandWritesTheFile(t *testing.T) {
	t.Parallel()
	w := newLegWorkspace(t)
	out := filepath.Join(w.dir, "failed-targets.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"failed-targets", "--verdict", w.in.verdict, "--inputs", w.in.inputs,
		"--tools", w.in.tools, "--executed", w.in.executed, "--rules", w.in.rules, "--workspace", w.in.workspace, "--out", out}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "complete true") || !strings.Contains(stdout.String(), "//a:a_test FAILED") {
		t.Fatalf("exit %d: %s%s", code, &stdout, &stderr)
	}
	var file mergebot.FailedTargetsFile
	if b, err := os.ReadFile(out); err != nil || json.Unmarshal(b, &file) != nil || file.Version != mergebot.FailedTargetsVersion || bytes.Contains(b, []byte("\n ")) {
		t.Fatalf("written file %+v, %v", file, err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"failed-targets", "--verdict", w.in.verdict}, &stdout, &stderr); code != 2 {
		t.Fatalf("missing flags exit %d: %s", code, &stderr)
	}
}

func rewrite(t *testing.T, name, old, replacement string) {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(old)) {
		t.Fatalf("%s holds no %q to replace", name, old)
	}
	if err := os.WriteFile(name, bytes.Replace(b, []byte(old), []byte(replacement), 1), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A failed test that can read a state no input shows (one that runs outside Bazel's sandbox, by the
// no-sandbox or local tag or the rule's local = True; one tagged requires-network; one tagged
// external, whose result its inputs do not decide; one tagged job-service=<service>, a server the
// job's tests share) keeps its target, so a member whose change reaches it still leaves, but the
// file is not complete, so no group lands on it.
func TestFailedTargetsIsIncompleteForATestThatCanReadUndeclaredState(t *testing.T) {
	t.Parallel()
	rule := func(attributes string) string {
		return `{"type":"RULE","rule":{"name":"//a:a_test","ruleClass":"sh_test","attribute":[` + attributes + `]}}` + "\n"
	}
	for _, tc := range []struct {
		name, rules, reason string
	}{
		{"sandboxed", rule(`{"name":"tags","stringListValue":["block-network"]},{"name":"local","booleanValue":false}`), ""},
		{"no-sandbox", rule(`{"name":"tags","stringListValue":["no-sandbox","external"]}`), "no-sandbox"},
		// bazel/go/services.bzl's service_test_tags takes a service owner's sandbox exits away and
		// keeps external: its tests still read the checkout and the host's tools, which no input holds.
		{"external", rule(`{"name":"tags","stringListValue":["block-network","deadline:65","external"]},{"name":"local","booleanValue":false}`), "(external)"},
		{"the local tag", rule(`{"name":"tags","stringListValue":["local"]}`), "(local)"},
		{"local = True", rule(`{"name":"tags","stringListValue":[]},{"name":"local","booleanValue":true}`), "(local = True)"},
		{"requires-network", rule(`{"name":"tags","stringListValue":["requires-network"]}`), "(requires-network)"},
		{"a server the job's tests share", rule(`{"name":"tags","stringListValue":["external","requires-network","job-service=postgres_pg_stat"]}`), "job-service=postgres_pg_stat"},
		{"no rule of the target", `{"type":"RULE","rule":{"name":"//b:b_test","ruleClass":"sh_test"}}` + "\n", "no rule of //a:a_test was read"},
		{"rules that are no JSON", "not json\n", "the failed targets' rules are not query JSON"},
		{"no rules", "", "the failed targets' rules are unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLegWorkspace(t)
			if tc.rules == "" {
				if err := os.Remove(w.in.rules); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(w.in.rules, []byte(tc.rules), 0o644); err != nil {
				t.Fatal(err)
			}
			file := failedTargetsFile(w.in)
			complete := tc.reason == ""
			if file.Version != 2 || file.Complete != complete || len(file.Targets) != 1 || len(file.Targets[0].Inputs) == 0 {
				t.Fatalf("version %d, complete %t, targets %+v (%s); want version 2, complete %t, //a:a_test kept with its inputs",
					file.Version, file.Complete, file.Targets, file.Reason, complete)
			}
			if !strings.Contains(file.Reason, tc.reason) {
				t.Fatalf("reason %q, want it to name %q", file.Reason, tc.reason)
			}
		})
	}
}

// A failed target whose inputs did not all read would name a member alone where a second member's
// change reaches it through what did not read: the file leaves the target out and is not complete,
// so the group splits rather than removing the wrong member.
func TestFailedTargetsLeavesOutATargetWhoseInputsDoNotReadWhole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		edit           func(t *testing.T, w legWorkspace)
		read, unread   string
		reasonContains string
	}{
		{"an input is not in the checkout", func(t *testing.T, w legWorkspace) {
			rewrite(t, filepath.Join(w.in.inputs, "1.txt"), "//a:a_test.sh\n", "//a:a_test.sh\n//a:gone.sh\n")
		}, "a/a_test.sh", "a/gone.sh", "a/gone.sh, which the checkout does not hold"},
		{"no query names the target's inputs", func(t *testing.T, w legWorkspace) {
			if err := os.Remove(filepath.Join(w.in.inputs, "1.txt")); err != nil {
				t.Fatal(err)
			}
		}, "tools/x.go", "a/a_test.sh", "no query names the inputs of //a:a_test"},
		{"the tools' inputs were not queried", func(t *testing.T, w legWorkspace) {
			if err := os.Remove(w.in.tools); err != nil {
				t.Fatal(err)
			}
		}, "a/a_test.sh", "tools/x.go", "the tools' query is unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLegWorkspace(t)
			tc.edit(t, w)
			file := failedTargetsFile(w.in)
			if file.Complete || len(file.Targets) != 0 || !strings.Contains(file.Reason, tc.reasonContains) || !strings.Contains(file.Reason, "//a:a_test is left out") {
				t.Fatalf("complete %t, targets %+v, reason %q; want //a:a_test left out of an incomplete file", file.Complete, file.Targets, file.Reason)
			}
			b, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			members := []mergebot.MemberChange{{Number: 1, Files: []string{tc.read}}, {Number: 2, Files: []string{tc.unread}}}
			if verdict, leave := mergebot.FindCause([]mergebot.FailedJob{{TargetsFile: b}}, members).Verdict(); verdict != mergebot.CauseSplits {
				t.Fatalf("verdict %s leaving %v; both members may be the cause, so the group splits", verdict, leave)
			}
		})
	}
}

// Only a target the verdict shows failing goes into the file. A test that never ran (a run cut or
// crashed before it) or a pass whose evidence is incomplete failed
// nothing the file can show, so a member whose change reaches it caused nothing there: kept, it
// would name that member alone beside the one that broke the build. The file leaves it out and is
// not complete.
func TestFailedTargetsKeepsOnlyTargetsThatFailed(t *testing.T) {
	t.Parallel()
	const passed = `{"label":"//b:b_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"}`
	for _, tc := range []struct {
		name, b  string
		complete bool
	}{
		{"b never ran: the run was cut before it", `{"label":"//b:b_test","outcome":"INCOMPLETE","complete":false,"reasons":["no result: the command stopped"],"status":""}`, false},
		{"b passed with incomplete evidence", `{"label":"//b:b_test","outcome":"PASS","complete":false,"reasons":["an attempt has no result"],"status":"PASSED"}`, false},
		{"b has the status REMOTE_FAILURE, but the verdict does not show it failing", `{"label":"//b:b_test","outcome":"INCOMPLETE","complete":false,"reasons":["no confirmed check verdict"],"status":"REMOTE_FAILURE"}`, false},
		{"control: b passed", passed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLegWorkspace(t)
			rewrite(t, w.in.verdict, passed, tc.b)
			// //a:a_test failed to build on a compile error: its class and log line name the member.
			rewrite(t, w.in.verdict, `"status":"FAILED"`, `"status":"FAILED_TO_BUILD","failure":{"class":"spawn.NON_ZERO_EXIT","log":"a/a_test.sh:1: syntax error"}`)
			if err := os.WriteFile(filepath.Join(w.in.inputs, "2.txt"), []byte("//b:b_test\n//b:BUILD.bazel\n//b:real.txt\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			rules, err := os.ReadFile(w.in.rules)
			if err != nil {
				t.Fatal(err)
			}
			rules = append(rules, `{"type":"RULE","rule":{"name":"//b:b_test","ruleClass":"sh_test","attribute":[{"name":"tags","stringListValue":[]}]}}`+"\n"...)
			if err := os.WriteFile(w.in.rules, rules, 0o644); err != nil {
				t.Fatal(err)
			}
			file := failedTargetsFile(w.in)
			if file.Complete != tc.complete || len(file.Targets) != 1 || file.Targets[0].Label != "//a:a_test" {
				t.Fatalf("complete %t, targets %+v (%s); want //a:a_test alone, complete %t", file.Complete, file.Targets, file.Reason, tc.complete)
			}
			b, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			members := []mergebot.MemberChange{{Number: 1, Files: []string{"a/a_test.sh"}}, {Number: 2, Files: []string{"b/BUILD.bazel"}}}
			if verdict, leave := mergebot.FindCause([]mergebot.FailedJob{{TargetsFile: b}}, members).Verdict(); verdict != mergebot.CauseLeaves || !slices.Equal(leave, []int{1}) {
				t.Fatalf("verdict %s leaving %v; only #1 broke a failed target", verdict, leave)
			}
		})
	}
}

func TestFailedTargetsLimitedKeepsTheSmallestEntriesStrictlyBelowTheLimit(t *testing.T) {
	t.Parallel()
	target := func(name string, inputs int) mergebot.FailedTarget {
		files := make([]string, inputs)
		for i := range files {
			files[i] = fmt.Sprintf("%s/f%03d.go", name, i)
		}
		return mergebot.FailedTarget{Label: "//" + name + ":t", Status: "FAILED", Inputs: files}
	}
	file := mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"},
		GlobalSuffixes: []string{}, GlobalDirs: []string{}, Packages: []string{""},
		Targets: []mergebot.FailedTarget{target("a", 40), target("b", 5), target("c", 20), target("d", 10)}}
	smallest := []mergebot.FailedTarget{file.Targets[1], file.Targets[3], file.Targets[2], file.Targets[0]}
	whole, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if data, got, err := limited(file, len(whole)+1); err != nil || !bytes.Equal(data, whole) || !got.Complete {
		t.Fatalf("a file that fits with its newline was changed: %d bytes, complete %t, %v", len(data), got.Complete, err)
	}
	labels := func(targets []mergebot.FailedTarget) []string {
		var out []string
		for _, target := range targets {
			out = append(out, target.Label)
		}
		return out
	}
	checked := map[int]bool{}
	for limit := 1; limit <= len(whole); limit++ {
		data, got, err := limited(file, limit)
		if err != nil {
			continue
		}
		k := len(got.Targets)
		checked[k] = true
		if len(data)+1 > limit || got.Complete {
			t.Fatalf("limit %d: %d bytes with the newline, complete %t; want an incomplete file within the limit", limit, len(data)+1, got.Complete)
		}
		want := labels(smallest[:k])
		slices.Sort(want)
		if !slices.Equal(labels(got.Targets), want) {
			t.Fatalf("limit %d: kept %v, want the %d smallest %v", limit, labels(got.Targets), k, want)
		}
		if k == len(smallest) {
			t.Fatalf("limit %d: kept every target of a file past the limit", limit)
		}
		more := got
		more.Targets = slices.Clone(smallest[:k+1])
		slices.SortFunc(more.Targets, func(a, b mergebot.FailedTarget) int { return strings.Compare(a.Label, b.Label) })
		more.Reason = strings.Replace(got.Reason, fmt.Sprintf("%d of the leg's", len(smallest)-k), fmt.Sprintf("%d of the leg's", len(smallest)-k-1), 1)
		if k+1 == len(smallest) {
			more = file
		}
		encoded, err := json.Marshal(more)
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded)+1 <= limit {
			t.Fatalf("limit %d: kept %d targets where %d fit (%d bytes with the newline)", limit, k, k+1, len(encoded)+1)
		}
	}
	for k := range len(smallest) {
		if !checked[k] {
			t.Fatalf("no limit kept exactly %d targets; checked %v", k, checked)
		}
	}
}

// The reader refuses a file past mergebotgithub.FailedTargetsLimit and holds the run as a read error
// it retries. Past the limit the file keeps whole the failed targets whose entries are smallest that
// fit, as compact JSON, and is not complete: the reader still reads it, and no group lands on it.
func TestFailedTargetsCapsTheFileBelowTheReadersLimit(t *testing.T) {
	t.Parallel()
	w := newLegWorkspace(t)
	// About 3.3 KB a path (13 directories of 250 bytes), 1,000 paths CI executes, each an input of
	// every failed target: 3.3 MB a target, so 11 failed targets pass the 32 MiB limit.
	dir := "long"
	for range 13 {
		dir = filepath.Join(dir, strings.Repeat("d", 250))
	}
	executed := []string{".github/workflows/ci.yaml"}
	if err := os.MkdirAll(filepath.Join(w.in.workspace, dir), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 1000 {
		name := filepath.Join(dir, strconv.Itoa(i)+".txt")
		if err := os.WriteFile(filepath.Join(w.in.workspace, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		executed = append(executed, name)
	}
	list, err := json.Marshal(map[string]any{"Files": executed, "Data": []string{}, "Tools": []string{"//tools:x"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.in.executed, list, 0o644); err != nil {
		t.Fatal(err)
	}
	var targets, rules []string
	for i := range 11 {
		label := "//a:t" + strconv.Itoa(i) + "_test"
		targets = append(targets, `{"label":"`+label+`","outcome":"FAIL","complete":true,"reasons":[],"status":"FAILED"}`)
		rules = append(rules, `{"type":"RULE","rule":{"name":"`+label+`","ruleClass":"sh_test","attribute":[{"name":"tags","stringListValue":[]}]}}`)
		if err := os.WriteFile(filepath.Join(w.in.inputs, strconv.Itoa(i+2)+".txt"), []byte(label+"\n//a:BUILD.bazel\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rewrite(t, w.in.verdict, `{"label":"//a:a_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"],"status":"FAILED"}`, strings.Join(targets, ","))
	if err := os.Remove(filepath.Join(w.in.inputs, "1.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.in.rules, []byte(strings.Join(rules, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(w.dir, "failed-targets.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"failed-targets", "--verdict", w.in.verdict, "--inputs", w.in.inputs, "--tools", w.in.tools,
		"--executed", w.in.executed, "--rules", w.in.rules, "--workspace", w.in.workspace, "--out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s%s", code, &stdout, &stderr)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var file mergebot.FailedTargetsFile
	if len(b) > mergebotgithub.FailedTargetsLimit || json.Unmarshal(b, &file) != nil {
		t.Fatalf("the file is %d bytes, past the reader's %d, or no JSON", len(b), mergebotgithub.FailedTargetsLimit)
	}
	if file.Complete || len(file.Targets) == 0 || len(file.Targets) >= 11 || !strings.Contains(file.Reason, "failed targets are left out") {
		t.Fatalf("complete %t, %d targets, reason %q; want an incomplete file that keeps what fits", file.Complete, len(file.Targets), file.Reason)
	}
	if cause := mergebot.FindCause([]mergebot.FailedJob{{TargetsFile: b}}, []mergebot.MemberChange{{Number: 1, Files: []string{"a/BUILD.bazel"}}}); cause.Unknown != "" {
		t.Fatalf("the reader does not read the file: %s", cause.Unknown)
	}
}

// A target that failed to build carries the verdict's failure class and log line into the file,
// with whether its class is infrastructure: every class but the action's own error,
// spawn.NON_ZERO_EXIT. That holds Bazel's exit-1 failures that are no action's own, such as a
// persistent worker that gave no response or could not be borrowed or prepared, a lost input and a
// Docker sandbox's failure, beside those of exits 34, 36 and 39, and a class Bazel 8.9.0 does not
// name. Each is read with its log line kept, so a stderr that reads like an error still names no
// member. A test that failed carries none. The reader names the member a compile error reaches.
func TestFailedTargetsRecordsTheFailureClassAndALogExcerpt(t *testing.T) {
	t.Parallel()
	const line = "a/a_test.sh:1: syntax error"
	built := func(t *testing.T, class string) mergebot.FailedTargetsFile {
		t.Helper()
		w := newLegWorkspace(t)
		rewrite(t, w.in.verdict, `"reasons":["TestSummary reports FAILED"],"status":"FAILED"`,
			fmt.Sprintf(`"reasons":["TargetCompleted aspect \"\" reports a failed target build"],"status":"FAILED_TO_BUILD","failure":{"class":%q,"log":%q}`, class, line))
		file := failedTargetsFile(w.in)
		if !file.Complete || len(file.Targets) != 1 || file.Targets[0].Status != "FAILED_TO_BUILD" {
			t.Fatalf("file %+v, want one target that failed to build, complete", file)
		}
		return file
	}
	cause := func(t *testing.T, file mergebot.FailedTargetsFile) mergebot.Cause {
		t.Helper()
		b, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		return mergebot.FindCause([]mergebot.FailedJob{{TargetsFile: b}}, []mergebot.MemberChange{{Number: 7, Files: []string{"a/a_test.sh"}}, {Number: 8, Files: []string{"c/c.go"}}})
	}
	own := built(t, "spawn.NON_ZERO_EXIT")
	if target := own.Targets[0]; target.Class != "spawn.NON_ZERO_EXIT" || target.Log != line || target.Infrastructure {
		t.Fatalf("target %+v, want class spawn.NON_ZERO_EXIT and its log line, not infrastructure", target)
	}
	if verdict, leave := cause(t, own).Verdict(); verdict != mergebot.CauseLeaves || !slices.Equal(leave, []int{7}) {
		t.Fatalf("a compile error: %s leaving %v, want #7 to leave", verdict, leave)
	}
	for _, class := range []string{"spawn.REMOTE_CACHE_EVICTED", "execution.ACTION_INPUT_READ_IO_EXCEPTION", "worker.NO_RESPONSE",
		"worker.BORROW_FAILURE", "worker.PREPARE_FAILURE", "worker.PREFETCH_FAILURE", "execution.ACTION_INPUT_LOST",
		"sandbox.DOCKER_COMMAND_FAILURE", "spawn.OUT_OF_MEMORY", "spawn.TIMEOUT", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES",
		"spawn.A_CODE_BAZEL_ADDS_LATER"} {
		infra := built(t, class)
		if target := infra.Targets[0]; target.Class != class || target.Log != line || !target.Infrastructure {
			t.Fatalf("target %+v, want class %s, its log line and infrastructure", target, class)
		}
		c := cause(t, infra)
		if verdict, leave := c.Verdict(); c.Unknown == "" || verdict != mergebot.CauseSplits || len(leave) != 0 {
			t.Fatalf("%s: %s leaving %v (unknown %q), want an unknown cause that splits", class, verdict, leave, c.Unknown)
		}
		if want := "//a:a_test failed to build for a cause of infrastructure (" + class + ")"; infra.Infrastructure != want {
			t.Fatalf("%s: the file's infrastructure %q, want %q", class, infra.Infrastructure, want)
		}
		// A file cut to fit the reader's limit can lose the infrastructure target, and keeps its mark:
		// a limit of the file's own size leaves no room for its newline, so the target goes.
		whole, err := json.Marshal(infra)
		if err != nil {
			t.Fatal(err)
		}
		_, cut, err := limited(infra, len(whole))
		if err != nil || len(cut.Targets) != 0 || cut.Infrastructure != infra.Infrastructure {
			t.Fatalf("%s: the cut file %+v, %v; want no target and the mark kept", class, cut, err)
		}
		b, err := json.Marshal(cut)
		if err != nil {
			t.Fatal(err)
		}
		if c := mergebot.FindCause([]mergebot.FailedJob{{TargetsFile: b}}, nil); c.Unknown == "" {
			t.Fatalf("%s: the cut file named a cause: %+v", class, c)
		}
	}
	if own.Infrastructure != "" {
		t.Fatalf("a compile error's file has the infrastructure mark %q", own.Infrastructure)
	}
	// A run whose Bazel exit is none of 0, 1 and 3 did not run every target to a result, so even a
	// failed test that one member alone reaches names no member.
	w := newLegWorkspace(t)
	rewrite(t, w.in.verdict, `{"outcome":"FAIL","complete":true,"reasons":[],`, `{"outcome":"FAIL","complete":false,"reasons":["BuildFinished exit 36"],"infrastructure_exit":36,`)
	exited := failedTargetsFile(w.in)
	if exited.Complete || exited.Infrastructure != "Bazel exited 36, none of 0, 1 and 3" || len(exited.Targets) != 1 {
		t.Fatalf("an exit-36 file %+v, want it incomplete, marked and holding //a:a_test", exited)
	}
	if c := cause(t, exited); c.Unknown == "" || len(c.Targets) != 1 {
		t.Fatalf("an exit-36 file: cause %+v, want unknown, its failed test kept", c)
	} else if verdict, leave := c.Verdict(); verdict != mergebot.CauseSplits || len(leave) != 0 {
		t.Fatalf("an exit-36 file: %s leaving %v, want a split and no member", verdict, leave)
	}
	file := failedTargetsFile(newLegWorkspace(t).in)
	if target := file.Targets[0]; target.Class != "" || target.Log != "" || target.Infrastructure || file.Infrastructure != "" {
		t.Fatalf("a failed test %+v (file mark %q) carries a build failure's class, log line or mark", target, file.Infrastructure)
	}
}
