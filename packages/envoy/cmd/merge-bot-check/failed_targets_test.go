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
	write("leg/oom-kills.json", `{"vmstat":{"before":3,"after":3},"cgroup":{"before":0,"after":0}}`+"\n")
	leg := filepath.Join(dir, "leg")
	return legWorkspace{dir: dir, in: failedTargetsInput{
		verdict: filepath.Join(leg, "verdict.json"), inputs: filepath.Join(leg, "inputs"),
		tools: filepath.Join(leg, "tools.txt"), executed: filepath.Join(leg, "ci-executed.json"),
		rules: filepath.Join(leg, "rules.jsonl"), oomKills: filepath.Join(leg, "oom-kills.json"), workspace: ws,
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
	var fields struct {
		LeftOut *int `json:"failed_targets_left_out"`
	}
	if err := json.Unmarshal(b, &fields); err != nil || fields.LeftOut == nil || *fields.LeftOut != 0 {
		t.Fatalf("failed_targets_left_out %v (%v), want 0: the file keeps every failed target", fields.LeftOut, err)
	}
	for _, tc := range []struct {
		changed string
		verdict mergebot.CauseVerdict
	}{{"b/real.txt", mergebot.CauseLeaves}, {"tool.pin", mergebot.CauseLeaves}, {"b/other.txt", mergebot.CauseLands}} {
		cause := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}}, []mergebot.MemberChange{{Number: 7, Files: []string{tc.changed}}})
		if verdict, _ := cause.Verdict(); verdict != tc.verdict {
			t.Errorf("a change to %s: %s, want %s (%+v)", tc.changed, verdict, tc.verdict, cause)
		}
	}
}

// A file that .bazelrc, or a file it imports, names as an option value is global: Bazel reads it
// before any target, so a change to it can end the build with no failed target, as a block in the
// downloader's configuration ends module resolution with exit 32 (ERROR_ACCESSING_REGISTRY). The
// writer names each such file the checkout holds, whether the option gives it after = or after a
// space, alone or after a key and =, with %workspace% or as a label, and the reader reads that exit
// as an unknown cause for a member that changes the file, while a member that changes another file
// has no result to give. An option value that labels a target of the checkout, as --run_under does,
// runs that target's files with every test, and no test's inputs name them: the writer names the
// target's package as a global directory. A label of a package the checkout does not hold, an
// option with no file as its value and a flag name name nothing. The file also names the files the
// job runs outside Bazel, so that a member that changes one of them is a possible cause of the exit.
func TestFailedTargetsNamesTheFilesBazelrcOptionsNameAsGlobal(t *testing.T) {
	t.Parallel()
	w := newLegWorkspace(t)
	for name, text := range map[string]string{
		".bazelrc": "common --downloader_config=.github/actions/setup-bazel/downloader.cfg\n" +
			"build --run_under //bazel:runner\nbuild:ci --keep_going --jobs=HOST_CPUS\n" +
			"test --run_under=//bazel/sh:test_path\nbuild:other --run_under=//absent:runner\ntest:alt --run_under=@//bazel/wrap:runner\n" +
			"build --@rules_go//go/config:race\ntry-import %workspace%/user.bazelrc\ntry-import %workspace%/absent.bazelrc\n",
		".github/actions/setup-bazel/downloader.cfg": "rewrite (.*) mirror/$1\n",
		"user.bazelrc": "build --credential_helper %workspace%/tools/helper.sh\nbuild --workspace_status_command=//tools:status.sh\n" +
			"build --credential_helper=*.example.com=%workspace%/tools/cred.sh\n",
		"tools/helper.sh":        "exit 0\n",
		"tools/status.sh":        "echo\n",
		"tools/cred.sh":          "exit 0\n",
		"bazel/sh/BUILD.bazel":   "",
		"bazel/sh/test-path.sh":  "exec \"$@\"\n",
		"bazel/wrap/BUILD.bazel": "",
	} {
		p := filepath.Join(w.in.workspace, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rewrite(t, w.in.verdict, `{"outcome":"FAIL","complete":true,"reasons":[],`,
		`{"outcome":"FAIL","complete":false,"reasons":["BuildFinished exit 32"],"infrastructure_exit":32,`)
	rewrite(t, w.in.verdict, `{"label":"//a:a_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"],"status":"FAILED"}`,
		`{"label":"//a:a_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"}`)
	file := failedTargetsFile(w.in)
	if len(file.Targets) != 0 || file.InfrastructureExit != 32 {
		t.Fatalf("file %+v, want no failed target and exit 32", file)
	}
	for _, name := range []string{"downloader.cfg", "user.bazelrc", "helper.sh", "status.sh", "cred.sh"} {
		if !slices.Contains(file.GlobalNames, name) {
			t.Errorf("global names %q omit %s", file.GlobalNames, name)
		}
	}
	for _, name := range []string{"runner", "absent.bazelrc", "HOST_CPUS", "race", "test_path", "test-path.sh"} {
		if slices.Contains(file.GlobalNames, name) {
			t.Errorf("global names %q hold %s, which names no file of the checkout", file.GlobalNames, name)
		}
	}
	if want := []string{"bazel", "bazel/sh", "bazel/wrap"}; !slices.Equal(file.GlobalDirs, want) {
		t.Errorf("global directories %q, want %q: the packages of the targets the options label, and not the absent one", file.GlobalDirs, want)
	}
	b, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		ExecutedFiles *[]string `json:"executed_files"`
	}
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if want := []string{".github/workflows/ci.yaml", "tools/BUILD.bazel", "tools/x.go"}; fields.ExecutedFiles == nil || !slices.Equal(*fields.ExecutedFiles, want) {
		t.Fatalf("executed files %v, want %q", fields.ExecutedFiles, want)
	}
	for _, tc := range []struct {
		changed string
		verdict mergebot.CauseVerdict
	}{
		{".github/actions/setup-bazel/downloader.cfg", mergebot.CauseSplits},
		{"tools/helper.sh", mergebot.CauseSplits},
		{"tools/status.sh", mergebot.CauseSplits},
		{"tools/cred.sh", mergebot.CauseSplits},
		{"README.md", mergebot.CauseRunsAgain},
		{"bazel/sh/test-path.sh", mergebot.CauseSplits},
		{"bazel/runner.sh", mergebot.CauseSplits},
		{".github/workflows/ci.yaml", mergebot.CauseSplits},
		{"tools/x.go", mergebot.CauseSplits},
	} {
		cause := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}},
			[]mergebot.MemberChange{{Number: 6, Files: []string{"b/b.go"}}, {Number: 7, Files: []string{tc.changed}}})
		if verdict, _ := cause.Verdict(); verdict != tc.verdict {
			t.Errorf("a change to %s beside exit 32: %s, want %s (%+v)", tc.changed, verdict, tc.verdict, cause)
		}
	}

	rewrite(t, w.in.verdict, `{"outcome":"FAIL","complete":false,"reasons":["BuildFinished exit 32"],"infrastructure_exit":32,`,
		`{"outcome":"FAIL","complete":true,"reasons":[],`)
	rewrite(t, w.in.verdict, `{"label":"//a:a_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"}`,
		`{"label":"//a:a_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"],"status":"FAILED"}`)
	b, err = json.Marshal(failedTargetsFile(w.in))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		changed string
		verdict mergebot.CauseVerdict
	}{{"bazel/sh/test-path.sh", mergebot.CauseLeaves}, {"README.md", mergebot.CauseLands}} {
		cause := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}}, []mergebot.MemberChange{{Number: 7, Files: []string{tc.changed}}})
		if verdict, _ := cause.Verdict(); verdict != tc.verdict {
			t.Errorf("a failed test and a change to %s: %s, want %s (%+v)", tc.changed, verdict, tc.verdict, cause)
		}
	}
}

// The writer names each checkout file that .bazelrc, a file it imports, or MODULE.bazel and the
// .bzl files it loads name by its path, as global_files, so that a member reaches such a file only
// by changing that path. It keeps the file's base name among the global names for a reader that
// does not read global_files. A file whose base name is a global name in every directory, such as
// go.mod, stays a global name alone. Beside a failed test, a change to a file of the same name as
// the pinned tool's file in another directory lands the group, and a change to the pinned file or
// to any go.mod leaves; beside Bazel exit 32 with no failed target, a change to the downloader's
// configuration splits the group, and a change to a file of the same name in another directory
// runs it again.
func TestFailedTargetsNamesEachFileAnOptionNamesByItsPath(t *testing.T) {
	t.Parallel()
	w := newLegWorkspace(t)
	for name, text := range map[string]string{
		".bazelrc": "common --downloader_config=.github/actions/setup-bazel/downloader.cfg\n" +
			"build --credential_helper=%workspace%/tools/cred.sh\nbuild:go --repo_env=GOMOD=%workspace%/third_party/go.mod\n",
		".github/actions/setup-bazel/downloader.cfg": "rewrite (.*) mirror/$1\n",
		"tools/cred.sh":      "exit 0\n",
		"third_party/go.mod": "module example.com/third_party\n",
	} {
		p := filepath.Join(w.in.workspace, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	globalFiles := func(t *testing.T, file mergebot.FailedTargetsFile) ([]byte, []string) {
		t.Helper()
		b, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		var fields struct {
			GlobalFiles []string `json:"global_files"`
		}
		if err := json.Unmarshal(b, &fields); err != nil {
			t.Fatal(err)
		}
		return b, fields.GlobalFiles
	}
	file := failedTargetsFile(w.in)
	b, got := globalFiles(t, file)
	if want := []string{".github/actions/setup-bazel/downloader.cfg", "bazel/deps.lock.json", "tool.pin", "tools/cred.sh"}; !slices.Equal(got, want) {
		t.Fatalf("global files %q, want %q", got, want)
	}
	for _, name := range []string{"downloader.cfg", "cred.sh", "tool.pin", "deps.lock.json", "go.mod"} {
		if !slices.Contains(file.GlobalNames, name) {
			t.Errorf("global names %q omit %s, which a reader of global names alone needs", file.GlobalNames, name)
		}
	}
	for _, tc := range []struct {
		changed string
		verdict mergebot.CauseVerdict
	}{
		{"tool.pin", mergebot.CauseLeaves},
		{"b/tool.pin", mergebot.CauseLands},
		{".github/actions/setup-bazel/downloader.cfg", mergebot.CauseLeaves},
		{"docs/downloader.cfg", mergebot.CauseLands},
		{"third_party/go.mod", mergebot.CauseLeaves},
		{"b/go.mod", mergebot.CauseLeaves},
	} {
		cause := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}}, []mergebot.MemberChange{{Number: 7, Files: []string{tc.changed}}})
		if verdict, _ := cause.Verdict(); verdict != tc.verdict {
			t.Errorf("a failed test and a change to %s: %s, want %s (%+v)", tc.changed, verdict, tc.verdict, cause)
		}
	}
	rewrite(t, w.in.verdict, `{"outcome":"FAIL","complete":true,"reasons":[],`,
		`{"outcome":"FAIL","complete":false,"reasons":["BuildFinished exit 32"],"infrastructure_exit":32,`)
	rewrite(t, w.in.verdict, `{"label":"//a:a_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"],"status":"FAILED"}`,
		`{"label":"//a:a_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"}`)
	b, _ = globalFiles(t, failedTargetsFile(w.in))
	for _, tc := range []struct {
		changed string
		verdict mergebot.CauseVerdict
	}{
		{".github/actions/setup-bazel/downloader.cfg", mergebot.CauseSplits},
		{"docs/downloader.cfg", mergebot.CauseRunsAgain},
		{"docs/cred.sh", mergebot.CauseRunsAgain},
		{"b/go.mod", mergebot.CauseSplits},
	} {
		cause := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}},
			[]mergebot.MemberChange{{Number: 6, Files: []string{"b/b.go"}}, {Number: 7, Files: []string{tc.changed}}})
		if verdict, _ := cause.Verdict(); verdict != tc.verdict {
			t.Errorf("a change to %s beside exit 32: %s, want %s (%+v)", tc.changed, verdict, tc.verdict, cause)
		}
	}
}

// A member that deletes a file the job runs is a possible cause of a build-service exit, as one
// that edits it is: a script that another script still names, and a source file of a tool.
func TestDeletingAFileTheJobRunsIsAPossibleCauseOfAServiceExit(t *testing.T) {
	t.Parallel()
	w := newLegWorkspace(t)
	scripts := filepath.Join(w.in.workspace, ".github/scripts")
	if err := os.MkdirAll(scripts, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scripts, "part.sh"), []byte("bash .github/scripts/setup.sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inventory, err := executedByCommand(w.in.workspace, []string{".github/scripts/part.sh"})
	if err != nil {
		t.Fatal(err)
	}
	inventory.Tools = []string{"//tools:x"}
	b, err := json.Marshal(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.in.executed, b, 0o644); err != nil {
		t.Fatal(err)
	}
	file := failedTargetsFile(w.in)
	file.Infrastructure, file.InfrastructureExit = "Bazel exited 36, none of 0, 1 and 3", 36
	file.Targets, file.LegDefects = nil, &[]string{"the verdict names no failed target"}
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		change mergebot.MemberChange
		want   mergebot.CauseVerdict
	}{
		{mergebot.MemberChange{Number: 1, Removed: []string{".github/scripts/setup.sh"}}, mergebot.CauseSplits},
		{mergebot.MemberChange{Number: 1, Removed: []string{"tools/helper.go"}}, mergebot.CauseSplits},
		{mergebot.MemberChange{Number: 1, Removed: []string{"docs/old.md"}}, mergebot.CauseRunsAgain},
	} {
		got, _ := mergebot.FindCause([]mergebot.FailedJob{{Name: "bazel", Evidence: mergebot.DecodeFailedTargets(data)}}, []mergebot.MemberChange{tc.change}).Verdict()
		if got != tc.want {
			t.Errorf("a member that deletes %s: %s, want %s (executed files %v)", tc.change.Removed[0], got, tc.want, file.ExecutedFiles)
		}
	}
}

// The file names the files the job runs only where the checkout holds each file that
// ci-executed.json lists. A name that the scan found in a script and the checkout does not hold
// is a file the job runs, so it is named too, and it is no input of a failed target.
func TestFailedTargetsNamesTheFilesTheJobRunsOnlyWhereTheCheckoutHoldsThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, executed string
		want           []string
	}{
		{"every listed file is in the checkout", `{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":["//tools:x"]}`,
			[]string{".github/workflows/ci.yaml", "tools/BUILD.bazel", "tools/x.go"}},
		{"a listed file is not in the checkout", `{"Files":[".github/workflows/ci.yaml",".github/scripts/gone.sh"],"Data":[],"Tools":["//tools:x"]}`, nil},
		{"a name the scan found is not in the checkout", `{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":["//tools:x"],"Missing":[".github/scripts/gone.sh"]}`,
			[]string{".github/scripts/gone.sh", ".github/workflows/ci.yaml", "tools/BUILD.bazel", "tools/x.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLegWorkspace(t)
			if err := os.WriteFile(w.in.executed, []byte(tc.executed), 0o644); err != nil {
				t.Fatal(err)
			}
			file := failedTargetsFile(w.in)
			switch {
			case tc.want == nil && file.ExecutedFiles != nil:
				t.Fatalf("executed files %q, want none", *file.ExecutedFiles)
			case tc.want != nil && (file.ExecutedFiles == nil || !slices.Equal(*file.ExecutedFiles, tc.want)):
				t.Fatalf("executed files %v, want %q", file.ExecutedFiles, tc.want)
			}
			if tc.want == nil {
				return
			}
			if len(file.Targets) != 1 || !file.Complete {
				t.Fatalf("targets %+v, complete %t (%s), want //a:a_test and a complete file", file.Targets, file.Complete, file.Reason)
			}
			if slices.Contains(file.Targets[0].Inputs, ".github/scripts/gone.sh") {
				t.Fatalf("inputs of //a:a_test %q hold the name the checkout does not hold", file.Targets[0].Inputs)
			}
		})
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
// change reaches it through what did not read: the file leaves the target out, counts it in
// failed_targets_left_out and is not complete, so the group splits rather than removing the wrong
// member. Every rule reads its own BUILD file, so a query that does not name the BUILD file of the
// target's package, such as one that names the target alone, did not read whole either.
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
		{"the query names the target alone", func(t *testing.T, w legWorkspace) {
			if err := os.WriteFile(filepath.Join(w.in.inputs, "1.txt"), []byte("//a:a_test\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "tools/x.go", "a/a_test.sh", "the query of //a:a_test names no BUILD file of its package"},
		{"the query names another package's BUILD file alone", func(t *testing.T, w legWorkspace) {
			if err := os.WriteFile(filepath.Join(w.in.inputs, "1.txt"), []byte("//a:a_test\n//b:BUILD.bazel\n//a:a_test.sh\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "a/a_test.sh", "a/BUILD.bazel", "the query of //a:a_test names no BUILD file of its package"},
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
			var fields struct {
				LeftOut *int `json:"failed_targets_left_out"`
			}
			if err := json.Unmarshal(b, &fields); err != nil || fields.LeftOut == nil || *fields.LeftOut != 1 {
				t.Fatalf("failed_targets_left_out %v (%v), want 1", fields.LeftOut, err)
			}
			members := []mergebot.MemberChange{{Number: 1, Files: []string{tc.read}}, {Number: 2, Files: []string{tc.unread}}}
			if verdict, leave := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}}, members).Verdict(); verdict != mergebot.CauseSplits {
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
			if verdict, leave := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}}, members).Verdict(); verdict != mergebot.CauseLeaves || !slices.Equal(leave, []int{1}) {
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
		var fields struct {
			LeftOut *int `json:"failed_targets_left_out"`
		}
		if err := json.Unmarshal(data, &fields); err != nil || fields.LeftOut == nil || *fields.LeftOut != len(smallest)-k {
			t.Fatalf("limit %d: failed_targets_left_out %v (%v), want %d, the targets the cut left out", limit, fields.LeftOut, err, len(smallest)-k)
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

func TestFailedTargetsLimitedDiscardsRecordsBeforeTargets(t *testing.T) {
	t.Parallel()
	noLegDefects := []string{}
	file := mergebot.FailedTargetsFile{
		Version: 2, Complete: true, BazelOptions: []string{"--cpu=k8"}, LegDefects: &noLegDefects,
		GlobalNames: []string{"MODULE.bazel"}, Packages: []string{"", "a", "b", "c", "d"},
	}
	for _, pkg := range []string{"a", "b", "c", "d"} {
		file.Targets = append(file.Targets, mergebot.FailedTarget{
			Label: "//" + pkg + ":test", Status: "FAILED", Inputs: []string{pkg + "/BUILD.bazel"}, WholeTree: true,
		})
	}
	want, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	log := strings.Repeat("x", failedTargetLogLimit)
	for i := range file.Targets {
		file.Targets[i].Records = []string{log}
		file.Targets[i].NamedPaths = file.Targets[i].Inputs
	}
	data, got, err := limited(file, mergebotgithub.FailedTargetsLimit)
	if err != nil || len(data)+1 > mergebotgithub.FailedTargetsLimit || !bytes.Equal(data, want) {
		t.Fatalf("optional evidence displaced target fields: complete %t, %d targets, reason %q, %d bytes, error %v", got.Complete, len(got.Targets), got.Reason, len(data), err)
	}
	if len(file.Targets[0].Records) != 1 || len(file.Targets[0].NamedPaths) != 1 {
		t.Fatal("limiting the written file changed its input")
	}
}

func TestFailedTargetsLimitedDropsOptionalEvidenceBeforeTargets(t *testing.T) {
	t.Parallel()
	plain := mergebot.FailedTargetsFile{
		Version: 2, Complete: false, Reason: "//a:test can read a state no input shows (external)",
		GlobalNames: []string{"MODULE.bazel"}, Packages: []string{"", "a"},
		Targets: []mergebot.FailedTarget{{Label: "//a:test", Status: "FAILED", Inputs: []string{"a/BUILD.bazel"}}},
	}
	want, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	file := plain
	file.Targets = slices.Clone(plain.Targets)
	noLegDefects := []string{}
	file.LegDefects = &noLegDefects
	file.BazelOptions = []string{"--cpu=k8"}
	file.ExecutedFiles = &[]string{".github/workflows/ci.yaml"}
	file.Targets[0].WholeTree = true
	file.Targets[0].Defects = []string{"external"}
	data, got, err := limited(file, len(want)+1)
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("the file without optional evidence fits: got %d targets, complete %t, reason %q, error %v", len(got.Targets), got.Complete, got.Reason, err)
	}
}

func TestFailedTargetsLimitedDropsTheExecutedFilesFirst(t *testing.T) {
	t.Parallel()
	noLegDefects := []string{}
	file := mergebot.FailedTargetsFile{
		Version: 2, Complete: true, BazelOptions: []string{"--cpu=k8"}, LegDefects: &noLegDefects,
		GlobalNames: []string{"MODULE.bazel"}, Packages: []string{"", "a"},
		Targets: []mergebot.FailedTarget{{
			Label: "//a:test", Status: "FAILED", Inputs: []string{"a/BUILD.bazel"}, WholeTree: true,
			Records: []string{"a failure record"}, NamedPaths: []string{"a/BUILD.bazel"}, Defects: []string{"external"},
		}},
	}
	want, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	executed := make([]string, 200)
	for i := range executed {
		executed[i] = fmt.Sprintf(".github/scripts/step-%03d.sh", i)
	}
	file.ExecutedFiles = &executed
	data, got, err := limited(file, len(want)+1)
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("the file without its executed files fits: got %s, complete %t, reason %q, error %v", data, got.Complete, got.Reason, err)
	}
}

// The reader refuses a file past mergebotgithub.FailedTargetsLimit and holds the run as a read error
// it retries. Past the limit the file keeps whole the failed targets whose entries are smallest that
// fit, as compact JSON, and is not complete: the reader still reads it, and no group lands on it.
func TestFailedTargetsCapsTheFileBelowTheReadersLimit(t *testing.T) {
	t.Parallel()
	w := newLegWorkspace(t)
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
	if cause := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}}, []mergebot.MemberChange{{Number: 1, Files: []string{"a/BUILD.bazel"}}}); cause.Unknown != "" {
		t.Fatalf("the reader does not read the file: %s", cause.Unknown)
	}
}

// A target that failed to build carries the verdict's failure class and log line into the file,
// with whether its class is infrastructure: every class but the action's own error,
// spawn.NON_ZERO_EXIT. Of these, only a fault of the remote cache names no member: Bazel 8.9.0
// gives spawn.REMOTE_CACHE_EVICTED when it cannot fetch a blob the cache lost
// (AbstractSpawnStrategy, ActionExecutionFunction), but also when it cannot write a parameter file
// whose name the rule's BUILD file decides (RemoteActionInputFetcher), execution.ACTION_INPUT_LOST
// for an input the cache lost (LostInputsExecException), and
// actionRewinding.LOST_INPUT_TOO_MANY_TIMES when the same input is lost again after rewinding
// (ActionRewindStrategy). Each is read with its log line kept, so a stderr that reads like an
// error still names no member where no member reaches the target. Where a member changes its BUILD
// file or an input, the cache's eviction is an unknown cause, and a lost input gives its job no
// result, so the run goes again. Every other class is one an action's
// own work can cause: a persistent worker that gave no response or could not be borrowed (an
// undeclared flagfile), one that could not be prepared or prefetched, an I/O error of the spawn or
// of reading its input, a failed Docker command, a timeout, a lack of memory and a class Bazel
// 8.9.0 does not name. A test that failed carries none. The reader names the member a compile
// error reaches.
//
// One rule decides the mark for the whole verdict (legInfrastructure), and the table holds every
// path by which a failure that names no member reaches the reader: an exit of none of 0, 1 and 3,
// an infrastructure class, no class, no log line, such a target that the writer leaves out for
// inputs that did not read whole, one that the cut to the reader's size drops, a spawn a signal
// ended (exit 128 or more), a run during which the kernel's out-of-memory killer ended a process,
// on the machine's count or the job cgroup's, as when it kills the compiler that rules_go's
// builder runs and the builder exits 1, and a run whose two counts did not read, or whose counts'
// file is missing, so that such a kill cannot be ruled out. In each, a failed test //b:b_test that
// #8 alone reaches stays in the file, and #7 reaches //a:a_test, so each is an unknown cause for
// the group. A class of the build service's own fault names no member where no member reaches it,
// so #8 alone leaves, and a group whose members reach no failed target merges. An exit of the
// build service, which the file keeps as its exit, has no result where no member reaches a failed
// target, also beside the cache's eviction, so the run goes again with no departure; but where the
// writer left the eviction's target out, for inputs that did not read whole or to fit the reader's
// size, no member can be shown not to reach it, so the exit is an unknown cause. Every other path
// is an unknown cause, for the group, for #8 alone and for a member that reaches no failed target,
// so no member leaves: a class an action's own work can cause, such as a timeout or a lack of
// memory, and an exit of 2, a bad option. The controls, a compile error with its log line, with the
// counts unchanged or with one of them unread and the other unchanged, and two failed tests beside
// a kill or beside unread counts, which R5 leaves to the members they reach, name #7 and #8, and the
// file records an unread count as null, never as 0.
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
	cause := func(t *testing.T, file mergebot.FailedTargetsFile, members ...mergebot.MemberChange) mergebot.Cause {
		t.Helper()
		b, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		return mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}}, members)
	}
	group := []mergebot.MemberChange{{Number: 7, Files: []string{"a/a_test.sh"}}, {Number: 8, Files: []string{"c/c.go"}}}
	own := built(t, "spawn.NON_ZERO_EXIT")
	if target := own.Targets[0]; target.Class != "spawn.NON_ZERO_EXIT" || target.Log != line || target.Infrastructure {
		t.Fatalf("target %+v, want class spawn.NON_ZERO_EXIT and its log line, not infrastructure", target)
	}
	if verdict, leave := cause(t, own, group...).Verdict(); verdict != mergebot.CauseLeaves || !slices.Equal(leave, []int{7}) {
		t.Fatalf("a compile error: %s leaving %v, want #7 to leave", verdict, leave)
	}
	for _, class := range []string{"spawn.REMOTE_CACHE_EVICTED", "execution.ACTION_INPUT_LOST", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES"} {
		infra := built(t, class)
		if target := infra.Targets[0]; target.Class != class || target.Log != line || !target.Infrastructure {
			t.Fatalf("target %+v, want class %s, its log line and infrastructure", target, class)
		}
		c := cause(t, infra, group[1])
		if verdict, leave := c.Verdict(); c.Unknown != "" || verdict != mergebot.CauseLands || len(leave) != 0 {
			t.Errorf("%s that no member reaches: %s leaving %v (unknown %q), want the build service's fault to name no member and the group to merge", class, verdict, leave, c.Unknown)
		}
		for _, reach := range []mergebot.MemberChange{{Number: 7, Files: []string{"a/BUILD.bazel"}}, group[0]} {
			c := cause(t, infra, reach, group[1])
			verdict, leave := c.Verdict()
			if class != "spawn.REMOTE_CACHE_EVICTED" {
				if c.Unknown != "" || len(c.NoResult) != 1 || verdict != mergebot.CauseRunsAgain || len(leave) != 0 {
					t.Errorf("%s that #7 reaches by %s: %s leaving %v (unknown %q, no result %v), want no result for the job and the run to go again", class, reach.Files[0], verdict, leave, c.Unknown, c.NoResult)
				}
				continue
			}
			if !strings.Contains(c.Unknown, class) || verdict != mergebot.CauseSplits || len(leave) != 0 {
				t.Errorf("%s that #7 reaches by %s: %s leaving %v (unknown %q), want an unknown cause that splits", class, reach.Files[0], verdict, leave, c.Unknown)
			}
		}
	}
	for _, class := range []string{"worker.NO_RESPONSE", "worker.BORROW_FAILURE", "worker.PREPARE_FAILURE", "worker.PREFETCH_FAILURE",
		"spawn.EXEC_IO_EXCEPTION", "execution.ACTION_INPUT_READ_IO_EXCEPTION", "sandbox.DOCKER_COMMAND_FAILURE",
		"spawn.OUT_OF_MEMORY", "spawn.TIMEOUT", "spawn.A_CODE_BAZEL_ADDS_LATER"} {
		infra := built(t, class)
		if target := infra.Targets[0]; target.Class != class || target.Log != line || !target.Infrastructure {
			t.Fatalf("target %+v, want class %s, its log line and infrastructure", target, class)
		}
		for _, members := range [][]mergebot.MemberChange{group, group[1:]} {
			c := cause(t, infra, members...)
			if verdict, leave := c.Verdict(); c.Unknown == "" || verdict != mergebot.CauseSplits || len(leave) != 0 {
				t.Fatalf("%s: %s leaving %v (unknown %q), want an unknown cause that splits", class, verdict, leave, c.Unknown)
			}
		}
	}
	const unchanged = `{"machine":0,"cgroup":0}`
	paths := []struct {
		name      string
		failure   string
		exit      int32
		omit      bool
		cut       bool
		oom       string
		noOOM     bool
		mark      string
		kept      []string
		oomKills  string
		control   string
		verdict   mergebot.CauseVerdict
		leave     []int
		unreached mergebot.CauseVerdict
	}{
		{name: "an exit of none of 0, 1 and 3", exit: 36, mark: "Bazel exited 36, none of 0, 1 and 3", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged,
			unreached: mergebot.CauseRunsAgain},
		{name: "an exit of 2, a bad option", exit: 2, mark: "Bazel exited 2, none of 0, 1 and 3", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged},
		{name: "an infrastructure class", failure: `"spawn.REMOTE_CACHE_EVICTED","log":"` + line + `"`,
			mark: "//a:a_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged,
			verdict: mergebot.CauseLeaves, leave: []int{8}, unreached: mergebot.CauseLands},
		{name: "an action's timeout", failure: `"spawn.TIMEOUT","log":"` + line + `"`,
			mark: "//a:a_test failed to build for a cause of infrastructure (spawn.TIMEOUT)", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged},
		{name: "no class", failure: `"","log":"` + line + `"`, mark: "//a:a_test failed to build with no failure class", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged},
		{name: "no log line", failure: `"spawn.NON_ZERO_EXIT","log":""`, mark: "//a:a_test failed to build with no log (spawn.NON_ZERO_EXIT)", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged},
		{name: "left out by the writer", failure: `"spawn.NON_ZERO_EXIT","log":""`, omit: true,
			mark: "//a:a_test failed to build with no log (spawn.NON_ZERO_EXIT)", kept: []string{"//b:b_test"}, oomKills: unchanged},
		{name: "cut to the reader's size", failure: `"spawn.NON_ZERO_EXIT","log":""`, cut: true,
			mark: "//a:a_test failed to build with no log (spawn.NON_ZERO_EXIT)", kept: []string{"//b:b_test"}, oomKills: unchanged},
		{name: "an exit of the build service beside the cache's eviction", exit: 39, failure: `"spawn.REMOTE_CACHE_EVICTED","log":"` + line + `"`,
			mark: "Bazel exited 39, none of 0, 1 and 3", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged, unreached: mergebot.CauseRunsAgain},
		{name: "an exit of the build service beside the cache's eviction left out by the writer", exit: 39, failure: `"spawn.REMOTE_CACHE_EVICTED","log":"` + line + `"`,
			omit: true, mark: "Bazel exited 39, none of 0, 1 and 3", kept: []string{"//b:b_test"}, oomKills: unchanged},
		{name: "an exit of the build service beside the cache's eviction cut to the reader's size", exit: 39, failure: `"spawn.REMOTE_CACHE_EVICTED","log":"` + line + `"`,
			cut: true, mark: "Bazel exited 39, none of 0, 1 and 3", kept: []string{"//b:b_test"}, oomKills: unchanged},
		{name: "a spawn a signal ended", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":137`,
			mark: "//a:a_test failed to build when a signal ended it (signal 9, exit 137)", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged},
		{name: "an exit of 128 or more that no signal gives", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":255`,
			mark: "//a:a_test failed to build with exit 255, 128 or more, as a signal or a crash leaves it", kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged},
		{name: "the out-of-memory killer on the machine's count", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":1`,
			oom:  `{"vmstat":{"before":3,"after":4},"cgroup":{"before":0,"after":0}}`,
			mark: "the kernel's out-of-memory killer ended 1 process while the run lasted (/proc/vmstat oom_kill 3 to 4)", kept: []string{"//a:a_test", "//b:b_test"},
			oomKills: `{"machine":1,"cgroup":0}`},
		{name: "the out-of-memory killer on the job cgroup's count alone", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":1`,
			oom:  `{"vmstat":{"before":null,"after":null},"cgroup":{"before":0,"after":2}}`,
			mark: "the kernel's out-of-memory killer ended 2 processes while the run lasted (the job cgroup's memory.events oom_kill 0 to 2)", kept: []string{"//a:a_test", "//b:b_test"},
			oomKills: `{"machine":null,"cgroup":2}`},
		{name: "the out-of-memory counts unread", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":1`,
			oom:  `{"vmstat":{"before":null,"after":7},"cgroup":{"before":null,"after":null}}`,
			mark: "the kernel's out-of-memory kill counts did not read before and after the run, so a kill during it cannot be ruled out", kept: []string{"//a:a_test", "//b:b_test"},
			oomKills: `{"machine":null,"cgroup":null}`},
		{name: "the out-of-memory counts' file missing", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":1`, noOOM: true,
			mark: "the kernel's out-of-memory kill counts did not read before and after the run, so a kill during it cannot be ruled out", kept: []string{"//a:a_test", "//b:b_test"},
			oomKills: `{"machine":null,"cgroup":null}`},
		{name: "control: the action's own error", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":1`, kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged},
		{name: "control: the machine's count unchanged, the job cgroup's unread", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":1`,
			oom: `{"vmstat":{"before":3,"after":3},"cgroup":{"before":null,"after":null}}`, kept: []string{"//a:a_test", "//b:b_test"}, oomKills: `{"machine":0,"cgroup":null}`},
		{name: "control: a kill beside failed tests alone", oom: `{"vmstat":{"before":3,"after":4},"cgroup":{"before":0,"after":0}}`,
			kept: []string{"//a:a_test", "//b:b_test"}, oomKills: `{"machine":1,"cgroup":0}`},
		{name: "control: the counts unread beside failed tests alone", oom: `{"vmstat":{"before":null,"after":null},"cgroup":{"before":null,"after":null}}`,
			kept: []string{"//a:a_test", "//b:b_test"}, oomKills: `{"machine":null,"cgroup":null}`},
		{name: "control: the planted kill did not run, the counts unchanged as read", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":1`,
			oom:  `{"vmstat":{"before":3,"after":3},"cgroup":{"before":0,"after":0},"control":"not_run (exit 1)"}`,
			kept: []string{"//a:a_test", "//b:b_test"}, oomKills: unchanged, control: "not_run (exit 1)"},
		{name: "the planted kill did not run, and a count rose as read", failure: `"spawn.NON_ZERO_EXIT","log":"` + line + `","exit":1`,
			oom:  `{"vmstat":{"before":3,"after":4},"cgroup":{"before":0,"after":0},"control":"not_run (exit 1)"}`,
			mark: "the kernel's out-of-memory killer ended 1 process while the run lasted (/proc/vmstat oom_kill 3 to 4)", kept: []string{"//a:a_test", "//b:b_test"},
			oomKills: `{"machine":1,"cgroup":0}`, control: "not_run (exit 1)"},
	}
	members := []mergebot.MemberChange{{Number: 7, Files: []string{"a/a_test.sh"}}, {Number: 8, Files: []string{"b/BUILD.bazel"}}}
	for _, tc := range paths {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLegWorkspace(t)
			rewrite(t, w.in.verdict, `{"label":"//b:b_test","outcome":"PASS","complete":true,"reasons":[],"status":"PASSED"}`,
				`{"label":"//b:b_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"],"status":"FAILED"}`)
			if err := os.WriteFile(filepath.Join(w.in.inputs, "2.txt"), []byte("//b:b_test\n//b:BUILD.bazel\n//b:real.txt\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			rules, err := os.OpenFile(w.in.rules, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = rules.WriteString(`{"type":"RULE","rule":{"name":"//b:b_test","ruleClass":"sh_test","attribute":[{"name":"tags","stringListValue":[]},{"name":"local","type":"BOOLEAN","booleanValue":false}]}}` + "\n")
			if cerr := rules.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.failure != "" {
				rewrite(t, w.in.verdict, `"reasons":["TestSummary reports FAILED"],"status":"FAILED"}]`,
					`"reasons":["TargetCompleted aspect \"\" reports a failed target build"],"status":"FAILED_TO_BUILD","failure":{"class":`+tc.failure+`}}]`)
			}
			if tc.exit != 0 {
				rewrite(t, w.in.verdict, `{"outcome":"FAIL","complete":true,"reasons":[],`,
					fmt.Sprintf(`{"outcome":"FAIL","complete":false,"reasons":["BuildFinished exit %d"],"infrastructure_exit":%d,`, tc.exit, tc.exit))
			}
			if tc.omit {
				if err := os.Remove(filepath.Join(w.in.inputs, "1.txt")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.noOOM {
				if err := os.Remove(w.in.oomKills); err != nil {
					t.Fatal(err)
				}
			}
			if tc.oom != "" {
				if err := os.WriteFile(w.in.oomKills, []byte(tc.oom+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			file := failedTargetsFile(w.in)
			if tc.cut {
				whole, err := json.Marshal(file)
				if err != nil {
					t.Fatal(err)
				}
				for limit := len(whole); len(file.Targets) != 1; limit-- {
					if _, file, err = limited(file, limit); err != nil {
						t.Fatal(err)
					}
				}
			}
			var kept []string
			for _, target := range file.Targets {
				kept = append(kept, target.Label)
			}
			oomKills, err := json.Marshal(file.OOMKills)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(kept, tc.kept) || file.Infrastructure != tc.mark || file.InfrastructureExit != tc.exit || string(oomKills) != tc.oomKills || file.OOMControl != tc.control {
				t.Fatalf("the file keeps %q, has the mark %q, the exit %d, oom_kills %s and oom_control %q; want %q, %q, %d, %s and %q (%s)",
					kept, file.Infrastructure, file.InfrastructureExit, oomKills, file.OOMControl, tc.kept, tc.mark, tc.exit, tc.oomKills, tc.control, file.Reason)
			}
			b, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			jobs := []mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(b)}}
			group, alone := mergebot.FindCause(jobs, members), mergebot.FindCause(jobs, members[1:])
			none := mergebot.FindCause(jobs, []mergebot.MemberChange{{Number: 9, Files: []string{"c/c.go"}}})
			verdict, leave := group.Verdict()
			if tc.mark == "" {
				if group.Unknown != "" || verdict != mergebot.CauseLeaves || !slices.Equal(leave, []int{7, 8}) {
					t.Fatalf("the control: %s leaving %v (unknown %q), want #7 and #8 to leave", verdict, leave, group.Unknown)
				}
				return
			}
			if group.Unknown == "" || verdict != mergebot.CauseSplits || len(leave) != 0 {
				t.Fatalf("%s leaving %v (unknown %q); want an unknown cause for the group, whose #7 reaches //a:a_test, and no member to leave", verdict, leave, group.Unknown)
			}
			aloneVerdict, aloneLeave := alone.Verdict()
			if tc.verdict == "" && alone.Unknown == "" || tc.verdict != "" && (alone.Unknown != "" || aloneVerdict != tc.verdict || !slices.Equal(aloneLeave, tc.leave)) {
				t.Fatalf("#8 alone %s leaving %v (unknown %q); want %q leaving %v, or an unknown cause for none", aloneVerdict, aloneLeave, alone.Unknown, tc.verdict, tc.leave)
			}
			noneVerdict, noneLeave := none.Verdict()
			if tc.unreached == "" && none.Unknown == "" || tc.unreached != "" && (none.Unknown != "" || noneVerdict != tc.unreached || len(noneLeave) != 0) {
				t.Fatalf("#9 alone, which reaches no failed target: %s leaving %v (unknown %q); want %q, or an unknown cause for none", noneVerdict, noneLeave, none.Unknown, tc.unreached)
			}
		})
	}
	file := failedTargetsFile(newLegWorkspace(t).in)
	if target := file.Targets[0]; target.Class != "" || target.Log != "" || target.Infrastructure || file.Infrastructure != "" {
		t.Fatalf("a failed test %+v (file mark %q) carries a build failure's class, log line or mark", target, file.Infrastructure)
	}
}
