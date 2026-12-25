package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// testWatchShimEnv holds, as JSON, the plan of a stand-in for a role's shim: the test binary
// started as `<binary> worker-shim <argv…>`, which `legion gh` and a watched git take for the shim
// above them, and which records the exact wait status of the one command it runs.
const testWatchShimEnv = "LEGION_TEST_WATCH_SHIM"

type watchShimPlan struct {
	// Stderr is the file the command's standard error goes to; "" leaves it the stand-in's own.
	Stderr string `json:"stderr"`
	PID    string `json:"pid"`
	Status string `json:"status"`
}

func watchShimStandIn(argv []string) int {
	var plan watchShimPlan
	if err := json.Unmarshal([]byte(os.Getenv(testWatchShimEnv)), &plan); err != nil || len(argv) == 0 {
		return 125
	}
	env := keepReceiptsInput(os.Environ())
	env = append(env, testGhShimPIDEnv+"="+strconv.Itoa(os.Getpid()))
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	if plan.Stderr != "" {
		file, err := os.OpenFile(plan.Stderr, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return 125
		}
		defer file.Close()
		cmd.Stderr = file
	}
	if err := cmd.Start(); err != nil {
		_ = os.WriteFile(plan.Status, []byte("start: "+err.Error()), 0o600)
		return 0
	}
	_ = os.WriteFile(plan.PID, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	_ = cmd.Wait()
	status, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
	_ = os.WriteFile(plan.Status, []byte(strconv.FormatUint(uint64(status), 10)), 0o600)
	return 0
}

// The stand-in for /usr/bin/git: it asks `legion git-credential` for acme/widgets' credential as
// git would, says FAKE_GIT_SAYS and exits 128; or says plain words and exits 7; or waits to be
// signalled, its own process, after it marks FAKE_GIT_READY.
const fakeGitBody = `case "${FAKE_GIT-}" in
refuse)
  printf 'protocol=https\nhost=github.com\npath=acme/widgets.git\n\n' | "$FAKE_GIT_LEGION" git-credential get >/dev/null || exit 9
  printf '%s\n' "$FAKE_GIT_SAYS" >&2
  exit 128 ;;
exit)
  printf 'fatal: plain words\n' >&2
  exit 7 ;;
wait)
  : >"$FAKE_GIT_READY"
  exec sleep 60 ;;
esac
exit 3
`

type watchFixture struct {
	t                         *testing.T
	dir, legion, git, wrapper string
	env                       []string
}

func newWatchFixture(t *testing.T, shebang bool) *watchFixture {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("a git is watched in a Linux pod alone")
	}
	f := &watchFixture{t: t, dir: t.TempDir(), legion: legionCopy(t)}
	body := fakeGitBody
	if shebang {
		body = "#!/bin/sh\n" + body
	}
	f.git = filepath.Join(f.dir, "real-git")
	if err := execfile.Write(f.git, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(filepath.Join("..", "..", "docker", "git"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(image)
	for from, to := range map[string]string{"real=/usr/bin/git\n": "real='" + f.git + "'\n", "legion=/opt/legion/bin/legion\n": "legion='" + f.legion + "'\n"} {
		if !strings.Contains(script, from) {
			t.Fatalf("docker/git holds no %q to repoint", from)
		}
		script = strings.Replace(script, from, to, 1)
	}
	f.wrapper = filepath.Join(f.dir, "git")
	if err := execfile.Write(f.wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	owners := t.TempDir()
	acme := filepath.Join(owners, "acme")
	if err := os.Mkdir(acme, 0o700); err != nil {
		t.Fatal(err)
	}
	writeQuotaFixtureHosts(t, acme, "101", "ghs_acme_fixture", "ghs_acme_fixture")
	f.env = append(append(os.Environ(), legionCopyEnviron()...), testMainEnv+"=1", testRoleStateEnv+"="+t.TempDir(),
		"LEGION_GH_OWNERS_DIR="+owners, "LEGION_ROLE=tester", "FAKE_GIT_LEGION="+f.legion)
	return f
}

type watchRun struct {
	status   syscall.WaitStatus
	said     string
	receipts []string
}

// run runs argv, the wrapper or the real git itself, under a stand-in shim whose receipts input
// the test reads, its standard error to stderr ("" for a pipe the test reads), with env added;
// signal, where not 0, goes to the command once it marked FAKE_GIT_READY.
func (f *watchFixture) run(argv []string, stderr string, signal syscall.Signal, env ...string) watchRun {
	t := f.t
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	records := t.TempDir()
	plan := watchShimPlan{Stderr: stderr, PID: filepath.Join(records, "pid"), Status: filepath.Join(records, "status")}
	encoded, _ := json.Marshal(plan)
	ready := filepath.Join(records, "ready")
	shim := exec.CommandContext(testwait.Context(t), os.Args[0], append([]string{"worker-shim"}, argv...)...)
	shim.Dir = f.dir
	shim.Env = append(append(f.env, testWatchShimEnv+"="+string(encoded), shimwire.ReceiptsFDVariable+"=3", "FAKE_GIT_READY="+ready), env...)
	shim.ExtraFiles = []*os.File{write}
	var said strings.Builder
	shim.Stderr = &said
	if err := shim.Start(); err != nil {
		t.Fatal(err)
	}
	_ = write.Close()
	receipts := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(read)
		receipts <- data
	}()
	if signal != 0 {
		pid := 0
		testwait.Eventually(t, "the git to start under the stand-in shim", func() bool {
			data, err := os.ReadFile(plan.PID)
			if _, readyErr := os.Stat(ready); err != nil || readyErr != nil {
				return false
			}
			pid, err = strconv.Atoi(string(data))
			return err == nil
		})
		if err := syscall.Kill(pid, signal); err != nil {
			t.Fatal(err)
		}
	}
	if err := shim.Wait(); err != nil {
		t.Fatalf("the stand-in shim: %v: %s", err, said.String())
	}
	var run watchRun
	select {
	case data := <-receipts:
		for line := range strings.Lines(string(data)) {
			run.receipts = append(run.receipts, strings.TrimSuffix(line, "\n"))
		}
	case <-time.After(testwait.DefaultSpan):
		t.Fatal("the receipts input was still open after the command ended")
	}
	raw, err := os.ReadFile(plan.Status)
	value, convErr := strconv.ParseUint(string(raw), 10, 32)
	if err != nil || convErr != nil {
		t.Fatalf("the stand-in shim recorded %q (%v), no wait status: %s", raw, err, said.String())
	}
	run.status = syscall.WaitStatus(value)
	run.said = said.String()
	if stderr != "" && stderr != os.DevNull {
		data, err := os.ReadFile(stderr)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		run.said = string(data)
	}
	return run
}

func refusalWithout(t *testing.T, line string) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(line), &fields); err != nil {
		t.Fatalf("the receipts input holds %q, no JSON line", line)
	}
	if at, _ := fields["observed_timestamp_seconds"].(float64); time.Since(time.Unix(int64(at), 0)) > time.Minute {
		t.Errorf("receipt %q is not stamped with the time git was refused", line)
	}
	delete(fields, "observed_timestamp_seconds")
	return fields
}

// A git whose standard error is /dev/null or a file, in each version's words for a 429, writes
// one receipt that names the installation whose token git sent; the same git whose standard error
// is a pipe someone reads writes none, and shows the same words and no credential mark.
func TestAPodsGitWhoseStandardErrorNoOneReadsRecordsEachHTTP429(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t, true)
	const widgets = "https://github.com/acme/widgets.git/"
	want := `{"class":"git_transport","installation":"101","msg":"github_quota_refusal","owner":"acme","repository":"widgets","resource":"git","role":"tester","source":"git","status":429}`
	for _, words := range []string{
		"fatal: unable to access '" + widgets + "': The requested URL returned error: 429",
		"error: rate limited by '" + widgets + "', please try again in 1 seconds",
	} {
		for _, stderr := range []string{os.DevNull, filepath.Join(t.TempDir(), "stderr"), ""} {
			run := f.run([]string{f.wrapper, "fetch", "origin"}, stderr, 0, "FAKE_GIT=refuse", "FAKE_GIT_SAYS="+words)
			if !run.status.Exited() || run.status.ExitStatus() != 128 {
				t.Errorf("git fetch saying %q to %q ended %v, want exit 128 as the real git did", words, stderr, run.status)
			}
			if stderr != os.DevNull && run.said != words+"\n" {
				t.Errorf("git fetch saying %q to %q left %q there, want git's words alone", words, stderr, run.said)
			}
			switch {
			case stderr == "" && len(run.receipts) != 0:
				t.Errorf("git fetch saying %q to a pipe wrote %q to the receipts input, want nothing: its reader reads the words", words, run.receipts)
			case stderr != "" && len(run.receipts) != 1:
				t.Errorf("git fetch saying %q to %q wrote %q to the receipts input, want one receipt", words, stderr, run.receipts)
			case stderr != "":
				if got, _ := json.Marshal(refusalWithout(t, run.receipts[0])); string(got) != want {
					t.Errorf("git fetch saying %q to %q wrote the receipt %s, want %s", words, stderr, got, want)
				}
			}
		}
	}
}

// A watched git ends as the real git ends: by its exit status, or by the signal that ended it,
// which the watch passes on.
func TestAWatchedGitEndsAsTheRealGitEnds(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t, true)
	stderr := filepath.Join(t.TempDir(), "stderr")
	real := f.run([]string{f.git, "fetch", "origin"}, stderr, 0, "FAKE_GIT=exit")
	watched := f.run([]string{f.wrapper, "fetch", "origin"}, filepath.Join(t.TempDir(), "stderr"), 0, "FAKE_GIT=exit")
	if !real.status.Exited() || real.status.ExitStatus() != 7 || watched.status != real.status || watched.said != real.said {
		t.Errorf("the watched git ended %v saying %q, the real git %v saying %q; want both exit 7 with the same words", watched.status, watched.said, real.status, real.said)
	}
	for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
		real := f.run([]string{f.git, "fetch", "origin"}, os.DevNull, signal, "FAKE_GIT=wait")
		watched := f.run([]string{f.wrapper, "fetch", "origin"}, os.DevNull, signal, "FAKE_GIT=wait")
		if !real.status.Signaled() || real.status.Signal() != signal || !watched.status.Signaled() || watched.status.Signal() != signal {
			t.Errorf("sent %v, the watched git ended %v and the real git %v; want both ended by %v", signal, watched.status, real.status, signal)
		}
	}
}

// A watch that cannot start runs git as an unwatched git runs, and counts the git it could not
// watch on the receipts input.
func TestAWatchThatCannotStartStillRunsGit(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t, false)
	unwatched := f.run([]string{f.wrapper, "fetch", "origin"}, "", 0, "FAKE_GIT=exit")
	stderr := filepath.Join(t.TempDir(), "stderr")
	failed := f.run([]string{f.wrapper, "fetch", "origin"}, stderr, 0, "FAKE_GIT=exit")
	if !unwatched.status.Exited() || unwatched.status.ExitStatus() != 7 || failed.status != unwatched.status || failed.said != unwatched.said {
		t.Errorf("a git the watch could not start ended %v saying %q, the unwatched git %v saying %q; want both exit 7 with the same words",
			failed.status, failed.said, unwatched.status, unwatched.said)
	}
	if len(failed.receipts) != 1 {
		t.Fatalf("the watch that could not start wrote %q to the receipts input, want one gap line", failed.receipts)
	}
	var gap map[string]any
	if err := json.Unmarshal([]byte(failed.receipts[0]), &gap); err != nil || gap["msg"] != "legion_gh_quota_gap" || gap["unwatched"] != float64(1) ||
		!strings.Contains(gap["why"].(string), "exec format error") || gap["role"] != "tester" {
		t.Errorf("the watch that could not start wrote %q, want a legion_gh_quota_gap line counting one unwatched git and why", failed.receipts[0])
	}
}
