package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// legWorkspace is a checkout with packages "", "a", "b" and the deleted "skip", a test //a:a_test
// that reads a symlink into b and a data directory, a MODULE.bazel that names a pin and an
// extension whose .bzl names a lock file, and the leg's verdict, build events and queries.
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
	write("leg/verdict.json", `{"outcome":"FAIL","complete":true,"reasons":[],"targets":[
{"label":"//b:b_test","outcome":"PASS","complete":true,"reasons":[]},
{"label":"//a:a_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"]}]}`)
	write("leg/bep.json", strings.Join([]string{
		`{"id":{"optionsParsed":{}},"optionsParsed":{"cmdLine":["--config=ci","--deleted_packages=skip,elsewhere"]}}`,
		`{"id":{"targetCompleted":{"label":"//a:a_test"}},"completed":{"success":true}}`,
		`{"id":{"testSummary":{"label":"//b:b_test"}},"testSummary":{"overallStatus":"PASSED"}}`,
		`{"id":{"testSummary":{"label":"//a:a_test"}},"testSummary":{"overallStatus":"FAILED"}}`,
	}, "\n")+"\n")
	write("leg/inputs/1.txt", "//a:a_test\n//a:BUILD.bazel\n//a:a_test.sh\n//a:link.txt\n//a:data\n@@rules_shell+//shell:sh_test.bzl\n")
	write("leg/tools.txt", "//tools:x.go\n//tools:BUILD.bazel\n")
	write("leg/ci-executed.json", `{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":["//tools:x"]}`)
	leg := filepath.Join(dir, "leg")
	return legWorkspace{dir: dir, in: failedTargetsInput{
		verdict: filepath.Join(leg, "verdict.json"), bep: filepath.Join(leg, "bep.json"), inputs: filepath.Join(leg, "inputs"),
		tools: filepath.Join(leg, "tools.txt"), executed: filepath.Join(leg, "ci-executed.json"), workspace: ws,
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
	// The file reads as the bot reads it: a change to the symlink's target reaches the test, and one
	// to a file of another package does not.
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
		{"no summary names the target's status", func(t *testing.T, w legWorkspace) {
			rewrite(t, w.in.bep, `{"id":{"testSummary":{"label":"//a:a_test"}},"testSummary":{"overallStatus":"FAILED"}}`, ``)
		}, `has the status ""`},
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
	code := run(t.Context(), []string{"failed-targets", "--verdict", w.in.verdict, "--bep", w.in.bep, "--inputs", w.in.inputs,
		"--tools", w.in.tools, "--executed", w.in.executed, "--workspace", w.in.workspace, "--out", out}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "complete true") || !strings.Contains(stdout.String(), "//a:a_test FAILED") {
		t.Fatalf("exit %d: %s%s", code, &stdout, &stderr)
	}
	var file mergebot.FailedTargetsFile
	if b, err := os.ReadFile(out); err != nil || json.Unmarshal(b, &file) != nil || file.Version != mergebot.FailedTargetsVersion {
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
