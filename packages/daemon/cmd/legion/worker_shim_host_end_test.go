package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon's real switch and the real helper hold an op to its bound when a process of the pane
// user's stops the helper with SIGSTOP: once with nothing written, and once with a writer that
// tries to write a line that never ends on the helper's own output from the background. Each is
// the run op's own child, which runs as the pane user and reaches its parent, the helper, as any
// process of that user's may. The writer's open of /proc/<pid>/fd/1 lands only where the helper
// is this test's own user (CI and this pod): under the Job's sudo that output is a pipe of the
// daemon's user's, which the kernel refuses to open for the pane user, so that row then holds the
// stopped helper alone. The op fails at its bound naming the op and the bound, and the helper,
// the child and the writer are gone: ended by the end op (`legion worker-shim host end`), run as
// the pane user through the same switch.
//
// The helper is who paneUserForTheSwitch says: in CI and in this pod a copy of this test binary
// run as this process's own user, and in the Job of the live check the deployment's own pane user
// through the operator's sudo rule, where the end op is the one signal the daemon's user has on
// that user's processes. The helpers run on the product's bounds of their own, so their
// environment carries no deadline of this test binary's (legionCopyEnviron).
func TestTheRealSwitchEndsAHelperThatWillNotStop(t *testing.T) {
	// Not parallel: each row gives the run op a bound of its own (paneusertest.Bound).
	account, sudo, legion := paneUserForTheSwitch(t)
	// One directory for the rows' files, which the helper must be able to walk into: testtmp.Dir
	// makes it 0700, the test user's own, and under the Job's sudo the helper is another user.
	// Nothing under it is a socket, so it asks for no room.
	under := testtmp.Dir(t, "")
	if err := os.Chmod(under, 0o755); err != nil {
		t.Fatal(err)
	}
	var environ []string
	for name, value := range tmux.PaneUserEnvironment([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, account) {
		environ = append(environ, name+"="+value)
	}
	if sudo == "" {
		environ = append(environ, testMainEnv+"=1")
	}
	host, err := paneuser.NewSwitch(account, environ, sudo, legion)
	if err != nil {
		t.Fatalf("the switch: %v", err)
	}

	for i, row := range []struct {
		name string
		// child is what the run's child does once it has written its parent's pid and its own
		// to the file "$1" names: $PPID is the helper.
		child string
	}{
		{"a process of the pane user's stops the helper", `kill -STOP "$PPID"; exec sleep 86400`},
		{"a process of the pane user's stops the helper in the middle of a line that never ends",
			`while :; do printf x; sleep 0.05; done >"/proc/$PPID/fd/1" & echo "$!" >>"$1"; kill -STOP "$PPID"; exec sleep 86400`},
	} {
		t.Run(row.name, func(t *testing.T) {
			paneusertest.Bound(t, paneuser.OpRun, 3*time.Second)
			where := paneDir(t, under, "row-"+strconv.Itoa(i), 0o777)
			pids := filepath.Join(where, "pids")
			argv := []string{"sh", "-c", `echo "$PPID" >"$1"; echo "$$" >>"$1"; ` + row.child, "sh", pids}
			done := make(chan error, 1)
			go func() {
				done <- host.Host(context.Background(), paneuser.OpRun, paneuser.RunRequest{Argv: argv, Dir: where}, func([]byte) error { return nil })
			}()
			testwait.Eventually(t, "the run's child to write the helper's pid and its own", func() bool { return len(pidsIn(t, pids)) >= 2 })
			// A run that waits on a helper of the pane user's past the op's bound waits for ever,
			// which testwait.DefaultSpan, or the test binary's deadline less testwait's margin when
			// that is sooner, catches (testwait.Receive); how long its end took is the machine's.
			err := testwait.Receive(t, "the run's answer", done)
			// The answer names whether the end of the helper failed, and why, which a row whose
			// processes outlive it needs in its log.
			t.Logf("the run answered: %v", err)
			paneusertest.NamesTheBound(t, err, paneuser.OpRun)
			left := pidsIn(t, pids)
			// A pid that outlives the end is named with its state, parent and user, so a zombie no
			// process reaps reads apart from a process the end missed.
			t.Cleanup(func() {
				if !t.Failed() {
					return
				}
				for _, pid := range left {
					stat, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
					status, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
					var uid string
					for _, line := range strings.Split(string(status), "\n") {
						if strings.HasPrefix(line, "Uid:") {
							uid = line
						}
					}
					t.Logf("pid %d: stat %q; %s", pid, strings.TrimSpace(string(stat)), uid)
				}
			})
			waitForTheGroupToGo(t, left)
		})
	}
}

// A helper that did not stop, whose end fails too, holds no process of the daemon's past the act:
// the sudo the daemon started for the helper is continued, killed where it does not exit, and
// reaped before the act answers, through the real sudo rule. The run's child starts a stopper, a
// process of the pane user's outside the helper's session (setsid), which every 20 ms stops the
// helper and every `legion worker-shim host end` of that user's, as any process of the pane user's
// may stop either. So the end's own helper is stopped before it can answer, the end fails at its
// own bound, and a SIGCONT the daemon's sudo relays to either helper makes it go on for no more
// than 20 ms: only the kill of each sudo ends the daemon's wait. The end could not answer sooner
// than the stopper stops it in any case: the run's child ignores SIGTERM, so the end's helper waits
// out its stop's grace, two seconds, before it kills anything, where the stopper takes 20 ms.
//
// The act fails at the run op's bound, naming it and the end that failed, and once it has answered
// no process the daemon started for it stands, in any state: the pane user's own may outlive the
// act (docs/deployment.md, "Running panes as their own user"), and the row ends them itself, as
// that user, through the switch. Unloaded, the whole act takes about ten seconds: the run's bound
// of 3 s, the stop's read of 0.7 s (paneusertest.Bound's grace and delay) and the wait for the
// helper to go, 0.5 s; then the end, its bound of 2 s, its read of 0.7 s, its wait of 0.5 s, its
// SIGCONT's wait of 0.7 s and its kill's of 0.5 s; then the run's SIGCONT's 0.7 s and its kill's
// 0.5 s. The row waits for its answer for testwait.DefaultSpan, or until the test binary's deadline
// less testwait's margin when that is sooner (testwait.Receive).
//
// It runs only through a real sudo rule, where LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and
// LEGION_TEST_LEGION are set: as this process's own user the daemon's child is the helper itself,
// which paneuser's TestHostReapsWhatItStartedWhereTheEndOfAHelperFails reads with a stand-in, and
// what is read here is whether the daemon's user signals and reaps the sudo between.
// scripts/e2e/pane-user-sudo.sh runs it as the daemon user in a throwaway container, whose procps
// is the stopper's pkill (scripts/e2e/lib/pane-user-box.sh).
func TestTheRealSwitchReapsItsOwnSudoWhereTheEndFails(t *testing.T) {
	// Not parallel: it gives the run and the end ops bounds of their own (paneusertest.Bound).
	if os.Getenv("LEGION_TEST_PANE_USER") == "" && os.Getenv("LEGION_TEST_SUDO") == "" && os.Getenv("LEGION_TEST_LEGION") == "" {
		t.Skip("it reads the daemon's sudo between it and the pane user, so it runs only where LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION name a real sudo rule (scripts/e2e/pane-user-sudo.sh)")
	}
	account, sudo, legion := paneUserForTheSwitch(t)
	under := testtmp.Dir(t, "")
	if err := os.Chmod(under, 0o755); err != nil {
		t.Fatal(err)
	}
	var environ []string
	for name, value := range tmux.PaneUserEnvironment([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, account) {
		environ = append(environ, name+"="+value)
	}
	host, err := paneuser.NewSwitch(account, environ, sudo, legion)
	if err != nil {
		t.Fatalf("the switch: %v", err)
	}
	paneusertest.Bound(t, paneuser.OpRun, 3*time.Second)
	paneusertest.Bound(t, paneuser.OpEnd, 2*time.Second)
	where := paneDir(t, under, "row", 0o777)
	pids := filepath.Join(where, "pids")
	// The helper ($PPID), the shell that becomes `sleep 86400` ignoring SIGTERM, and the stopper,
	// which runs for a minute at the most. Its pattern holds `[e]nd`, so it names no process whose
	// command line holds the pattern itself, the stopper's own among them.
	stopper := `me=$(id -u); until=$(($(date +%s) + 60)); while [ "$(date +%s)" -lt "$until" ]; do ` +
		`kill -STOP "$1" 2>/dev/null; pkill -STOP -u "$me" -f "worker-shim host [e]nd"; sleep 0.02; done`
	argv := []string{"sh", "-c", `echo "$PPID" >"$1"; echo "$$" >>"$1"; ` +
		`setsid sh -c '` + stopper + `' stopper "$PPID" & ` +
		`echo "$!" >>"$1"; trap '' TERM; exec sleep 86400`, "sh", pids}
	t.Cleanup(func() {
		kill := []string{"sh", "-c", `kill -KILL "$@" 2>/dev/null; pkill -KILL -u "$(id -u)" -f "worker-shim host [e]nd"; exit 0`, "sh"}
		for _, pid := range pidsIn(t, pids) {
			kill = append(kill, strconv.Itoa(pid))
		}
		_ = host.Host(context.Background(), paneuser.OpRun, paneuser.RunRequest{Argv: kill, Dir: where}, func([]byte) error { return nil })
	})
	done := make(chan error, 1)
	go func() {
		done <- host.Host(context.Background(), paneuser.OpRun, paneuser.RunRequest{Argv: argv, Dir: where}, func([]byte) error { return nil })
	}()
	testwait.Eventually(t, "the run's child to write the helper's pid, its own and the stopper's", func() bool { return len(pidsIn(t, pids)) >= 3 })
	// A run that waits on a helper of the pane user's, or on the daemon's own sudo, past the op's
	// bound waits for ever, which testwait.DefaultSpan, or the test binary's deadline less
	// testwait's margin when that is sooner, catches (testwait.Receive).
	err = testwait.Receive(t, "the run's answer", done)
	t.Logf("the run answered: %v", err)
	paneusertest.NamesTheBound(t, err, paneuser.OpRun)
	if !strings.Contains(err.Error(), "could not be ended") {
		t.Errorf("the run answered %q, want it to say the helper could not be ended: its end failed at its bound", err)
	}
	// finish reaps a killed sudo whenever it ends where its exit outlasts the stop's delay, so the
	// row waits for the processes the act started to go, until the end of testwait.DefaultSpan, or
	// the test binary's deadline less testwait's margin when that is sooner (testwait.Until).
	testwait.Until(t, "the processes the act started to be continued, killed where they did not exit, and reaped (the last read lists those still there)", func() (string, bool) {
		left := childrenOfThisProcess(t, "worker-shim")
		return strings.Join(left, "; "), len(left) == 0
	})
}

// childrenOfThisProcess is each child of this test process whose command line holds word, in any
// state, a zombie no wait has reaped among them, as its pid, its state and its command line.
func childrenOfThisProcess(t *testing.T, word string) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("list the processes of /proc: %v", err)
	}
	self := strconv.Itoa(os.Getpid())
	var children []string
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		// The state and the parent follow the process's name (paneusertest.StateOf).
		fields := strings.Fields(paneusertest.StateOf(stat))
		if len(fields) < 2 || fields[1] != self {
			continue
		}
		cmdline, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if line := strings.ReplaceAll(strings.TrimRight(string(cmdline), "\x00"), "\x00", " "); strings.Contains(line, word) || len(cmdline) == 0 && fields[0] == "Z" {
			children = append(children, fmt.Sprintf("pid %s, state %s, %q", entry.Name(), fields[0], line))
		}
	}
	return children
}
