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
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	namespaceHelperEnv = "LEGION_LAUNCHER_NAMESPACE_HELPER"
	namespaceBesideEnv = "LEGION_LAUNCHER_NAMESPACE_BESIDE"
)

const heldChangedSuffix = ".hold"

type heldDaemon struct {
	agentrun.Daemon
	hold string
}

func (d heldDaemon) Changed(state agentrun.State) {
	for {
		if _, err := os.Stat(d.hold); err != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.Daemon.Changed(state)
}

func runHeld(ctx context.Context, settings agentrun.Settings, program agentrun.Program, host agentrun.Host, daemon agentrun.Daemon, to agentrun.Dispatch) error {
	return runAsAgent(ctx, settings, program, host, heldDaemon{Daemon: daemon, hold: settings.Journal + heldChangedSuffix}, to)
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestLauncherPIDOneHelper(t *testing.T) {
	if os.Getenv(namespaceHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 && os.Getenv(namespaceBesideEnv) == "" {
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
		StopGrace: grace, ReapOrphans: os.Getpid() != 1, roleFixedRoot: os.Getenv("LEGION_LAUNCHER_TEST_ROOT"), runAgent: runHeld,
	})
	if err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
}

func pidNamespace(t *testing.T) []string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("PID namespace launcher proof requires Linux")
	}
	prefix := []string{"--user", "--map-current-user", "--keep-caps", "--pid", "--fork", "--mount-proc", "--kill-child",
		"--", "setpriv", "--ambient-caps=-all", "--inh-caps=-all", "--"}
	ctx := testwait.Context(t)
	probe := exec.CommandContext(ctx, "unshare", append(append([]string{}, prefix...), "/bin/true")...)
	if output, err := probe.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			t.Fatalf("PID namespace prerequisite: the probe had not answered before its testwait bound expired: %v: %s", err, output)
		}
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("PID namespace prerequisite: %v: %s", err, output)
		}
		t.Skipf("PID namespace prerequisite: %v: %s", err, output)
	}
	return prefix
}

const pidOneHelperEnv = "LEGION_LAUNCHER_PID_ONE_HELPER"

func runAsPIDOne(t *testing.T, helper string) string {
	t.Helper()
	prefix := pidNamespace(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := append(append([]string{}, prefix...), "/usr/bin/env", "-i", "PATH="+os.Getenv("PATH"), "GORACE="+os.Getenv("GORACE"), pidOneHelperEnv+"=1")
	end := time.Now().Add(reentrySpan())
	if deadline, ok := t.Deadline(); ok && deadline.Add(-helperDeadlineGap).Before(end) {
		end = deadline.Add(-helperDeadlineGap)
		if left := time.Until(end); left < helperLeastTime {
			t.Fatalf("%s as PID 1 would have %s before its own deadline, %s before this test's, less than the %s it needs: what ran before it took the rest of the test binary's -timeout", helper, left.Round(time.Millisecond), helperDeadlineGap, helperLeastTime)
		}
	}
	args = append(append(append(args, self), reentryUntil(end, helper)...), "-test.v", "-test.count=1")
	ctx, cancel := context.WithDeadline(context.Background(), end.Add(30*time.Second))
	defer cancel()
	command := exec.CommandContext(ctx, "unshare", args...)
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

const helperDeadlineGap = time.Minute

const helperLeastTime = 45 * time.Second

func namespaceRig(t *testing.T, grace time.Duration) *rig {
	t.Helper()
	g, _ := namespaceRigWith(t, grace, shimwire.LauncherHelloAck{}, false)
	return g
}

const besideScript = `exec 3<&0; "$@" <&3 & wait; read -r end <&3; exit 0`

func namespaceRigWith(t *testing.T, grace time.Duration, ack shimwire.LauncherHelloAck, beside bool) (*rig, int) {
	t.Helper()
	prefix := append([]string{"unshare"}, pidNamespace(t)...)
	if beside {
		prefix = append(prefix, "/bin/sh", "-c", besideScript, "sh")
	}
	return processRig(t, prefix, grace, ack, beside)
}

// processRig runs the launcher in a process of its own, below what prefix starts.
func processRig(t *testing.T, prefix []string, grace time.Duration, ack shimwire.LauncherHelloAck, beside bool) (*rig, int) {
	t.Helper()
	token := ownToken("launcher-token")
	listener := listenForLauncher(t, token)
	g := &rig{t: t, listener: listener, private: shortTempDir(t), result: make(chan error, 1), stderr: &lockedBuffer{}, ack: ack, root: shortTempDir(t)}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := append(slices.Clone(prefix), "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "GOMAXPROCS=2", "GORACE="+os.Getenv("GORACE"),
		namespaceHelperEnv+"=1", "LEGION_LAUNCHER_TEST_ADDRESS=tcp://"+listener.Addr().String(), "LEGION_LAUNCHER_TEST_TOKEN="+token,
		"LEGION_LAUNCHER_TEST_PRIVATE="+g.private, "LEGION_LAUNCHER_TEST_ROOT="+g.root, "LEGION_LAUNCHER_TEST_GRACE="+grace.String(), namespaceBesideEnv+"="+map[bool]string{true: "1"}[beside], self)
	args = append(args, reentry(t, "TestLauncherPIDOneHelper")...)
	command := exec.Command(args[0], args[1:]...)
	command.Stdout, command.Stderr = g.stderr, g.stderr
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
		if err, ok := <-g.result; ok && err != nil {
			t.Errorf("the launcher in a process of its own exited: %v (one that did not stop after its context ended ends at its own deadline, its panic below)\n%s", err, g.stderr.String())
		}
	})
	g.accept()
	return g, command.Process.Pid
}

func TestPIDOneLauncherCleansDetachedDescendants(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"stop", "natural exit"} {
		t.Run(end, func(t *testing.T) {
			g := namespaceRig(t, 2*time.Second)
			marker := filepath.Join(t.TempDir(), "detached")
			script := `
/usr/bin/setsid /bin/sh -c 'printf "%s ready\n" "$$" > "$DETACHED_MARKER"; exec /bin/sleep 600' &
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
	script := `
/bin/sh -c '/usr/bin/setsid /bin/sh -c '\''/bin/sleep 0.1; printf "%s ready\n" "$$" > "$ORPHAN"; exit 0'\'' &' 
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
		{"graceful", 10 * time.Second, true},
		{"deadline", 50 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := namespaceRig(t, tc.grace)
			ready := filepath.Join(t.TempDir(), "ready")
			finished := filepath.Join(t.TempDir(), "finished")
			script := `trap '/bin/sleep 1.2; printf done > "$FINISHED"; exit 0' INT TERM
printf '1 ready\n' > "$READY"
while :; do /bin/sleep 600 & wait; done
`
			if result := g.start(shimwire.LauncherStart{ID: "start", Generation: 1, Argv: []string{"/bin/sh", "-c", script},
				Env: []string{"READY=" + ready, "FINISHED=" + finished,
					ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + filepath.Join(t.TempDir(), "dsn")},
				Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramOhMyPi, Executable: "/bin/sh"}}); !result.OK {
				t.Fatalf("start: %+v", result)
			}
			published(t, ready)
			g.cancel()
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
