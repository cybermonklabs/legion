package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon's real switch and the real helper hold an op to its bound when a process of the pane
// user's stops the helper with SIGSTOP: once with nothing written, and once in the middle of a
// line that never ends, which a process of that user's writes on the helper's own output from
// the background. Each is the run op's own child, which runs as the pane user and reaches its
// parent, the helper, as any process of that user's may. The op fails at its bound naming the op
// and the bound, and the helper, the child and the writer are gone: ended by the end op (`legion
// worker-shim host end`), run as the pane user through the same switch.
//
// The helper is who paneUserForTheSwitch says: in CI and in this pod a copy of this test binary
// run as this process's own user, and in the Job of the live check the deployment's own pane user
// through the operator's sudo rule, where the end op is the one signal the daemon's user has on
// that user's processes. The helpers run on the product's bounds of their own, so their
// environment carries no deadline of this test binary's (testDeadlineEnviron).
//
// Not parallel: each row gives the run op a bound of its own (paneusertest.Bound).
func TestTheRealSwitchEndsAHelperThatWillNotStop(t *testing.T) {
	account, sudo, legion := paneUserForTheSwitch(t)
	under := t.TempDir()
	for at := under; strings.HasPrefix(at, os.TempDir()) && at != os.TempDir(); at = filepath.Dir(at) {
		if err := os.Chmod(at, 0o755); err != nil {
			t.Fatal(err)
		}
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
		{"a process of the pane user's stops the helper", `kill -STOP "$PPID"; exec sleep 600`},
		{"a process of the pane user's stops the helper in the middle of a line that never ends",
			`while :; do printf x; sleep 0.05; done >"/proc/$PPID/fd/1" & echo "$!" >>"$1"; kill -STOP "$PPID"; exec sleep 600`},
	} {
		t.Run(row.name, func(t *testing.T) {
			paneusertest.Bound(t, paneuser.OpRun, 3*time.Second)
			where := paneDir(t, under, "row-"+strconv.Itoa(i), 0o777)
			pids := filepath.Join(where, "pids")
			argv := []string{"sh", "-c", `echo "$PPID" >"$1"; echo "$$" >>"$1"; ` + row.child, "sh", pids}
			var got [][]byte
			done := make(chan error, 1)
			go func() {
				done <- host.Host(context.Background(), paneuser.OpRun, paneuser.RunRequest{Argv: argv, Dir: where}, collected(&got))
			}()
			testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, time.Minute), testwait.Poll,
				"the run's child to write the helper's pid and its own", func() bool { return len(pidsIn(t, pids)) >= 2 })
			err := testwait.ReceiveWithin(t, paneuser.Bound(paneuser.OpRun)+paneusertest.Past, "the run's answer",
				"it waits on a helper of the pane user's past the op's bound", done)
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

// collected is every answer line of one op, read as the switch hands them over.
func collected(got *[][]byte) func([]byte) error {
	return func(line []byte) error {
		*got = append(*got, append([]byte(nil), line...))
		return nil
	}
}
