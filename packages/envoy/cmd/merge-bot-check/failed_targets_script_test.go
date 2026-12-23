package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/testexec"
)

// These tests run .github/scripts/leg-failed-targets.sh, the leg's step that writes the failed-target
// file, in a scratch checkout of a group whose tree does not compile, then read the file as the
// merge bot does (mergebot.FindCause). Staging run 51114548132 is the case: a member's change broke
// the compile of packages/envoy/internal/bus, which merge-bot-check depends on, and a merge-bot-check
// built from the tree under test could not be built to write the file, so the bot had no cause.
//
// The group's base defines envelopeMsgID in packages/envoy/internal/bus/msgid.go and uses it in
// nats.go. The stand-in Bazel answers the script's queries and, for `bazel run` of merge-bot-check,
// builds as Bazel would: it fails, with the compile error, in a workspace whose msgid.go no longer
// defines the symbol, and otherwise records the directory it ran in and the arguments it would run
// merge-bot-check with. The test then runs merge-bot-check failed-targets on those arguments here,
// so the file is the one the leg would upload.

// The fixture's packages/envoy/internal/bus at the group's base, where nats.go uses the symbol that
// msgid.go defines; the compile error of that package once the definition is gone, as rules_go
// reports it; and the failed target whose build reaches it.
const (
	scriptBusUse        = "package bus\n\nfunc header() string { return envelopeMsgID }\n"
	scriptBusDefinition = "package bus\n\nconst envelopeMsgID = \"Nats-Msg-Id\"\n"
	scriptCompileError  = "packages/envoy/internal/bus/nats.go:3:35: undefined: envelopeMsgID"
	scriptFailedTarget  = "//packages/envoy/internal/bus:bus_test"
)

// scriptBazel is the stand-in Bazel. It logs each call and the directory it runs in to $STUB_LOG.
const scriptBazel = `#!/usr/bin/env bash
set -euo pipefail
printf '%s in %s\n' "$*" "$PWD" >> "$STUB_LOG"
while [ "$#" -gt 0 ] && [ "${1#--}" != "$1" ]; do shift; done
command=$1
shift
case "$command" in
  query)
    file=
    for argument in "$@"; do
      case "$argument" in --query_file=*) file=${argument#*=} ;; esac
    done
    query=$(< "$file")
    case " $* " in
      *" --output=streamed_jsonproto "*)
        printf '%s\n' '{"type":"RULE","rule":{"name":"` + scriptFailedTarget + `","ruleClass":"go_test","attribute":[{"name":"tags","stringListValue":[]},{"name":"local","type":"BOOLEAN","booleanValue":false}]}}'
        ;;
      *)
        case "$query" in
          *'"` + scriptFailedTarget + `"'*)
            printf '%s\n' //packages/envoy/internal/bus:BUILD.bazel //packages/envoy/internal/bus:msgid.go \
              //packages/envoy/internal/bus:nats.go //packages/envoy/internal/bus:nats_test.go
            ;;
          *) echo "stand-in bazel: no answer for the query $query" >&2; exit 2 ;;
        esac
        ;;
    esac
    ;;
  run)
    # Bazel builds merge-bot-check from the workspace it runs in, then runs it. merge-bot-check
    # depends on packages/envoy/internal/bus, so where msgid.go no longer defines the symbol nats.go
    # uses, the compile of that package fails, as rules_go's does, and nothing runs.
    if ! grep -q '^const envelopeMsgID ' packages/envoy/internal/bus/msgid.go; then
      echo "` + scriptCompileError + `" >&2
      echo "ERROR: Build did NOT complete successfully" >&2
      exit 1
    fi
    while [ "$1" != -- ]; do shift; done
    shift
    printf '%s\n' "$PWD" "$@" > "$STUB_RUN"
    ;;
  clean) ;;
  *) echo "stand-in bazel: no answer for $command" >&2; exit 2 ;;
esac
`

// scriptGit runs git in dir with no configuration of the machine's or the user's.
func scriptGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func scriptWrite(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// scriptMember is one pull request of the group: its number and the files it changes, each to the
// text given.
type scriptMember struct {
	number int
	files  map[string]string
}

// groupCause runs leg-failed-targets.sh over a group of members on the fixture's base, the group's
// tree checked out as the leg checks it out, its compile of packages/envoy/internal/bus failed in the
// verdict as Bazel reports it, and reads the file the leg would upload as the merge bot does. A leg
// that uploads no file is a failed job with no file (FailedJob's empty Evidence). It returns the
// cause and the script's stderr, and checks what the script leaves behind.
func groupCause(t *testing.T, members ...scriptMember) (mergebot.Cause, string) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("leg-failed-targets.sh runs jq, which is not on PATH: %v", err)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".github", "scripts", "leg-failed-targets.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// The script names the checkout by its working directory, so the path has no link in it.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(root, "checkout")
	for name, text := range map[string]string{
		"MODULE.bazel":                                   "module(name = \"fixture\")\n",
		".github/workflows/ci.yaml":                      "on: push\n",
		"packages/envoy/cmd/merge-bot-check/BUILD.bazel": "",
		"packages/envoy/cmd/merge-bot-check/main.go":     "package main\n",
		"packages/envoy/internal/bus/BUILD.bazel":        "",
		"packages/envoy/internal/bus/msgid.go":           scriptBusDefinition,
		"packages/envoy/internal/bus/nats.go":            scriptBusUse,
		"packages/envoy/internal/bus/nats_test.go":       "package bus\n",
		"packages/other/BUILD.bazel":                     "",
		"packages/other/other.go":                        "package other\n",
	} {
		scriptWrite(t, filepath.Join(checkout, name), text)
	}
	scriptGit(t, checkout, "init", "-q", "-b", "main")
	scriptGit(t, checkout, "add", "-A")
	scriptGit(t, checkout, "commit", "-q", "-m", "base")
	base := scriptGit(t, checkout, "rev-parse", "HEAD")
	var changes []mergebot.MemberChange
	for _, m := range members {
		change := mergebot.MemberChange{Number: m.number}
		for name, text := range m.files {
			scriptWrite(t, filepath.Join(checkout, name), text)
			change.Files = append(change.Files, name)
		}
		changes = append(changes, change)
	}
	scriptGit(t, checkout, "add", "-A")
	scriptGit(t, checkout, "commit", "-q", "-m", "the group")

	temp := t.TempDir()
	scriptWrite(t, filepath.Join(temp, "leg/ordinary/verdict.json"), `{"outcome":"FAIL","complete":true,"reasons":[],"deleted_packages":[],"targets":[
{"label":"`+scriptFailedTarget+`","outcome":"FAIL","complete":true,"reasons":["TargetComplete reports a failed build"],"status":"FAILED_TO_BUILD","failure":{"class":"spawn.NON_ZERO_EXIT","log":"`+scriptCompileError+`","exit":1}}]}`)
	// The counts of run 51114548132's leg: read, unchanged, in a job container with no systemd.
	scriptWrite(t, filepath.Join(temp, "leg/ordinary/oom-kills.json"), `{"vmstat":{"before":0,"after":0},"cgroup":{"before":0,"after":0},"control":"not_run (exit 127)"}`)
	scriptWrite(t, filepath.Join(temp, "ci-targets/ci-executed.json"), `{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":[]}`)
	scriptWrite(t, filepath.Join(temp, "runtime.bazelrc"), "test:ci --test_env=LEGION_SERVICE_IMAGES=v1\n")
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "bazel"), []byte(scriptBazel), 0o700); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(bin, "run.txt")
	log := filepath.Join(bin, "bazel.log")

	cmd := exec.Command("bash", script, "test-browser", "1", filepath.Join(temp, "runtime.bazelrc"))
	cmd.Dir = checkout
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "RUNNER_TEMP="+temp,
		"LEGION_BASE_SHA="+base, "STUB_LOG="+log, "STUB_RUN="+run, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"PWD="+checkout)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if out, err := cmd.Output(); err != nil {
		t.Logf("leg-failed-targets.sh: %v\nstdout:\n%s\nstderr:\n%s", err, out, stderr.String())
	}
	if worktrees := strings.Count(scriptGit(t, checkout, "worktree", "list", "--porcelain"), "worktree "); worktrees != 1 {
		t.Errorf("the script left %d worktrees of the checkout's repository, want the checkout alone", worktrees)
	}

	var file []byte
	if b, err := os.ReadFile(run); err == nil {
		recorded := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		dir, command := recorded[0], recorded[1:]
		if dir == checkout {
			t.Errorf("merge-bot-check was built from the tree under test, %s", dir)
		}
		if len(command) == 0 || command[0] != "failed-targets" {
			t.Fatalf("merge-bot-check runs %q, want failed-targets", command)
		}
		args := command[1:]
		if at := slices.Index(args, "--workspace"); at < 0 || at+1 >= len(args) || args[at+1] != checkout {
			t.Errorf("merge-bot-check failed-targets reads the workspace of %q, want the checkout %s", args, checkout)
		}
		var out, errOut bytes.Buffer
		if code := runFailedTargets(args, &out, &errOut); code != 0 {
			t.Fatalf("merge-bot-check failed-targets %q exited %d: %s", args, code, errOut.String())
		}
		if file, err = os.ReadFile(filepath.Join(temp, "leg-failed/failed-targets.json")); err != nil {
			t.Fatal(err)
		}
	}
	return mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.DecodeFailedTargets(file)}}, changes), stderr.String()
}

// The use is in the base, so the one member that removes the symbol's definition is the one whose
// change reaches the package that fails to build: it leaves, told the failed target and the compile
// error that names the package, and the member that changed another package stays.
func TestLegFailedTargetsNamesTheMemberWhoseChangeBrokeTheBuild(t *testing.T) {
	t.Parallel()
	cause, stderr := groupCause(t,
		scriptMember{number: 11, files: map[string]string{"packages/envoy/internal/bus/msgid.go": "package bus\n"}},
		scriptMember{number: 12, files: map[string]string{"packages/other/other.go": "package other\n\nconst changed = true\n"}})
	verdict, leave := cause.Verdict()
	if verdict != mergebot.CauseLeaves || !slices.Equal(leave, []int{11}) {
		t.Fatalf("verdict %s leaving %v, want #11 to leave alone; unknown: %q; leg-failed-targets.sh stderr:\n%s", verdict, leave, cause.Unknown, stderr)
	}
	if len(cause.Targets) != 1 {
		t.Fatalf("targets %+v, want %s alone", cause.Targets, scriptFailedTarget)
	}
	got := cause.Targets[0]
	if got.Label != scriptFailedTarget || got.Status != "FAILED_TO_BUILD" || !slices.Equal(got.Members, []int{11}) || got.Log != scriptCompileError {
		t.Fatalf("target %+v, want %s FAILED_TO_BUILD reached by #11 alone, with the log %q", got, scriptFailedTarget, scriptCompileError)
	}
}

// When both members reach the package that fails to build, one removing the definition and one
// adding a use, the file names both on the failed target, so the group splits and neither leaves
// alone.
func TestLegFailedTargetsSplitsWhenTwoMembersReachTheBrokenBuild(t *testing.T) {
	t.Parallel()
	cause, stderr := groupCause(t,
		scriptMember{number: 11, files: map[string]string{"packages/envoy/internal/bus/msgid.go": "package bus\n"}},
		scriptMember{number: 12, files: map[string]string{"packages/envoy/internal/bus/nats.go": scriptBusUse + "\nfunc id() string { return envelopeMsgID }\n"}})
	if verdict, leave := cause.Verdict(); verdict != mergebot.CauseSplits || len(leave) != 0 {
		t.Fatalf("verdict %s leaving %v, want the group to split with no member leaving alone", verdict, leave)
	}
	if cause.Unknown != "" || len(cause.Targets) != 1 || !slices.Equal(cause.Targets[0].Members, []int{11, 12}) {
		t.Fatalf("cause %+v, want %s reached by #11 and #12 from a file the leg wrote; leg-failed-targets.sh stderr:\n%s", cause, scriptFailedTarget, stderr)
	}
}
