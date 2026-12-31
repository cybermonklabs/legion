package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

//nolint:paralleltest // each row gives the run op a bound of its own (paneusertest.Bound).
func TestTheRealSwitchEndsAHelperThatWillNotStop(t *testing.T) {
	account, sudo, legion := paneUserForTheSwitch(t)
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
		name  string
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
			err := testwait.Receive(t, "the run's answer", done)
			t.Logf("the run answered: %v", err)
			paneusertest.NamesTheBound(t, err, paneuser.OpRun)
			left := pidsIn(t, pids)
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

// If this test fails because it is brittle, delete it.
//
// It runs on demand, by scripts/e2e/pane-user-sudo.sh or legion_sudo (BUILD.bazel), where a real sudo
// rule stands between it and a second user. legion_test leaves it out. Its reap checks run in CI with
// a stand-in sudo (paneuser's TestHostReapsItsOwnSudoWhereTheEndOfAHelperFails).
//
//nolint:paralleltest // it gives the run and the end ops bounds of their own (paneusertest.Bound).
func TestTheRealSwitchReapsItsOwnSudoWhereTheEndFails(t *testing.T) {
	if os.Getenv("LEGION_TEST_PANE_USER") == "" && os.Getenv("LEGION_TEST_SUDO") == "" && os.Getenv("LEGION_TEST_LEGION") == "" {
		// Without sudo its stopper would run as this test's own user, and its pkill -u would stop
		// every helper of that user, other tests' too.
		t.Fatal("it reads the daemon's sudo between it and the pane user, so it needs LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION to name a real sudo rule (scripts/e2e/pane-user-sudo.sh)")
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
	err = testwait.Receive(t, "the run's answer", done)
	t.Logf("the run answered: %v", err)
	paneusertest.NamesTheBound(t, err, paneuser.OpRun)
	if !strings.Contains(err.Error(), "could not be ended") {
		t.Errorf("the run answered %q, want it to say the helper could not be ended: its end failed at its bound", err)
	}
	testwait.Until(t, "the processes the act started to be continued, killed where they did not exit, and reaped (the last read lists those still there)", func() (string, bool) {
		left := childrenOfThisProcess(t, "worker-shim")
		return strings.Join(left, "; "), len(left) == 0
	})
}

func childrenOfThisProcess(t *testing.T, word string) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("list the processes of /proc: %v", err)
	}
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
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
