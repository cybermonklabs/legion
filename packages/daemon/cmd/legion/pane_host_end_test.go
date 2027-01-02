package main

import (
	"context"
	"crypto/sha256"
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

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const aTargetSessionWithTwoGroups = `identities=$7
born() {
  read -r stat </proc/"$1"/stat
  uid=
  while read -r key value _; do
    if [ "$key" = Uid: ]; then uid=$value; fi
  done </proc/"$1"/status
  echo "$1 $uid $stat" >>"$identities"
}
echo "$$" >"$1"
exec 3<>"$2"
"$3" pane-host run <"$2" &
helper=$!
born "$helper"
echo "run_helper $helper" >>"$6"
printf '%s\n' "$4" >&3
until [ -n "$(sed -n 2p "$1")" ]; do sleep 0.02; done
kill -KILL "$helper"
wait "$helper"
setsid sleep 86400 &
echo "$!" >>"$1"
for signal in HUP INT QUIT USR1 USR2 PIPE ALRM TERM CONT TSTP TTIN TTOU; do
  trap "read -r up _ </proc/uptime; echo $signal \$up >>\"\$5\"" "$signal"
done
while :; do
  sleep 86400 &
  born "$!"
  echo "waiter $!" >>"$6"
  wait "$!"
done
`

const (
	installedEndLegionEnv   = "LEGION_TEST_INSTALLED_LEGION"
	installedEndRevisionEnv = "LEGION_TEST_INSTALLED_REVISION"
)

var installedEndTestedRevision string

func installedEndLegion(t *testing.T) string {
	t.Helper()
	path := os.Getenv(installedEndLegionEnv)
	if path == "" {
		t.Logf("the installed command is this test executable run as legion (%s is not set); the test executable's revision: %s", installedEndLegionEnv, installedEndStamp())
		return legionCopy(t)
	}
	info, err := os.Stat(path)
	if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s names %q, which is no absolute executable file (%v)", installedEndLegionEnv, path, err)
	}
	want := os.Getenv(installedEndRevisionEnv)
	if want == "" {
		t.Fatalf("%s names an installed command, and %s names no revision to hold it to", installedEndLegionEnv, installedEndRevisionEnv)
	}
	installedEndHeldToRevision(t, installedEndLegionEnv, path, want)
	return path
}

func installedEndStamp() string {
	if installedEndTestedRevision == "" {
		return "none stamped"
	}
	return installedEndTestedRevision
}

func installedEndHeldToRevision(t *testing.T, variable, path, want string) {
	t.Helper()
	said, err := exec.Command(path, "version").Output()
	if err != nil {
		t.Fatalf("the version of the command %s names: %v", variable, err)
	}
	line, _, _ := strings.Cut(string(said), "\n")
	words := strings.Fields(line)
	if want != "" && (len(words) != 4 || words[0] != "legion" || words[2] != "commit" || words[3] != want) {
		t.Fatalf("the command %s names says %q, want legion <version> commit %s, the revision under test", variable, line, want)
	}
	read, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the command %s names: %v", variable, err)
	}
	held := "held to no revision: " + installedEndRevisionEnv + " is not set"
	if want != "" {
		held = "held to " + want
	}
	t.Logf("the installed command says %q, sha256 %x, %s; the test executable's revision: %s", line, sha256.Sum256(read), held, installedEndStamp())
}

type procStat struct {
	State                  string
	Parent, Group, Session int
	Start                  uint64
	UID                    int
	Command                string
}

func statOf(pid int) (procStat, bool) {
	read, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procStat{}, false
	}
	uid := -1
	status, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	for line := range strings.SplitSeq(string(status), "\n") {
		if ids, ok := strings.CutPrefix(line, "Uid:"); ok && len(strings.Fields(ids)) > 0 {
			uid, _ = strconv.Atoi(strings.Fields(ids)[0])
		}
	}
	command, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return statFrom(read, uid, strings.ReplaceAll(strings.TrimRight(string(command), "\x00"), "\x00", " "))
}

func statFrom(stat []byte, uid int, command string) (procStat, bool) {
	fields := strings.Fields(paneusertest.StateOf(stat))
	if len(fields) < 20 {
		return procStat{}, false
	}
	parent, _ := strconv.Atoi(fields[1])
	group, _ := strconv.Atoi(fields[2])
	session, _ := strconv.Atoi(fields[3])
	start, _ := strconv.ParseUint(fields[19], 10, 64)
	return procStat{State: fields[0], Parent: parent, Group: group, Session: session, Start: start, UID: uid, Command: command}, true
}

func (s procStat) identified() bool { return s.Start > 0 && s.UID >= 0 && s.Group > 0 && s.Session > 0 }

func (s procStat) running() bool { return s.State != "Z" && s.State != "X" }

func (s procStat) program() string {
	words := strings.Fields(s.Command)
	if len(words) == 0 {
		return ""
	}
	name := filepath.Base(words[0])
	if name == "sh" {
		return "sh -c …"
	}
	return strings.Join(append([]string{name}, words[1:]...), " ")
}

type installedEndChild struct {
	role string
	pid  int
	stat procStat
	seen bool
}

type installedEndChildren []installedEndChild

func (c *installedEndChildren) record(t *testing.T, role string, pid int) procStat {
	t.Helper()
	stat, ok := statOf(pid)
	if !ok || !stat.identified() {
		t.Fatalf("test setup: the test child %s, pid %d, reads %+v when this test started it, want its start time, uid, session and process group", role, pid, stat)
	}
	t.Logf("test child %s: pid %d, started %d clock ticks after boot, uid %d, session %d, process group %d, parent %d, state %s, command %q",
		role, pid, stat.Start, stat.UID, stat.Session, stat.Group, stat.Parent, stat.State, stat.program())
	*c = append(*c, installedEndChild{role: role, pid: pid, stat: stat, seen: true})
	return stat
}

func (c *installedEndChildren) recordBorn(t *testing.T, role string, pid int, born map[int]procStat, leader int) procStat {
	t.Helper()
	identity, ok := born[pid]
	if own := os.Getuid(); !ok || !identity.identified() || identity.UID != own || identity.Session != leader || identity.Group != leader {
		t.Fatalf("test setup: the test child %s, pid %d, was read at its start as %+v (read: %v), want its start time, this test's uid %d, and the session and process group of the leader %d",
			role, pid, identity, ok, own, leader)
	}
	t.Logf("test child %s: pid %d, read by the leader at its start: started %d clock ticks after boot, uid %d, session %d, process group %d, parent %d",
		role, pid, identity.Start, identity.UID, identity.Session, identity.Group, identity.Parent)
	*c = append(*c, installedEndChild{role: role, pid: pid, stat: identity, seen: true})
	stat, alive := statOf(pid)
	if !alive || stat.Start != identity.Start {
		t.Logf("test child %s: pid %d, ended and reaped when this test read it", role, pid)
		return procStat{}
	}
	t.Logf("test child %s: pid %d, still there when this test read it: state %s, command %q", role, pid, stat.State, stat.program())
	return stat
}

func installedEndBorn(t *testing.T, path string) map[int]procStat {
	t.Helper()
	read, _ := os.ReadFile(path)
	born := map[int]procStat{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(read)), "\n") {
		words := strings.SplitN(line, " ", 3)
		if len(words) != 3 {
			continue
		}
		pid, err := strconv.Atoi(words[0])
		if err != nil {
			t.Fatalf("%s holds %q, which names no pid", path, line)
		}
		uid, err := strconv.Atoi(words[1])
		if err != nil {
			uid = -1
		}
		if stat, ok := statFrom([]byte(words[2]), uid, ""); ok {
			born[pid] = stat
		}
	}
	return born
}

func (c installedEndChildren) left() []string {
	var left []string
	for _, child := range c {
		if stat, ok := statOf(child.pid); ok && child.seen && stat.Start == child.stat.Start {
			left = append(left, fmt.Sprintf("%s, pid %d: %+v", child.role, child.pid, stat))
		}
	}
	return left
}

func installedEndRoles(t *testing.T, path string) map[string][]int {
	t.Helper()
	read, _ := os.ReadFile(path)
	roles := map[string][]int{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(read)), "\n") {
		role, number, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(number)
		if err != nil {
			t.Fatalf("%s holds %q, which names no pid", path, line)
		}
		roles[role] = append(roles[role], pid)
	}
	return roles
}

func TestTheInstalledEndEndsEveryGroupOfItsSessionAndNoOtherSession(t *testing.T) {
	t.Parallel()
	legion := installedEndLegion(t)
	environ := hostEnviron(t, productBoundsEnv)
	dir := t.TempDir()
	pids, input := filepath.Join(dir, "pids"), filepath.Join(dir, "input")
	signals, started, born := filepath.Join(dir, "signals"), filepath.Join(dir, "children"), filepath.Join(dir, "born")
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
	target := exec.Command("sh", "-c", aTargetSessionWithTwoGroups, "target", pids, input, legion, string(run), signals, started, born)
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
	roles := testwait.Until(t, "the target session's leader to name its run helper and its first waiter", func() (map[string][]int, bool) {
		roles := installedEndRoles(t, started)
		return roles, len(roles["run_helper"]) == 1 && len(roles["waiter"]) >= 1
	})
	members := []struct {
		what, command       string
		pid, group, session int
	}{
		{"the target session's leader", "", leader, leader, leader},
		{"the target session's second process group", "sleep 86400", group, group, leader},
		{"the separate session of the same user", "sleep 86400", control, control, control},
	}
	testwait.Until(t, "test setup: each process in its group and session (the last read lists their stats)", func() (string, bool) {
		var read []string
		every := true
		for _, m := range members {
			stat, ok := statOf(m.pid)
			read = append(read, fmt.Sprintf("%s, pid %d: %+v", m.what, m.pid, stat))
			every = every && ok && stat.running() && (m.command == "" || stat.Command == m.command) && stat.Group == m.group && stat.Session == m.session
		}
		return strings.Join(read, "; "), every
	})
	var children installedEndChildren
	leaderStat := children.record(t, "the target session's leader", leader)
	atStart := installedEndBorn(t, born)
	if stat := children.recordBorn(t, "the run helper the leader started and killed", roles["run_helper"][0], atStart, leader); stat.State != "" {
		t.Errorf("the run helper, pid %d, reads %+v once the leader killed it, want it ended and reaped", roles["run_helper"][0], stat)
	}
	children.record(t, "the target session's second process group", group)
	controlStat := children.record(t, "the separate session of the same user", control)
	children.recordBorn(t, "the leader's first waiter", roles["waiter"][0], atStart, leader)
	if own := os.Getuid(); controlStat.UID != own || leaderStat.UID != own {
		t.Fatalf("test setup: the separate session's process runs as uid %d and the target's leader as uid %d, want both as this test's uid %d", controlStat.UID, leaderStat.UID, own)
	}

	refused := startHelperOf(t, legion, environ, paneuser.OpEnd)
	children.record(t, "the end asked to end the session -1", refused.cmd.Process.Pid)
	refused.ask(paneuser.Request{Op: paneuser.OpEnd, Path: os.Getenv("PATH"), Body: body(t, paneuser.EndRequest{Session: -1})})
	var refusal paneuser.ActLine
	oneAnswer(t, refused, &refusal)
	t.Logf("the end asked to end the session -1 exited 0 and answered %+v", refusal)
	if refusal.Kind != paneuser.LineDone || !strings.Contains(refusal.Error, "the session to end is -1") {
		t.Errorf("the end of the session -1 answered %+v, want a done line that refuses the session -1", refusal)
	}
	for _, m := range members {
		if stat, ok := statOf(m.pid); !ok || !stat.running() {
			t.Errorf("%s, pid %d, reads %+v once the end refused the session -1, want it running: a refused end signals nothing", m.what, m.pid, stat)
		}
	}
	read, _ := os.ReadFile(signals)
	if logged := strings.TrimSpace(string(read)); logged != "" {
		t.Errorf("the target session's leader logged the signals %q once the end refused the session -1, want none: a refused end signals nothing", logged)
	}
	t.Logf("the target session's leader logged no signal once the end refused the session -1")

	ender := startHelperOf(t, legion, environ, paneuser.OpEnd)
	children.record(t, "the end asked to end the target session", ender.cmd.Process.Pid)
	ender.ask(paneuser.Request{Op: paneuser.OpEnd, Path: os.Getenv("PATH"), Body: body(t, paneuser.EndRequest{Session: leader})})
	var ended paneuser.ActLine
	oneAnswer(t, ender, &ended)
	t.Logf("the end asked to end the session %d exited 0 and answered %+v", leader, ended)
	if ended.Kind != paneuser.LineDone || ended.Error != "" {
		t.Errorf("the end of the session %d answered %+v, want a done line with no error", leader, ended)
	}
	testwait.Receive(t, "the target session's leader to be ended and reaped", reaped)
	if status, ok := target.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Errorf("the target session's leader ended with %v, want it killed: it outlives the TERM it logs", target.ProcessState)
	}
	read, _ = os.ReadFile(signals)
	if logged := strings.TrimSpace(string(read)); !strings.Contains(logged, "TERM") {
		t.Errorf("the target session's leader logged %q by the time the end of its session answered, want the TERM that end sends: a log that misses it would miss one from the refused end too", logged)
	} else {
		t.Logf("the target session's leader ended with %v and logged %q from the end of its session", target.ProcessState, logged)
	}
	testwait.Until(t, fmt.Sprintf("the target session's second process group, pid %d, to be ended and reaped (the last read is its stat)", group), func() (procStat, bool) {
		stat, ok := statOf(group)
		return stat, !ok
	})
	if stat, ok := statOf(control); !ok || !stat.running() || stat.Session != control {
		t.Errorf("the separate session %d reads %+v once the end of the session %d answered, want it running: an end takes its own session alone", control, stat, leader)
	}
	if stat, ok := statOf(control); ok && stat.Start == controlStat.Start {
		_ = syscall.Kill(control, syscall.SIGKILL)
	}
	testwait.Until(t, fmt.Sprintf("the separate session's process, pid %d, to be reaped once this test killed it after the end (the last read is its stat)", control), func() (procStat, bool) {
		stat, ok := statOf(control)
		return stat, !ok || stat.Start != controlStat.Start
	})
	t.Logf("the separate session's process, pid %d, was killed by this test and reaped after it outlived the end", control)
	atStart = installedEndBorn(t, born)
	for _, waiter := range installedEndRoles(t, started)["waiter"][1:] {
		children.recordBorn(t, "a later waiter of the leader", waiter, atStart, leader)
	}
	testwait.Until(t, "every test child to be ended and reaped (the last read lists those still there)", func() (string, bool) {
		left := children.left()
		return strings.Join(left, "; "), len(left) == 0
	})
	t.Logf("every one of the %d test children was ended and reaped", len(children))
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
		`kill -STOP "$1" 2>/dev/null; pkill -STOP -u "$me" -f "pane-host [e]nd"; sleep 0.02; done`
	argv := []string{"sh", "-c", `echo "$PPID" >"$1"; echo "$$" >>"$1"; ` +
		`setsid sh -c '` + stopper + `' stopper "$PPID" & ` +
		`echo "$!" >>"$1"; trap '' TERM; exec sleep 86400`, "sh", pids}
	t.Cleanup(func() {
		kill := []string{"sh", "-c", `kill -KILL "$@" 2>/dev/null; pkill -KILL -u "$(id -u)" -f "pane-host [e]nd"; exit 0`, "sh"}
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
		left := childrenOfThisProcess(t, "pane-host")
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
