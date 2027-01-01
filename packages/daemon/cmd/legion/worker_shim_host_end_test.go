package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser/paneusertest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/tmux"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The run helper is killed once its child has its own group, so that only the end can reach that
// group. The separate session starts from inside the target, and the target's leader ignores TERM,
// so an end that followed the leader's children rather than the session would take it too.
const aTargetSessionWithTwoGroups = `echo "$$" >"$1"
exec 3<>"$2"
"$3" worker-shim host run <"$2" &
helper=$!
printf '%s\n' "$4" >&3
until [ -n "$(sed -n 2p "$1")" ]; do sleep 0.02; done
kill -KILL "$helper"
wait "$helper"
setsid sleep 86400 &
echo "$!" >>"$1"
trap '' TERM
exec sleep 86400
`

type procStat struct {
	State          string
	Group, Session int
	Command        string
}

func statOf(pid int) (procStat, bool) {
	read, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procStat{}, false
	}
	fields := strings.Fields(paneusertest.StateOf(read))
	if len(fields) < 4 {
		return procStat{}, false
	}
	group, _ := strconv.Atoi(fields[2])
	session, _ := strconv.Atoi(fields[3])
	command, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return procStat{State: fields[0], Group: group, Session: session, Command: strings.ReplaceAll(strings.TrimRight(string(command), "\x00"), "\x00", " ")}, true
}

func (s procStat) running() bool { return s.State != "Z" && s.State != "X" }

func TestTheInstalledEndEndsEveryGroupOfItsSessionAndNoOtherSession(t *testing.T) {
	t.Parallel()
	environ := hostEnviron(t, productBoundsEnv)
	dir := t.TempDir()
	pids, input := filepath.Join(dir, "pids"), filepath.Join(dir, "input")
	if err := syscall.Mkfifo(input, 0o600); err != nil {
		t.Fatal(err)
	}
	run, err := json.Marshal(paneuser.Request{Op: paneuser.OpRun, Path: os.Getenv("PATH"), Body: body(t, paneuser.RunRequest{
		Argv: []string{"sh", "-c", `echo "$$" >>"$1"; exec sleep 86400`, "sh", pids},
		Dir:  dir,
	})})
	if err != nil {
		t.Fatal(err)
	}
	target := exec.Command("sh", "-c", aTargetSessionWithTwoGroups, "target", pids, input, legionCopy(t), string(run))
	target.Env = environ
	target.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := target.Start(); err != nil {
		t.Fatalf("start the target session: %v", err)
	}
	leader := target.Process.Pid
	reaped := make(chan struct{})
	go func() {
		_ = target.Wait()
		close(reaped)
	}()
	ctx := testwait.Context(t)
	t.Cleanup(func() {
		select {
		case <-reaped:
		default:
			_ = target.Process.Kill()
			if err := paneuser.EndSession(ctx, leader); err != nil {
				t.Errorf("end the target session %d: %v", leader, err)
			}
		}
		for _, pid := range pidsIn(t, pids) {
			if stat, ok := statOf(pid); ok && stat.Command == "sleep 86400" && (stat.Session == leader || stat.Session == pid) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		testwait.Receive(t, "the target session's leader to be reaped", reaped)
	})

	ids := testwait.Until(t, "the target session to write its leader's pid, its second group's and the separate session's", func() ([]int, bool) {
		ids := pidsIn(t, pids)
		return ids, len(ids) == 3
	})
	group, control := ids[1], ids[2]
	if ids[0] != leader {
		t.Fatalf("test setup: the target session wrote the leader %d, and the process this test started is %d", ids[0], leader)
	}
	members := []struct {
		what                string
		pid, group, session int
	}{
		{"the target session's leader", leader, leader, leader},
		{"the target session's second process group", group, group, leader},
		{"the separate session of the same user", control, control, control},
	}
	testwait.Until(t, "test setup: each process in its group and session (the last read lists their stats)", func() (string, bool) {
		var read []string
		every := true
		for _, m := range members {
			stat, ok := statOf(m.pid)
			read = append(read, fmt.Sprintf("%s, pid %d: %+v", m.what, m.pid, stat))
			every = every && ok && stat.running() && stat.Command == "sleep 86400" && stat.Group == m.group && stat.Session == m.session
		}
		return strings.Join(read, "; "), every
	})

	refused := startHelper(t, environ, paneuser.OpEnd)
	refused.ask(paneuser.Request{Op: paneuser.OpEnd, Path: os.Getenv("PATH"), Body: body(t, paneuser.EndRequest{Session: -1})})
	var refusal paneuser.ActLine
	oneAnswer(t, refused, &refusal)
	if refusal.Kind != paneuser.LineDone || !strings.Contains(refusal.Error, "the session to end is -1") {
		t.Errorf("the end of the session -1 answered %+v, want a done line that refuses the session -1", refusal)
	}
	for _, m := range members {
		if stat, ok := statOf(m.pid); !ok || !stat.running() {
			t.Errorf("%s, pid %d, reads %+v once the end refused the session -1, want it running: a refused end signals nothing", m.what, m.pid, stat)
		}
	}

	ender := startHelper(t, environ, paneuser.OpEnd)
	ender.ask(paneuser.Request{Op: paneuser.OpEnd, Path: os.Getenv("PATH"), Body: body(t, paneuser.EndRequest{Session: leader})})
	var ended paneuser.ActLine
	oneAnswer(t, ender, &ended)
	if ended.Kind != paneuser.LineDone || ended.Error != "" {
		t.Errorf("the end of the session %d answered %+v, want a done line with no error", leader, ended)
	}
	testwait.Receive(t, "the target session's leader to be ended and reaped", reaped)
	testwait.Until(t, fmt.Sprintf("the target session's second process group, pid %d, to be ended and reaped (the last read is its stat)", group), func() (procStat, bool) {
		stat, ok := statOf(group)
		return stat, !ok
	})
	if stat, ok := statOf(control); !ok || !stat.running() || stat.Session != control {
		t.Errorf("the separate session %d reads %+v once the end of the session %d answered, want it running: an end takes its own session alone", control, stat, leader)
	}
}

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
// rule stands between it and a second user. Ordinary runs skip it unless sudo is configured.
// TestHostReapsItsOwnSudoWhereTheEndOfAHelperFails runs the reap checks in CI with a stand-in sudo.
//
//nolint:paralleltest // it gives the run and the end ops bounds of their own (paneusertest.Bound).
func TestTheRealSwitchReapsItsOwnSudoWhereTheEndFails(t *testing.T) {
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
