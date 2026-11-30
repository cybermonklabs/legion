package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// hostEnviron is the environment a helper these tests start runs under: a PATH, a home of the
// test's own, the marker that makes a copy of this test binary run as `legion` (TestMain), the
// deadline that binds what that copy starts, and whatever the row adds. It is written out rather
// than taken from this process, so a row that reads the names the helper received reads exactly
// what it was given.
func hostEnviron(t *testing.T, add ...string) []string {
	t.Helper()
	environ := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		testMainEnv + "=1",
	}
	environ = append(environ, testDeadlineEnviron()...)
	return append(environ, add...)
}

// helper is one `legion worker-shim host <op>` a test started as a copy of this test binary,
// with its input and its answers in hand. It is the daemon's own end of the protocol, written
// out here, so that a row reads what the helper answers to a request the row wrote itself; the
// round-trip test below runs the daemon's real end instead (paneuser's switch).
type helper struct {
	t      *testing.T
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Reader
	said   bytes.Buffer
}

// startHelper starts the helper for op. Its own process group makes the cleanup's kill reach
// whatever the helper still holds, whichever way the row ended.
func startHelper(t *testing.T, environ []string, op string) *helper {
	t.Helper()
	h := &helper{t: t, cmd: exec.Command(legionCopy(t), "worker-shim", "host", op)}
	h.cmd.Env = environ
	h.cmd.Stderr = &h.said
	h.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	input, err := h.cmd.StdinPipe()
	if err != nil {
		t.Fatalf("the helper's input: %v", err)
	}
	h.input = input
	output, err := h.cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("the helper's output: %v", err)
	}
	h.output = bufio.NewReader(output)
	if err := h.cmd.Start(); err != nil {
		t.Fatalf("start the helper: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGKILL)
		_ = h.input.Close()
		_ = h.cmd.Wait()
	})
	return h
}

// ask writes request on the helper's input, as the daemon's switch writes it.
func (h *helper) ask(request paneuser.Request) {
	h.t.Helper()
	line, err := json.Marshal(request)
	if err != nil {
		h.t.Fatalf("the request: %v", err)
	}
	if _, err := h.input.Write(append(line, '\n')); err != nil {
		h.t.Fatalf("write the request: %v", err)
	}
}

// answers is every line the helper wrote, read to the end of its output.
func (h *helper) answers() []string {
	h.t.Helper()
	var lines []string
	for {
		line, err := h.output.ReadString('\n')
		if line = strings.TrimRight(line, "\n"); line != "" {
			lines = append(lines, line)
		}
		if err != nil {
			return lines
		}
	}
}

// ended closes the helper's input, as the daemon does once its op is over, and answers the
// status it exited with and what it printed on standard error.
func (h *helper) ended() (int, string) {
	h.t.Helper()
	_ = h.input.Close()
	var exit *exec.ExitError
	if err := h.cmd.Wait(); err != nil && !errors.As(err, &exit) {
		h.t.Fatalf("wait for the helper: %v", err)
	}
	return h.cmd.ProcessState.ExitCode(), h.said.String()
}

// oneAnswer is the single line op answered, read into answer, failing the row where the helper
// wrote another number of lines or exited other than 0.
func oneAnswer(t *testing.T, h *helper, answer any) {
	t.Helper()
	lines := h.answers()
	code, said := h.ended()
	if code != 0 || len(lines) != 1 {
		t.Fatalf("the helper exited %d with the lines %q and the standard error %q, want 0 and one line", code, lines, said)
	}
	if err := json.Unmarshal([]byte(lines[0]), answer); err != nil {
		t.Fatalf("read the answer %q: %v", lines[0], err)
	}
}

// body is request as a Request's Body, which is what the daemon's switch writes there.
func body(t *testing.T, request any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("the op's request: %v", err)
	}
	return raw
}

// printsItsPlace is a program that writes its working directory and one variable of its
// environment on standard output, a word on standard error, and exits 3. A row puts it in a
// directory the request's PATH names and runs it by its bare name, so a helper that did not set
// PATH from the request would not find it at all.
const printsItsPlace = "#!/bin/sh\npwd\necho \"$ELAN_HOME\"\necho 'and this on standard error' >&2\nexit 3\n"

// sleepsInItsGroup is a program that writes its own pid and the pid of a child of its own into
// the file its first argument names, and then waits for that child: the two processes of one
// group, which a row reads to see that the stop reached the group and not the one process the
// helper holds.
const sleepsInItsGroup = "#!/bin/sh\necho $$ >\"$1\"\nsleep 600 &\necho $! >>\"$1\"\nwait\n"

// pidsIn is the pids a run of sleepsInItsGroup wrote, and nothing while it has not written both.
func pidsIn(t *testing.T, path string) []int {
	t.Helper()
	read, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pids []int
	for _, line := range strings.Fields(string(read)) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatalf("%s holds %q, which is no pid", path, line)
		}
		pids = append(pids, pid)
	}
	return pids
}

// alive reports whether the process pid is still there. A signal 0 that is refused for want of
// permission found the process — under the Job's sudo the helper's children are another user's
// — and one that answers ESRCH found none.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// waitForTheGroupToGo fails t unless every pid is gone within the bound.
func waitForTheGroupToGo(t *testing.T, pids []int) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, time.Minute), testwait.Poll,
		fmt.Sprintf("the run's whole process group %v to go", pids), func() bool {
			return !slices.ContainsFunc(pids, alive)
		})
}

// `legion worker-shim host <op>` answers each op it makes from the one request the daemon writes
// on its standard input: who it is (self-test), whether this user may read a path (can-read),
// and what a program printed and exited with (run). The helper is alone here — the daemon's end
// is the switch, which the round-trip below runs — so each row writes the request itself.
func TestWorkerShimHostAnswersEachOp(t *testing.T) {
	t.Parallel()

	t.Run("self-test", func(t *testing.T) {
		t.Parallel()
		environ := hostEnviron(t, "ELAN_HOME=/opt/elan")
		h := startHelper(t, environ, paneuser.OpSelfTest)
		h.ask(paneuser.Request{Op: paneuser.OpSelfTest, Path: os.Getenv("PATH")})

		var answer paneuser.SelfTestAnswer
		oneAnswer(t, h, &answer)

		if answer.UID != os.Getuid() || answer.GID != os.Getgid() {
			t.Errorf("the self-test answers uid %d gid %d, want %d and %d", answer.UID, answer.GID, os.Getuid(), os.Getgid())
		}
		if answer.PID != h.cmd.Process.Pid {
			t.Errorf("the self-test answers the pid %d, want the helper's own %d", answer.PID, h.cmd.Process.Pid)
		}
		mine, err := os.Getgroups()
		if err != nil {
			t.Fatalf("read this process's groups: %v", err)
		}
		slices.Sort(mine)
		answered := slices.Clone(answer.Groups)
		slices.Sort(answered)
		if !slices.Equal(answered, mine) {
			t.Errorf("the self-test answers the groups %v, want this process's own %v", answered, mine)
		}
		var names []string
		for _, entry := range environ {
			name, _, _ := strings.Cut(entry, "=")
			names = append(names, name)
		}
		slices.Sort(names)
		if !slices.Equal(answer.Names, names) {
			t.Errorf("the self-test answers the names %q, want the names it was given, %q", answer.Names, names)
		}
		for _, entry := range environ {
			if _, value, _ := strings.Cut(entry, "="); value != "" && slices.Contains(answer.Names, value) {
				t.Errorf("the self-test answers the value %q, and it answers names alone", value)
			}
		}
	})

	t.Run("can-read", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		readable, unreadable, absent := filepath.Join(dir, "readable"), filepath.Join(dir, "unreadable"), filepath.Join(dir, "absent")
		for path, mode := range map[string]os.FileMode{readable: 0o600, unreadable: 0} {
			if err := os.WriteFile(path, []byte("a key the daemon read"), mode); err != nil {
				t.Fatal(err)
			}
		}
		h := startHelper(t, hostEnviron(t), paneuser.OpCanRead)
		h.ask(paneuser.Request{Op: paneuser.OpCanRead, Path: os.Getenv("PATH"),
			Body: body(t, paneuser.CanReadRequest{Paths: []string{readable, unreadable, absent}})})

		lines := h.answers()
		if code, said := h.ended(); code != 0 || len(lines) != 3 {
			t.Fatalf("the helper exited %d with the lines %q and the standard error %q, want 0 and one line a path", code, lines, said)
		}
		// Root reads a file of any mode, so under a root test process the unreadable file is
		// readable: that is what the kernel answers, and what the daemon's probe would be told.
		for i, want := range []paneuser.CanReadAnswer{
			{Path: readable, Readable: true},
			{Path: unreadable, Readable: os.Getuid() == 0},
			{Path: absent, Readable: false},
		} {
			var answer paneuser.CanReadAnswer
			if err := json.Unmarshal([]byte(lines[i]), &answer); err != nil {
				t.Fatalf("read the answer %q: %v", lines[i], err)
			}
			switch {
			case answer.Path != want.Path || answer.Readable != want.Readable:
				t.Errorf("can-read answered %+v, want %s readable %t", answer, want.Path, want.Readable)
			case answer.Readable && answer.Why != "":
				t.Errorf("can-read says %s is readable and gives the reason %q", answer.Path, answer.Why)
			case !answer.Readable && answer.Why == "":
				t.Errorf("can-read says %s is unreadable and says nothing of why", answer.Path)
			}
		}
	})

	t.Run("run", func(t *testing.T) {
		t.Parallel()
		tools, where := t.TempDir(), t.TempDir()
		if err := execfile.Write(filepath.Join(tools, "prints-its-place"), []byte(printsItsPlace), 0o755); err != nil {
			t.Fatal(err)
		}
		h := startHelper(t, hostEnviron(t), paneuser.OpRun)
		h.ask(paneuser.Request{Op: paneuser.OpRun, Path: tools,
			Body: body(t, paneuser.RunRequest{Argv: []string{"prints-its-place"}, Dir: where, Env: map[string]string{"ELAN_HOME": "/opt/elan"}})})

		var answer paneuser.RunAnswer
		oneAnswer(t, h, &answer)

		if answer.Exit != 3 || answer.Error != "" {
			t.Errorf("the run answered the status %d and the error %q, want 3 and none", answer.Exit, answer.Error)
		}
		// The program is found by its bare name on the request's PATH, which sudo's secure_path
		// had replaced, and it runs in the directory the request names with the variable the
		// request adds to the helper's own environment.
		if want := where + "\n/opt/elan\n"; answer.Stdout != want {
			t.Errorf("the run answered the output %q, want %q", answer.Stdout, want)
		}
		if want := "and this on standard error\n"; answer.Stderr != want {
			t.Errorf("the run answered the standard error %q, want %q", answer.Stderr, want)
		}
	})
}

// A helper ends the process group of every child it started as soon as the daemon closes its
// input. That close is the only stop there is: the daemon runs as another user and may signal no
// process of the pane user's. The run's child starts a child of its own, and both write their
// pids, so the row reads that the whole group went and not the one process the helper holds.
func TestWorkerShimHostEndsItsGroupWhenItsInputCloses(t *testing.T) {
	t.Parallel()
	tools, where := t.TempDir(), t.TempDir()
	pids := filepath.Join(where, "pids")
	if err := execfile.Write(filepath.Join(tools, "sleeps-in-its-group"), []byte(sleepsInItsGroup), 0o755); err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, hostEnviron(t), paneuser.OpRun)
	// The program itself is found on the directory the request names, and the `sleep` it starts
	// on the machine's own PATH after it.
	h.ask(paneuser.Request{Op: paneuser.OpRun, Path: tools + string(filepath.ListSeparator) + os.Getenv("PATH"),
		Body: body(t, paneuser.RunRequest{Argv: []string{"sleeps-in-its-group", pids}, Dir: where})})

	testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, time.Minute), testwait.Poll,
		"the run's child and its own child to write their pids", func() bool { return len(pidsIn(t, pids)) == 2 })
	group := pidsIn(t, pids)

	if err := h.input.Close(); err != nil {
		t.Fatalf("close the helper's input: %v", err)
	}

	var answer paneuser.RunAnswer
	lines := h.answers()
	if code, said := h.ended(); code != 0 || len(lines) != 1 {
		t.Fatalf("the helper exited %d with the lines %q and the standard error %q, want 0 and one line", code, lines, said)
	}
	if err := json.Unmarshal([]byte(lines[0]), &answer); err != nil {
		t.Fatalf("read the answer %q: %v", lines[0], err)
	}
	if answer.Exit != -1 || !strings.Contains(answer.Error, "process group was ended") {
		t.Errorf("the run answered the status %d and the error %q, want -1 and a group that was ended", answer.Exit, answer.Error)
	}
	waitForTheGroupToGo(t, group)
}

// paneUserForTheSwitch is the account the round-trip runs its helpers as, and the sudo it runs
// them through: in CI and in this pod, this process's own user and no sudo, so the helper is a
// copy of this test binary run as the same user and what the row reads is the protocol itself;
// in the Job of the live check, where LEGION_TEST_PANE_USER names a second Unix user and
// LEGION_TEST_SUDO the real sudo, the deployment's own pane user through the operator's rule.
func paneUserForTheSwitch(t *testing.T) (paneuser.Account, string) {
	t.Helper()
	if name := os.Getenv("LEGION_TEST_PANE_USER"); name != "" {
		account, err := paneuser.Lookup(name)
		if err != nil {
			t.Fatalf("LEGION_TEST_PANE_USER names %s: %v", name, err)
		}
		sudo := os.Getenv("LEGION_TEST_SUDO")
		if sudo == "" {
			t.Fatal("LEGION_TEST_PANE_USER is set and LEGION_TEST_SUDO is not: a run as another user needs the sudo the operator's rule admits")
		}
		return account, sudo
	}
	me, err := user.Current()
	if err != nil {
		t.Fatalf("read this process's own user: %v", err)
	}
	uid, err := strconv.Atoi(me.Uid)
	if err != nil {
		t.Fatalf("this process's uid is %q, which is no number", me.Uid)
	}
	gid, err := strconv.Atoi(me.Gid)
	if err != nil {
		t.Fatalf("this process's gid is %q, which is no number", me.Gid)
	}
	return paneuser.Account{Name: me.Username, UID: uid, GID: gid, Home: me.HomeDir}, ""
}

// paneDir is a directory of the round-trip's own, made under its one temporary directory with
// the mode the helper needs of it: 0755 for one it only reads and runs from, 0777 for one it
// writes a file into. It stands in for the state directory a daemon under a pane user prepares
// (paneuser.Modes), which is boot's to make and no test's.
func paneDir(t *testing.T, under, name string, mode os.FileMode) string {
	t.Helper()
	dir := filepath.Join(under, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The daemon's real switch and the real helper, over the real protocol: one op per row, each
// request written by the switch and each answer read by it.
//
// The daemon's environment here holds the three credentials a tmux daemon carries — its database
// URL, its database password and its own NATS seed — and the switch is given the environment the
// daemon computes for the pane user from it (tmux.PaneUserEnvironment, which drops those three
// with everything else Legion owns, drops the names of the daemon's own account, and gives the
// pane user's own HOME, USER and LOGNAME), which is what every helper runs under. The last row
// reads that none of the three reached the helper.
//
// The rows of the ops a later work item adds — `gate`, `warm-codegraph`, `warm-codegraph-run`,
// `workspace` (with the lock, slot and token the daemon answers on the helper's own input),
// `configure-credential`, `find-session` and `carry-session` — belong here beside these, and are
// written with those ops. None of them is written yet, and nothing here stands in for one.
func TestTheRealSwitchRoundTripsEachOpWithTheHost(t *testing.T) {
	t.Parallel()
	account, sudo := paneUserForTheSwitch(t)
	legion, err := filepath.Abs(legionCopy(t))
	if err != nil {
		t.Fatalf("the path of this test binary: %v", err)
	}
	// One directory for everything the rows write, which the helper must be able to walk into:
	// Go's t.TempDir makes its tree the test user's own, and under the Job's sudo the helper is
	// another user. In CI and in this pod it is the same user and this gives away nothing it did
	// not already reach.
	under := t.TempDir()
	for at := under; strings.HasPrefix(at, os.TempDir()) && at != os.TempDir(); at = filepath.Dir(at) {
		if err := os.Chmod(at, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stateDir := paneDir(t, under, "state", 0o755)
	tools := paneDir(t, under, "tools", 0o755)
	if err := execfile.Write(filepath.Join(tools, "prints-its-place"), []byte(printsItsPlace), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(tools, "sleeps-in-its-group"), []byte(sleepsInItsGroup), 0o755); err != nil {
		t.Fatal(err)
	}

	const planted = "a-value-no-pane-may-hold"
	dsn := "postgres://acme:" + planted + "@db.internal.example/widgets"
	theDaemonsOwn := []string{
		"LEGION_POSTGRES_DSN=" + dsn,
		"PGPASSWORD=" + planted,
		"NATS_DAEMON_NKEY_SEED=" + planted,
		"ELAN_HOME=/opt/elan",
		"PATH=" + tools + string(filepath.ListSeparator) + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
	}
	theDaemonsKeys := []string{"LEGION_POSTGRES_DSN", "PGPASSWORD", "NATS_DAEMON_NKEY_SEED"}

	var paneEnviron []string
	for name, value := range tmux.PaneUserEnvironment(theDaemonsOwn, stateDir, account) {
		paneEnviron = append(paneEnviron, name+"="+value)
	}
	slices.Sort(paneEnviron)
	// The marker that makes a copy of this test binary run as `legion`, which the daemon's own
	// environment cannot carry: the pane environment drops every LEGION_* name, this one among them.
	paneEnviron = append(paneEnviron, testMainEnv+"=1")
	paneEnviron = append(paneEnviron, testDeadlineEnviron()...)

	host, err := paneuser.NewSwitch(account, paneEnviron, sudo, legion)
	if err != nil {
		t.Fatalf("the switch: %v", err)
	}

	// lines is every answer line of one op, read as the switch hands them over.
	lines := func(got *[][]byte) func([]byte) error {
		return func(line []byte) error {
			*got = append(*got, slices.Clone(line))
			return nil
		}
	}

	t.Run("self-test", func(t *testing.T) {
		t.Parallel()
		var got [][]byte
		if err := host.Host(t.Context(), paneuser.OpSelfTest, nil, lines(&got)); err != nil {
			t.Fatalf("the self-test op: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("the self-test answered %d lines, want one", len(got))
		}
		var answer paneuser.SelfTestAnswer
		if err := json.Unmarshal(got[0], &answer); err != nil {
			t.Fatalf("read the answer %q: %v", got[0], err)
		}
		if answer.UID != account.UID || answer.GID != account.GID {
			t.Errorf("the helper ran as uid %d gid %d, want the pane user %s, uid %d gid %d", answer.UID, answer.GID, account.Name, account.UID, account.GID)
		}
		if answer.PID <= 0 {
			t.Errorf("the self-test answers the pid %d", answer.PID)
		}
	})

	t.Run("can-read", func(t *testing.T) {
		t.Parallel()
		key := filepath.Join(stateDir, "a-key-of-the-daemons")
		if err := os.WriteFile(key, []byte("the daemon's own"), 0o600); err != nil {
			t.Fatal(err)
		}
		open := filepath.Join(stateDir, "a-file-every-pane-reads")
		if err := os.WriteFile(open, []byte("a launch's own"), 0o644); err != nil {
			t.Fatal(err)
		}
		var got [][]byte
		if err := host.Host(t.Context(), paneuser.OpCanRead, paneuser.CanReadRequest{Paths: []string{open, key}}, lines(&got)); err != nil {
			t.Fatalf("the can-read op: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("can-read answered %d lines, want one a path", len(got))
		}
		for i, want := range []string{open, key} {
			var answer paneuser.CanReadAnswer
			if err := json.Unmarshal(got[i], &answer); err != nil {
				t.Fatalf("read the answer %q: %v", got[i], err)
			}
			// The 0600 file is the daemon's own. Where the helper is the same user, as in CI
			// and in this pod, that user reads it; the Job's second user may not, which is the
			// whole of what the probe asks.
			readable := want == open || sudo == ""
			if answer.Path != want || answer.Readable != readable {
				t.Errorf("can-read answered %+v, want %s readable %t", answer, want, readable)
			}
		}
	})

	t.Run("run", func(t *testing.T) {
		t.Parallel()
		where := paneDir(t, under, "run", 0o777)
		var got [][]byte
		request := paneuser.RunRequest{Argv: []string{"prints-its-place"}, Dir: where, Env: map[string]string{"ELAN_HOME": "/srv/elan"}}
		if err := host.Host(t.Context(), paneuser.OpRun, request, lines(&got)); err != nil {
			t.Fatalf("the run op: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("the run answered %d lines, want one", len(got))
		}
		var answer paneuser.RunAnswer
		if err := json.Unmarshal(got[0], &answer); err != nil {
			t.Fatalf("read the answer %q: %v", got[0], err)
		}
		if answer.Exit != 3 || answer.Error != "" {
			t.Errorf("the run answered the status %d and the error %q, want 3 and none", answer.Exit, answer.Error)
		}
		if want := where + "\n/srv/elan\n"; answer.Stdout != want {
			t.Errorf("the run answered the output %q, want %q", answer.Stdout, want)
		}
		if want := "and this on standard error\n"; answer.Stderr != want {
			t.Errorf("the run answered the standard error %q, want %q", answer.Stderr, want)
		}
	})

	t.Run("a deadline ends the child's group", func(t *testing.T) {
		t.Parallel()
		where := paneDir(t, under, "deadline", 0o777)
		pids := filepath.Join(where, "pids")
		ctx, passed := context.WithDeadline(t.Context(), time.Now().Add(testwait.Bounded(t, 5*time.Second, time.Minute)))
		defer passed()

		var got [][]byte
		done := make(chan error, 1)
		go func() {
			done <- host.Host(ctx, paneuser.OpRun, paneuser.RunRequest{Argv: []string{"sleeps-in-its-group", pids}, Dir: where}, lines(&got))
		}()
		testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, time.Minute), testwait.Poll,
			"the run's child and its own child to write their pids", func() bool { return len(pidsIn(t, pids)) == 2 })
		group := pidsIn(t, pids)

		if err := testwait.Receive(t, "the run to end at its deadline", done); err != nil {
			t.Fatalf("the run op: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("the run answered %d lines, want one", len(got))
		}
		var answer paneuser.RunAnswer
		if err := json.Unmarshal(got[0], &answer); err != nil {
			t.Fatalf("read the answer %q: %v", got[0], err)
		}
		if answer.Exit != -1 || !strings.Contains(answer.Error, "process group was ended") {
			t.Errorf("the run answered the status %d and the error %q, want -1 and a group that was ended", answer.Exit, answer.Error)
		}
		waitForTheGroupToGo(t, group)
	})

	t.Run("the daemon's own keys reach no helper", func(t *testing.T) {
		t.Parallel()
		// What the helper itself was given, as it read its own environment.
		var got [][]byte
		if err := host.Host(t.Context(), paneuser.OpSelfTest, nil, lines(&got)); err != nil {
			t.Fatalf("the self-test op: %v", err)
		}
		var answer paneuser.SelfTestAnswer
		if err := json.Unmarshal(got[0], &answer); err != nil {
			t.Fatalf("read the answer %q: %v", got[0], err)
		}
		for _, name := range theDaemonsKeys {
			if slices.Contains(answer.Names, name) {
				t.Errorf("the helper was given %s, which is the daemon's own", name)
			}
		}
		if !slices.Contains(answer.Names, "ELAN_HOME") {
			t.Errorf("the helper was given the names %q, and the operator's own ELAN_HOME is not among them", answer.Names)
		}

		// And what it holds while it runs, read from /proc by a child of its own: under the
		// Job's sudo that file is the pane user's to read and no one else's, and here it is the
		// one process the daemon started, whose argv names the op.
		where := paneDir(t, under, "proc", 0o777)
		reads := paneDir(t, under, "proc-tools", 0o755)
		if err := execfile.Write(filepath.Join(reads, "reads-its-parent"),
			[]byte("#!/bin/sh\ntr '\\000' '\\n' </proc/$PPID/environ\necho ---\ntr '\\000' ' ' </proc/$PPID/cmdline\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		got = nil
		request := paneuser.RunRequest{Argv: []string{filepath.Join(reads, "reads-its-parent")}, Dir: where}
		if err := host.Host(t.Context(), paneuser.OpRun, request, lines(&got)); err != nil {
			t.Fatalf("the run op: %v", err)
		}
		var ran paneuser.RunAnswer
		if err := json.Unmarshal(got[0], &ran); err != nil {
			t.Fatalf("read the answer %q: %v", got[0], err)
		}
		if ran.Exit != 0 {
			t.Fatalf("the read of the helper's own /proc exited %d: %s%s", ran.Exit, ran.Stdout, ran.Stderr)
		}
		held, argv, _ := strings.Cut(ran.Stdout, "\n---\n")
		for _, name := range theDaemonsKeys {
			for _, entry := range strings.Split(held, "\n") {
				if held, _, _ := strings.Cut(entry, "="); held == name {
					t.Errorf("the helper holds %s, which is the daemon's own", name)
				}
			}
		}
		if strings.Contains(ran.Stdout, planted) {
			t.Error("the helper holds a value only the daemon may hold")
		}
		if !strings.Contains(argv, "worker-shim host "+paneuser.OpRun) {
			t.Errorf("the helper's command line is %q, want the op it was started for", argv)
		}
	})
}
