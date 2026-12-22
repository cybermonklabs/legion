package launcher

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// namespaceHelperEnv marks the test binary re-executed as the PID 1 launcher below: TestMain
// leaves such a child the environment its test hands it (helperChildVariables).
const namespaceHelperEnv = "LEGION_LAUNCHER_NAMESPACE_HELPER"

// This helper runs the real launcher as PID 1, without a Docker daemon or a model process.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestLauncherPIDOneHelper(t *testing.T) {
	if os.Getenv(namespaceHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("launcher namespace helper is not PID 1")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); cancel() }()
	grace, err := time.ParseDuration(os.Getenv("LEGION_LAUNCHER_TEST_GRACE"))
	if err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, Config{
		Connect: os.Getenv("LEGION_LAUNCHER_TEST_ADDRESS"), PrivateDir: os.Getenv("LEGION_LAUNCHER_TEST_PRIVATE"),
		Token: os.Getenv("LEGION_LAUNCHER_TEST_TOKEN"), Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", Stderr: os.Stderr,
		StopGrace: grace,
	})
	if err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
}

// pidNamespace is the sudo argv prefix that runs a command as PID 1 of a PID namespace of its own,
// with that namespace's own /proc, as this user: the shape of a pod's container, whose /proc lists
// the container's few processes and whose first process adopts every orphan. A machine that
// cannot make one skips the test, and CI, which can, fails it instead.
func pidNamespace(t *testing.T) []string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("PID namespace launcher proof requires Linux")
	}
	prefix := []string{"-n", "unshare", "--pid", "--fork", "--mount-proc", "--kill-child", "--setuid", strconv.Itoa(os.Getuid()), "--setgid", strconv.Itoa(os.Getgid())}
	// The probe ends with testwait.Context, at testwait's span or 30 s before the test binary's
	// deadline, and a probe ended so fails the test by name, not a skip: it answers in milliseconds
	// where the prerequisite holds.
	ctx := testwait.Context(t)
	probe := exec.CommandContext(ctx, "sudo", append(append([]string{}, prefix...), "/bin/true")...)
	if output, err := probe.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			t.Fatalf("PID namespace prerequisite: the probe had not answered at the end of its testwait bound: %v: %s", err, output)
		}
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("PID namespace prerequisite: %v: %s", err, output)
		}
		t.Skipf("PID namespace prerequisite: %v: %s", err, output)
	}
	return prefix
}

// pidOneHelperEnv marks the test binary re-executed as PID 1 of a PID namespace of its own by
// runAsPIDOne: TestMain leaves such a child the environment its test hands it
// (helperChildVariables), and each helper it runs returns at once without it.
const pidOneHelperEnv = "LEGION_LAUNCHER_PID_ONE_HELPER"

// runAsPIDOne runs the test binary's helper test as PID 1 of a PID namespace of its own
// (pidNamespace), with only the test's own PATH, where its jj and git are, and pidOneHelperEnv in
// its environment, fails t unless the helper ran and passed, and answers what it printed. The
// helper's own deadline is helperSpan from now, or this test's less helperDeadlineGap where that
// comes first, so a helper whose waits give up (reaperEnd) prints why and ends, and this test then
// still has that gap for its own cleanups before its alarm. When what ran before it left the
// helper less than helperLeastTime, t fails by name and no helper starts: one would reach its own
// alarm before its bounds could give up. The wait for the helper ends 30 s after the helper's own
// deadline, so the helper's failure, its cleanups and its alarm come while this test still waits:
// sudo is then sent SIGTERM, and 10 s later the wait returns whatever sudo does (WaitDelay).
func runAsPIDOne(t *testing.T, helper string) string {
	t.Helper()
	prefix := pidNamespace(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := append(append([]string{}, prefix...), "/usr/bin/env", "-i", "PATH="+os.Getenv("PATH"), "GORACE="+os.Getenv("GORACE"), pidOneHelperEnv+"=1")
	// The helper's -test.timeout ends helperSpan from now or helperDeadlineGap before this test's
	// deadline, not reentry's reentryMargin: this test's own cleanups after a helper that gave up
	// need that gap. The arguments are reentryUntil's, as every re-entry's are.
	end := time.Now().Add(helperSpan)
	if deadline, ok := t.Deadline(); ok && deadline.Add(-helperDeadlineGap).Before(end) {
		end = deadline.Add(-helperDeadlineGap)
	}
	if left := time.Until(end); left < helperLeastTime {
		t.Fatalf("%s as PID 1 would have %s before its own deadline, %s before this test's, less than the %s it needs: what ran before it took the rest of the test binary's -timeout", helper, left.Round(time.Millisecond), helperDeadlineGap, helperLeastTime)
	}
	args = append(append(append(args, self), reentryUntil(end, helper)...), "-test.v", "-test.count=1")
	ctx, cancel := context.WithDeadline(context.Background(), end.Add(30*time.Second))
	defer cancel()
	command := exec.CommandContext(ctx, "sudo", args...)
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = 10 * time.Second
	output, err := command.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("%s as PID 1 had not ended 30 s after its own deadline: %v\n%s", helper, err, output)
	}
	if err != nil || !bytes.Contains(output, []byte("--- PASS: "+helper)) {
		t.Fatalf("%s as PID 1: %v\n%s", helper, err, output)
	}
	return string(output)
}

// helperDeadlineGap is how much sooner than its test a helper of runAsPIDOne reaches its own
// deadline: the time the test has, once a helper that gave up has ended, for its own cleanups. On
// this dev box the removal of a tree of ten workspaces of real git and jj, built for a helper, took
// 17.3 s at a one-minute load of about 1,100 on 288 CPUs (2026-11-22), and more than 15 s in a
// helper's cleanup at a load of about 760 the day before; a minute is more than twice the most
// seen.
const helperDeadlineGap = time.Minute

// helperSpan is the most a helper of runAsPIDOne runs before its own deadline: testwait.DefaultSpan,
// the span of its waits on the reaper (reaperEnd), and a minute for the install wait's 15 s past
// their end and the helper's own failure and cleanups after it.
const helperSpan = testwait.DefaultSpan + time.Minute

// helperLeastTime is the least a helper of runAsPIDOne starts with before its own deadline: where
// that deadline, not testwait.DefaultSpan, sets the reaper's end (reaperEnd), the helper's waits on
// the reaper give up 30 s before it, and its wait for an install 15 s before it, so a helper with
// less would reach its own alarm before either could say why.
const helperLeastTime = 45 * time.Second

func namespaceRig(t *testing.T, grace time.Duration) *rig {
	t.Helper()
	prefix := pidNamespace(t)
	token := ownToken("launcher-token")
	listener := listenForLauncher(t, token)
	g := &rig{t: t, listener: listener, private: t.TempDir(), result: make(chan error, 1)}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := append(append([]string{}, prefix...), "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "GOMAXPROCS=1", "GORACE="+os.Getenv("GORACE"),
		namespaceHelperEnv+"=1", "LEGION_LAUNCHER_TEST_ADDRESS=tcp://"+listener.Addr().String(), "LEGION_LAUNCHER_TEST_TOKEN="+token,
		"LEGION_LAUNCHER_TEST_PRIVATE="+g.private, "LEGION_LAUNCHER_TEST_GRACE="+grace.String(), self)
	args = append(args, reentry(t, "TestLauncherPIDOneHelper")...)
	command := exec.Command("sudo", args...)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	g.cancel = func() { _ = stdin.Close() }
	go func() {
		err := command.Wait()
		listener.codeReturned(err)
		g.result <- err
		close(g.result)
	}()
	t.Cleanup(func() {
		g.cancel()
		// No bound of the case's own on the launcher's end (reentry): one that does not stop after
		// its context ended is ended by its own -test.timeout, with its alarm's goroutine dump in
		// its output, and its namespace with it. A case that took the launcher's return itself
		// leaves the channel closed (rig.result), with nothing left to read here.
		if err, ok := <-g.result; ok && err != nil {
			t.Errorf("PID 1 launcher exited: %v (one that did not stop after its context ended ends at its own deadline, its panic below)\n%s", err, output.String())
		}
	})
	g.accept()
	return g
}

func TestPIDOneLauncherCleansDetachedDescendants(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"stop", "natural exit"} {
		t.Run(end, func(t *testing.T) {
			g := namespaceRig(t, 2*time.Second)
			marker := filepath.Join(t.TempDir(), "detached")
			script := `/usr/bin/setsid /bin/sh -c 'printf "%s ready\n" "$$" > "$DETACHED_MARKER"; exec /bin/sleep 600' &
while [ ! -s "$DETACHED_MARKER" ]; do /bin/sleep 0.01; done
`
			if end == "stop" {
				script += "wait\n"
			}
			if result := g.start(shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/sh", "-c", script}, Env: []string{"DETACHED_MARKER=" + marker}}); !result.OK {
				t.Fatalf("start: %+v", result)
			}
			pid, _ := published(t, marker)
			if end == "stop" {
				g.stop(1)
			} else {
				for g.latest.LastExit == nil || g.latest.LastExit.Generation != 1 {
					g.next()
				}
			}
			resultFile := filepath.Join(t.TempDir(), "result")
			inspect := `if kill -0 "$DETACHED_PID" 2>/dev/null; then printf '1 survived\n'; else printf '1 gone\n'; fi > "$RESULT"`
			if result := g.start(shimwire.LauncherStart{ID: "start-2", Generation: 2, Argv: []string{"/bin/sh", "-c", inspect}, Env: []string{"DETACHED_PID=" + strconv.Itoa(pid), "RESULT=" + resultFile}}); !result.OK {
				t.Fatalf("next generation: %+v", result)
			}
			if _, result := published(t, resultFile); strings.TrimSpace(result) != "gone" {
				t.Fatalf("detached process %d %s into the next generation after %s", pid, result, end)
			}
		})
	}
}

func TestPIDOneLauncherReapsOrphansWhileRoleStaysResident(t *testing.T) {
	t.Parallel()
	g := namespaceRig(t, 2*time.Second)
	marker := filepath.Join(t.TempDir(), "orphan")
	resultFile := filepath.Join(t.TempDir(), "reaped")
	// The role waits for the orphan to be reaped rather than for a count of its own: a loop of
	// 500 × 0.01 s read a slow machine as a launcher that never reaped (the orphan still there
	// after 5 s), and the wait for the marker this writes is the test binary's own
	// (published → waitBound). A launcher that never reaps leaves the marker unwritten, and
	// that wait fails by name.
	script := `/bin/sh -c '/usr/bin/setsid /bin/sh -c '\''/bin/sleep 0.1; printf "%s ready\n" "$$" > "$ORPHAN"; exit 0'\'' &' 
while [ ! -s "$ORPHAN" ]; do /bin/sleep 0.01; done
read pid unused < "$ORPHAN"
while kill -0 "$pid" 2>/dev/null; do /bin/sleep 0.01; done
printf '1 gone\n' > "$RESULT"
exec /bin/sleep 600
`
	if result := g.start(shimwire.LauncherStart{ID: "resident", Generation: 1, Argv: []string{"/bin/sh", "-c", script},
		Env: []string{"ORPHAN=" + marker, "RESULT=" + resultFile}}); !result.OK {
		t.Fatalf("start: %+v", result)
	}
	if _, result := published(t, resultFile); strings.TrimSpace(result) != "gone" {
		t.Fatalf("resident role left an adopted orphan: %s", result)
	}
	g.stop(1)
}

func TestPIDOneLauncherUsesConfiguredShutdownGrace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		grace    time.Duration
		graceful bool
	}{
		// The graceful row's trap sleeps 1.2 s and then writes; its grace leaves room for the
		// signal's delivery and the start of /bin/sleep and printf under parallel tests and the race
		// step's other packages. The launcher returns once the shell exits, so a passing row spends
		// none of it.
		{"graceful", 10 * time.Second, true},
		{"deadline", 50 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := namespaceRig(t, tc.grace)
			ready := filepath.Join(t.TempDir(), "ready")
			finished := filepath.Join(t.TempDir(), "finished")
			script := `trap '/bin/sleep 1.2; printf done > "$FINISHED"; exit 0' TERM
printf '1 ready\n' > "$READY"
while :; do /bin/sleep 600 & wait; done
`
			if result := g.start(shimwire.LauncherStart{ID: "start", Generation: 1, Argv: []string{"/bin/sh", "-c", script},
				Env: []string{"READY=" + ready, "FINISHED=" + finished}}); !result.OK {
				t.Fatalf("start: %+v", result)
			}
			published(t, ready)
			g.cancel()
			// No span of the case's own on the launcher's exit, as namespaceRig's cleanup has none: a
			// launcher that does not stop after its context ended is ended by its own -test.timeout
			// (reentry), and this read then takes that exit's error. A fixed 5 s read a slow
			// machine's shutdown as a launcher over its budget.
			if err, ok := <-g.result; !ok {
				t.Fatal("the launcher's result was taken before this test read it")
			} else if err != nil {
				t.Fatalf("launcher exit: %v", err)
			}
			body, err := os.ReadFile(finished)
			if tc.graceful {
				if err != nil || string(body) != "done" {
					t.Fatalf("configured grace was cut short: %q, %v", body, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("deadline did not stop the slow shutdown: %q, %v", body, err)
			}
		})
	}
}
