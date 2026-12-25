package writerhold

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/heldpulumi"
	"github.com/sjawhar/envoy/testexec"
)

// fakePulumiScript keeps each run's arguments, environment and commit, copies plan.json to where
// --save-plan says, and prints `pulumi <command> ran`. A command named in fail exits 1.
const fakePulumiScript = `#!/bin/sh
set -eu
home=$(dirname "$0")
command=$1
if [ "$command" = version ]; then
  cat "$home/version"
  exit
fi
run="$home/runs/$(($(ls "$home/runs" | wc -l)))"
mkdir "$run"
printf '%s\n' "$@" > "$run/args"
env > "$run/env"
git rev-parse HEAD > "$run/commit"
while [ $# -gt 0 ]; do
  if [ "$1" = --save-plan ]; then cp "$home/plan.json" "$2"; fi
  shift
done
echo "pulumi $command ran"
if grep -qx "$command" "$home/fail"; then exit 1; fi
`

// fakePulumi is a Pulumi CLI on PATH that changes nothing, and the clean checkout of a program for
// it.
type fakePulumi struct {
	t *testing.T
	// home holds the CLI, and root is the checkout, whose envoy-cluster/ is the program.
	home, root, credentials string
}

type pulumiRun struct {
	args, env []string
	commit    string
}

func newFakePulumi(t *testing.T) *fakePulumi {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "")
			require.NoError(t, os.Unsetenv(name))
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	f := &fakePulumi{t: t, home: t.TempDir(), root: t.TempDir()}
	f.credentials = filepath.Join(f.home, "applier.json")
	require.NoError(t, os.Mkdir(filepath.Join(f.home, "runs"), 0o700))
	require.NoError(t, testexec.WriteFile(filepath.Join(f.home, "pulumi"), []byte(fakePulumiScript), 0o700))
	t.Setenv("PATH", f.home+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.write("version", "v"+heldpulumi.CLIVersion+"\n")
	f.write("plan.json", `{"manifest":{"version":"v`+heldpulumi.CLIVersion+`"},"resourcePlans":{}}`)
	f.write("fail", "")
	f.write("applier.json", "{}")
	require.NoError(t, os.Mkdir(filepath.Join(f.root, "envoy-cluster"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(f.root, "envoy-cluster", "Pulumi.yaml"), []byte("name: envoy-cluster\nruntime: yaml\n"), 0o600))
	f.git("init", "-q")
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "a reviewed change")
	return f
}

func (f *fakePulumi) write(name, text string) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(filepath.Join(f.home, name), []byte(text), 0o600))
}

func (f *fakePulumi) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=ACME CI", "-c", "user.email=ci@example.com"}, args...)...)
	cmd.Dir = f.root
	out, err := cmd.CombinedOutput()
	require.NoError(f.t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// form is the form in which the command makes the apply, of f's program to the stack prod.
func (f *fakePulumi) form() []string {
	return []string{"--program-dir", filepath.Join(f.root, "envoy-cluster"), "--stack", "prod", "--applier-credentials", f.credentials}
}

// runs are the CLI's runs in order, but of `pulumi version`.
func (f *fakePulumi) runs() []pulumiRun {
	f.t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.home, "runs"))
	require.NoError(f.t, err)
	runs := make([]pulumiRun, len(entries))
	for i := range runs {
		lines := func(name string) []string {
			text, err := os.ReadFile(filepath.Join(f.home, "runs", strconv.Itoa(i), name))
			require.NoError(f.t, err)
			return strings.Split(strings.TrimSpace(string(text)), "\n")
		}
		runs[i] = pulumiRun{args: lines("args"), env: lines("env"), commit: lines("commit")[0]}
	}
	return runs
}

// requireApplied requires one preview and then one apply of its plan, both of the stack prod at the
// checkout's commit, which leave the checkout with no new file.
func (f *fakePulumi) requireApplied() {
	f.t.Helper()
	runs := f.runs()
	require.Len(f.t, runs, 2)
	plan := func(run pulumiRun, flag string) string {
		at := slices.Index(run.args, flag)
		require.GreaterOrEqual(f.t, at, 0, "%v", run.args)
		return run.args[at+1]
	}
	require.Equal(f.t, "preview", runs[0].args[0])
	require.Equal(f.t, "up", runs[1].args[0])
	require.Equal(f.t, plan(runs[0], "--save-plan"), plan(runs[1], "--plan"))
	for _, run := range runs {
		require.Equal(f.t, f.git("rev-parse", "HEAD"), run.commit)
		require.Equal(f.t, "prod", plan(run, "--stack"))
		require.Contains(f.t, run.env, heldpulumi.CensusCredentials+"="+f.credentials)
	}
	require.Empty(f.t, f.git("status", "--porcelain", "--ignored"))
}

// What the command's own apply needs is checked before its hold: a Pulumi CLI of another version, a
// checkout with a change and a credentials file that is not there each refuse the run, which then
// runs nothing on the stack.
//
// Control: a command that opens its program once its hold has ended.
func TestAnApplysProgramIsCheckedBeforeTheHold(t *testing.T) {
	for name, c := range map[string]struct {
		fault func(*testing.T, *fakePulumi)
		want  string
	}{
		"another CLI version": {func(_ *testing.T, f *fakePulumi) { f.write("version", "v3.0.0\n") }, "the pulumi on PATH: version"},
		"a changed checkout": {func(t *testing.T, f *fakePulumi) {
			require.NoError(t, os.WriteFile(filepath.Join(f.root, "plan.json"), []byte("{}"), 0o600))
		}, "the checkout of --program-dir has changes"},
		"no credentials file": {func(t *testing.T, f *fakePulumi) { require.NoError(t, os.Remove(f.credentials)) }, "--applier-credentials: "},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakePulumi(t)
			c.fault(t, f)
			code, _, stderr := runStreams(idleDeps(), slices.Concat([]string{wordLanes, "--lanes", "--reason", "r", "--nats", "nats://127.0.0.1:1",
				"--probe-token-file", "/dev/null", authFloorInput, floorCommit}, f.form(), commonArgs)...)
			require.Equal(t, 1, code)
			require.Contains(t, stderr, c.want)
			require.Empty(t, f.runs())
		})
	}
}

// The apply that the caller owes is one line: the commit, the stack and each of the operation's own
// variables, by name.
func TestTheOwedApplyIsOneLine(t *testing.T) {
	form := applyForm{byCaller: true, stack: "staging", commit: floorCommit}
	for want, inputs := range map[string]map[string]string{
		"OWED apply commit=" + floorCommit + " stack=staging\n":         nil,
		"OWED apply commit=" + floorCommit + " stack=staging A=1 B=2\n": {"B": "2", "A": "1"},
	} {
		var stdout bytes.Buffer
		require.NoError(t, form.printOwed(&stdout, inputs))
		require.Equal(t, want, stdout.String())
	}
}
