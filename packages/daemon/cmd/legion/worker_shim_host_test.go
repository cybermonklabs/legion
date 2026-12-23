package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// hostEnviron is the environment a helper these tests start runs under: a PATH, a home of the
// test's own, the marker that makes a copy of this test binary run as `legion` (TestMain), what a
// copy takes from this binary (legionCopyEnviron: the deadline and span that bind what that copy
// starts, and GORACE), and whatever the row adds. It is written out rather than taken from this
// process, so a row that reads the names the helper received reads exactly what it was given.
func hostEnviron(t *testing.T, add ...string) []string {
	t.Helper()
	environ := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		testMainEnv + "=1",
	}
	environ = append(environ, legionCopyEnviron()...)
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

// startHelper starts the helper for op in a session of its own, as the daemon's switch starts one
// (paneuser's Host), so the cleanup reaches whatever the helper still holds, whichever way the row
// ended: it closes the helper's input first, which is how the daemon stops a helper and which the
// helper answers by ending the group of every child it started, and then ends every process left
// in the helper's session (paneuser.EndSession), the child groups of a helper that did not stop
// among them. A helper the row already waited for is reaped, and its pid may since name another
// process's session, so the cleanup ends nothing of it.
func startHelper(t *testing.T, environ []string, op string) *helper {
	t.Helper()
	h := &helper{t: t, cmd: exec.Command(legionCopy(t), "worker-shim", "host", op)}
	h.cmd.Env = environ
	h.cmd.Stderr = &h.said
	h.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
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
	// Taken before the cleanup is registered, so its own cleanup, which ends it, runs after this
	// one.
	ctx := testwait.Context(t)
	t.Cleanup(func() {
		_ = h.input.Close()
		if h.cmd.ProcessState != nil {
			return
		}
		if err := paneuser.EndSession(ctx, h.cmd.Process.Pid); err != nil {
			t.Errorf("end the session of the helper %d: %v", h.cmd.Process.Pid, err)
		}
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
// wrote another number of lines or exited other than 0, and by name where the helper has not ended
// its output before testwait.Receive gives up.
func oneAnswer(t *testing.T, h *helper, answer any) {
	t.Helper()
	every := make(chan []string, 1)
	go func() { every <- h.answers() }()
	lines := testwait.Receive(t, "the helper to answer and end its output", every)
	code, said := h.ended()
	if code != 0 || len(lines) != 1 {
		t.Fatalf("the helper exited %d with the lines %q and the standard error %q, want 0 and one line", code, lines, said)
	}
	if err := json.Unmarshal([]byte(lines[0]), answer); err != nil {
		t.Fatalf("read the answer %q: %v", lines[0], err)
	}
}

// heldSpell is how long a row watches a helper's output after the self-test's answer: a helper
// that exited at its answer ends its output within milliseconds, and one that holds for the
// daemon's reply ends it never.
const heldSpell = 500 * time.Millisecond

// heldSelfTest reads the self-test's one answer line into answer and fails t unless, that line
// written, the helper still runs, since the self-test holds until the daemon replies or its input
// ends (selfTest) and the daemon reads its /proc/<pid>/stat while it does: its output stays open
// for heldSpell. It then runs release, which how names, and fails t unless the helper then ends its
// output with nothing more written and exits 0.
func (h *helper) heldSelfTest(answer *paneuser.SelfTestAnswer, how string, release func() error) {
	h.t.Helper()
	line, err := h.output.ReadString('\n')
	if err != nil {
		code, said := h.ended()
		h.t.Fatalf("the self-test wrote %q and its output ended (%v); it exited %d with the standard error %q, want one answer line", line, err, code, said)
	}
	if err := json.Unmarshal([]byte(line), answer); err != nil {
		h.t.Fatalf("read the answer %q: %v", line, err)
	}
	rest := make(chan []string, 1)
	go func() { rest <- h.answers() }()
	select {
	case lines := <-rest:
		h.t.Fatalf("the self-test's output ended at its answer, after the lines %q, want the helper held until the daemon replies or its input ends", lines)
	case <-time.After(heldSpell):
	}
	if err := release(); err != nil {
		h.t.Fatalf("release the self-test (%s): %v", how, err)
	}
	if lines := testwait.Receive(h.t, "the self-test's output to end once "+how, rest); len(lines) != 0 {
		h.t.Errorf("the self-test wrote %q once %s, want nothing more", lines, how)
	}
	if code, said := h.ended(); code != 0 {
		h.t.Errorf("the self-test exited %d with the standard error %q once %s, want 0", code, said, how)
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
// helper holds. The child sleeps a day, longer than any test binary's deadline, so a group the
// stop missed is still there when waitForTheGroupToGo gives up, and never ends by itself into a
// pass.
const sleepsInItsGroup = "#!/bin/sh\necho $$ >\"$1\"\nsleep 86400 &\necho $! >>\"$1\"\nwait\n"

// groupEnded ends both answers the helper writes when it ended a run's whole process group, at the
// request's deadline or at the close of its input (worker_shim_host.go's hostSession.run).
const groupEnded = "process group was ended"

// pidsIn is the pids a run of sleepsInItsGroup has written to path so far, in the order it writes
// them: its own, which leads the group, and then its child's. It is nil while the file is absent
// or holds neither, so a row reads from its length whether the run wrote none, one or both
// (atItsDeadline).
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

// waitForTheGroupToGo fails t unless every pid goes before testwait.Until gives up: the end of a
// group takes the stop's grace and delay and its processes' exits, each as long as a loaded machine
// makes it.
func waitForTheGroupToGo(t testing.TB, pids []int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the run's whole process group %v to go (the last read lists those still there)", pids), func() (string, bool) {
		left := slices.DeleteFunc(slices.Clone(pids), func(pid int) bool { return !alive(pid) })
		return fmt.Sprint(left), len(left) == 0
	})
}

// `legion worker-shim host <op>` answers each op it makes from the one request the daemon writes
// on its standard input: who it is (self-test), whether this user may read a path (can-read),
// what a program printed and exited with (run), and, of the workspace op, the act the request
// names, which the prepare-review row reads. The helper is alone here — the daemon's end is the
// switch, which the round-trip below runs — so each row writes the request itself. The
// self-test's helper still runs after its answer, while the daemon reads its /proc entry, and
// exits 0 once the daemon replies, or once its input ends with no reply, writing nothing more.
func TestWorkerShimHostAnswersEachOp(t *testing.T) {
	t.Parallel()

	t.Run("self-test", func(t *testing.T) {
		t.Parallel()
		environ := hostEnviron(t, "ELAN_HOME=/opt/elan")
		h := startHelper(t, environ, paneuser.OpSelfTest)
		h.ask(paneuser.Request{Op: paneuser.OpSelfTest, Path: os.Getenv("PATH")})

		var answer paneuser.SelfTestAnswer
		h.heldSelfTest(&answer, "the daemon replied", func() error {
			_, err := h.input.Write([]byte("{}\n"))
			return err
		})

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

	t.Run("self-test whose input ends with no reply", func(t *testing.T) {
		t.Parallel()
		h := startHelper(t, hostEnviron(t), paneuser.OpSelfTest)
		h.ask(paneuser.Request{Op: paneuser.OpSelfTest, Path: os.Getenv("PATH")})

		var answer paneuser.SelfTestAnswer
		h.heldSelfTest(&answer, "its input ended with no reply", h.input.Close)
	})

	t.Run("can-read", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		readable, unreadable, absent := filepath.Join(dir, "readable"), filepath.Join(dir, "unreadable"), filepath.Join(dir, "absent")
		for path, mode := range map[string]os.FileMode{readable: 0o600, unreadable: 0} {
			if err := testexec.WriteFile(path, []byte("a key the daemon read"), mode); err != nil {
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

	t.Run("workspace prepare-review", func(t *testing.T) {
		t.Parallel()
		state := t.TempDir()
		// The helper is alone, so each preparation is refused before it asks the daemon for the
		// store lock it would take: what the done line carries is the refusal of the workspace
		// the request names, which is the act running here as a review preparation and not as an
		// act this helper makes no case for.
		refused := func(at paneuser.WorkspaceAt) string {
			t.Helper()
			wanted := paneuser.WorkspaceRequest{
				Act: paneuser.ActPrepareReview, Tools: map[string]string{"git": filepath.Join(state, "bin", "git")},
				Workspace: at, Base: strings.Repeat("b", 40), Head: strings.Repeat("a", 40),
			}
			h := startHelper(t, hostEnviron(t), paneuser.OpWorkspace)
			h.ask(paneuser.Request{Op: paneuser.OpWorkspace, Path: os.Getenv("PATH"), Body: body(t, wanted)})
			var done paneuser.ActLine
			oneAnswer(t, h, &done)
			if done.Kind != paneuser.LineDone {
				t.Fatalf("the prepare-review act wrote a %s line, want the act's own done line", done.Kind)
			}
			return done.Error
		}

		// A request that names no workspace directory, and one whose repository is no
		// `owner/name`: each refusal is the workspace's, so the workspace the request names
		// reached the act.
		if said := refused(paneuser.WorkspaceAt{Repo: "acme/widgets"}); !strings.Contains(said, "names no workspace directory") {
			t.Errorf("the prepare-review act answered %q, want the refusal of a request that names no workspace directory", said)
		}
		dir := filepath.Join(state, "workspaces", "acme", "widgets", "widgets-42")
		if said := refused(paneuser.WorkspaceAt{Dir: dir, Repo: "widgets"}); !strings.Contains(said, `"widgets"`) {
			t.Errorf("the prepare-review act answered %q, want the refusal naming the repository %q it was given", said, "widgets")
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

	testwait.Eventually(t, "the run's child and its own child to write their pids", func() bool { return len(pidsIn(t, pids)) == 2 })
	group := pidsIn(t, pids)

	if err := h.input.Close(); err != nil {
		t.Fatalf("close the helper's input: %v", err)
	}

	var answer paneuser.RunAnswer
	oneAnswer(t, h, &answer)
	if answer.Exit != -1 || !strings.Contains(answer.Error, groupEnded) {
		t.Errorf("the run answered the status %d and the error %q, want -1 and a group that was ended", answer.Exit, answer.Error)
	}
	waitForTheGroupToGo(t, group)
}

// The helper ends its program's whole group at the request's own deadline. The row never closes
// the helper's input, so nothing but the helper's own timer can end the group, and the answer
// names the deadline. Through the switch the daemon also closes the helper's input at that
// deadline, and the two race, so the switch's row reads only that the group ended.
func TestWorkerShimHostEndsItsGroupAtItsRequestsDeadline(t *testing.T) {
	t.Parallel()
	endsTheGroupAtTheDeadline(t, t, "sleeps-in-its-group", sleepsInItsGroup)
}

// endsTheGroupAtTheDeadline is TestWorkerShimHostEndsItsGroupAtItsRequestsDeadline over program,
// a script it writes as name, with the row's checks reported to report: t itself in the row, and a
// fatalRecorder of t's in a control of the row, which runs a program the row must fail.
func endsTheGroupAtTheDeadline(t *testing.T, report testing.TB, name, program string) {
	t.Helper()
	tools := t.TempDir()
	if err := execfile.Write(filepath.Join(tools, name), []byte(program), 0o755); err != nil {
		t.Fatal(err)
	}
	answer, group, _ := atItsDeadline(t, report, func(_ int, deadline time.Time) (paneuser.RunAnswer, []int, error) {
		where := t.TempDir()
		pids := filepath.Join(where, "pids")
		h := startHelper(t, hostEnviron(t), paneuser.OpRun)
		h.ask(paneuser.Request{Op: paneuser.OpRun, Path: tools + string(filepath.ListSeparator) + os.Getenv("PATH"),
			Deadline: deadline, Body: body(t, paneuser.RunRequest{Argv: []string{name, pids}, Dir: where})})
		var answer paneuser.RunAnswer
		oneAnswer(t, h, &answer)
		return answer, pidsIn(t, pids), nil
	})
	if want := "the request's deadline passed, and the program's whole process group was ended"; answer.Exit != -1 || answer.Error != want {
		report.Errorf("the run answered the status %d and the error %q, want -1 and %q", answer.Exit, answer.Error, want)
	}
	if len(group) != 2 {
		report.Fatalf("the run the row judges wrote the pids %v, want both, its program's own and its child's", group)
	}
	waitForTheGroupToGo(report, group)
}

// endsTheGroupThroughTheSwitch is TestTheRealSwitchRoundTripsEachOpWithTheHost's row "a deadline
// ends the child's group" over the program name, found on the PATH host gives its helpers and run
// in where, with the row's checks reported to report: t itself in the row, and a fatalRecorder of
// t's in a control of the row, which runs a program the row must fail.
func endsTheGroupThroughTheSwitch(t *testing.T, report testing.TB, host paneuser.Switch, where, name string) {
	t.Helper()
	answer, group, err := atItsDeadline(t, report, func(attempt int, deadline time.Time) (paneuser.RunAnswer, []int, error) {
		pids := filepath.Join(where, fmt.Sprintf("pids-%d", attempt))
		ctx, passed := context.WithDeadline(t.Context(), deadline)
		defer passed()
		var got [][]byte
		done := make(chan error, 1)
		go func() {
			done <- host.Host(ctx, paneuser.OpRun, paneuser.RunRequest{Argv: []string{name, pids}, Dir: where}, func(line []byte) error {
				got = append(got, slices.Clone(line))
				return nil
			})
		}()
		err := testwait.Receive(t, "the run to end at its deadline", done)
		// A helper the switch started only after the deadline gets its input closed at once: the
		// switch either hands back no line, where it closed the input before it wrote the
		// request, or the helper's answer of a run that never started (in this package's tests
		// the switch reads past the deadline for the rest of the binary's). Either run's program
		// wrote no pid, and atItsDeadline runs it again as it does any run whose program wrote
		// fewer than both.
		var answer paneuser.RunAnswer
		if len(got) > 1 {
			t.Fatalf("the run answered %d lines, want one", len(got))
		}
		if len(got) == 1 {
			if err := json.Unmarshal(got[0], &answer); err != nil {
				t.Fatalf("read the answer %q: %v", got[0], err)
			}
		}
		return answer, pidsIn(t, pids), err
	})
	if err != nil {
		report.Fatalf("the run op: %v", err)
	}
	// Through the switch the daemon closes the helper's input at the same deadline, and either
	// ends the group first, so either answer of an ended group is right here; the helper's own
	// deadline is read alone in TestWorkerShimHostEndsItsGroupAtItsRequestsDeadline.
	if answer.Exit != -1 || !strings.Contains(answer.Error, groupEnded) {
		report.Errorf("the run answered the status %d and the error %q, want -1 and a group that was ended", answer.Exit, answer.Error)
	}
	if len(group) != 2 {
		report.Fatalf("the run the row judges wrote the pids %v, want both, its program's own and its child's", group)
	}
	waitForTheGroupToGo(report, group)
}

// atItsDeadline runs a program in a group of its own under a request deadline span from now (run
// answers what the helper answered, the pids the program wrote and the op's own error), and
// answers the first run whose program wrote both its pids, its own and its child's. A deadline is
// set before the helper exists, and a loaded machine can start the helper, and so the program,
// only after it, or so shortly before it that the group is ended before the program has started
// its child: that run's program wrote fewer than both pids, so the row cannot read that the
// child's group ended, and it tested nothing of the child. The row then runs again with the
// deadline doubled — 5 s, 10 s, 20 s — and fails by name once twice the span would pass the run
// op's own bound (paneuser.Bound, which the switch holds the op to) or half of testwait.Remaining.
// A run whose program wrote both pids is the one the row judges, whatever its answer, and the row
// then reads that both processes went. A run that ended before its deadline fails the row at once,
// whatever it answered or wrote: a timer never fires early and load only ends a run later, so such
// a run is a helper that cut its deadline short, refused the run or never started, not a late
// start. testwait.Remaining bounds the runs, and each check reports to report: t itself in a row,
// and a fatalRecorder in a control of the row.
func atItsDeadline(t *testing.T, report testing.TB, run func(attempt int, deadline time.Time) (paneuser.RunAnswer, []int, error)) (paneuser.RunAnswer, []int, error) {
	report.Helper()
	for attempt, span := 1, firstDeadline; ; attempt, span = attempt+1, 2*span {
		deadline := time.Now().Add(span)
		answer, pids, err := run(attempt, deadline)
		if ended := time.Now(); ended.Before(deadline) {
			report.Fatalf("run %d ended at %s, before its deadline %s (the answer %+v, the pids %v, the op's error %v)", attempt, ended.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano), answer, pids, err)
		}
		switch {
		case len(pids) == 2:
			return answer, pids, err
		case len(pids) > 2:
			report.Fatalf("run %d wrote the pids %v, more than the two of its program and its child", attempt, pids)
		}
		if 2*span > min(paneuser.Bound(paneuser.OpRun), testwait.Remaining(t)/2) {
			report.Fatalf("on each of %d runs, the last with a deadline of %s, the program wrote fewer than its two pids (the last run wrote %d, %v; its answer %+v, the op's error %v): it started too late to write both before its deadline, so the row reached no whole group", attempt, span, len(pids), pids, answer, err)
		}
		report.Logf("run %d: the program wrote %d of its two pids under a deadline of %s (the pids %v, the answer %+v, the op's error %v): it started too late to write both before the deadline, so the run reached no whole group; running again with %s", attempt, len(pids), span, pids, answer, err, 2*span)
	}
}

// firstDeadline is the request deadline of a row's first run of a program in its group
// (atItsDeadline), which each run whose program wrote fewer than both its pids doubles.
const firstDeadline = 5 * time.Second

// fatalRecorder is t with Fatalf recorded and the goroutine ended, as t.Fatalf does, so a control
// reads the failure a deadline row reports (underARecorder). It keeps each line the row logs as
// well as logging it to t, so a control reads which runs the row ran again (lateStartRetries). A
// testwait wait under it gives up recordedWaitSpan after it begins (Deadline), so a check a
// control means to fail fails in seconds rather than at the end of testwait.DefaultSpan.
type fatalRecorder struct {
	testing.TB
	message string
	logged  []string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (f *fatalRecorder) Logf(format string, args ...any) {
	f.TB.Helper()
	f.logged = append(f.logged, fmt.Sprintf(format, args...))
	f.TB.Logf(format, args...)
}

// Deadline is the test binary's deadline as a testwait wait reads it when it begins (Until's
// giveUpAt): testwait.Margin and recordedWaitSpan from that moment, so the wait, whose
// testwait.DefaultSpan is longer, gives up recordedWaitSpan after it began.
func (f *fatalRecorder) Deadline() (time.Time, bool) {
	return time.Now().Add(testwait.Margin + recordedWaitSpan), true
}

// recordedWaitSpan is how long a testwait wait under a fatalRecorder asks before it gives up. In
// the one control that waits (TestTheDirectDeadlineRowFailsAChildThatOutlivesTheDeadline), the
// program's own process is gone once the helper answers, since the helper reaps it, and its child
// never goes, so a few seconds tell the two apart.
const recordedWaitSpan = 2 * time.Second

// underARecorder runs row with a fatalRecorder of t's as its report, on a goroutine of its own,
// which the recorder's Fatalf ends, and answers the recorder once row has returned or ended.
func underARecorder(t *testing.T, row func(report testing.TB)) *fatalRecorder {
	t.Helper()
	recorder := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		row(recorder)
	}()
	testwait.Receive(t, "the deadline row under the recorder to end", done)
	return recorder
}

// endsBeforeItsDeadline is a program that writes both pids of its group, as sleepsInItsGroup
// does, and then ends its child and exits 0 at once, long before any deadline a row gives it:
// what a row reads of a helper that cut its deadline short. Both deadline rows fail the first run
// a late start did not cut short at atItsDeadline's check of a run that ended before its deadline,
// though it wrote both pids, rather than judge that run or run it again (failedRunOneEarly).
const endsBeforeItsDeadline = "#!/bin/sh\necho $$ >\"$1\"\nsleep 86400 &\necho $! >>\"$1\"\nkill $!\n"

// lateStartRetries fails t unless each line the row logged under recorder is atItsDeadline's retry
// of a run whose program wrote fewer than both its pids, and answers the number of the run after
// them: the first run a late start did not cut short.
func lateStartRetries(t *testing.T, recorder *fatalRecorder) int {
	t.Helper()
	for i, line := range recorder.logged {
		if !strings.HasPrefix(line, fmt.Sprintf("run %d: the program wrote 0 of its two pids ", i+1)) &&
			!strings.HasPrefix(line, fmt.Sprintf("run %d: the program wrote 1 of its two pids ", i+1)) {
			t.Errorf("the row logged %q, want only retries of runs whose program wrote fewer than both its pids", line)
		}
	}
	return len(recorder.logged) + 1
}

// failedRunOneEarly fails t unless recorder holds a deadline row's failure, at atItsDeadline's
// check of a run that ended before its deadline, of the first run a late start did not cut short:
// the run after those a loaded machine started too late to write both pids, which atItsDeadline
// ran again (lateStartRetries).
func failedRunOneEarly(t *testing.T, recorder *fatalRecorder) {
	t.Helper()
	run := lateStartRetries(t, recorder)
	if !strings.HasPrefix(recorder.message, fmt.Sprintf("run %d ended at ", run)) || !strings.Contains(recorder.message, ", before its deadline ") {
		t.Errorf("the row failed with %q, want its run %d failed for ending before its deadline", recorder.message, run)
	}
}

// A control of TestWorkerShimHostEndsItsGroupAtItsRequestsDeadline's check of a run that ended
// before its deadline: a program that writes both pids and exits long before its deadline fails
// the first run a late start did not cut short there, so the check that tells a late start from a
// helper that cut its deadline short can fail. The round-trip's control row reads the same through
// the switch.
func TestTheDirectDeadlineRowFailsARunThatEndsBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	failedRunOneEarly(t, underARecorder(t, func(report testing.TB) {
		endsTheGroupAtTheDeadline(t, report, "ends-before-its-deadline", endsBeforeItsDeadline)
	}))
}

// outlivesTheDeadline is a program that writes its own pid and that of a child it starts in a
// session of its own (setsid), which no stop of its group reaches, and then waits: the child
// outlives the deadline, as the group's child outlives a helper that ignores its deadline or ends
// only the process it holds. The child runs while the file hold names is there, so it ends with
// the directory of the control that runs it, and the program also writes the child's pid to the
// file child names, which the control reads.
func outlivesTheDeadline(hold, child string) string {
	return "#!/bin/sh\necho $$ >\"$1\"\n" +
		"setsid sh -c 'while [ -e \"$1\" ]; do sleep 1; done' outlives " + shellprefix.Literal(hold) + " </dev/null >/dev/null 2>&1 &\n" +
		"echo $! >>\"$1\"\necho $! >" + shellprefix.Literal(child) + "\nwait\n"
}

// A control of TestWorkerShimHostEndsItsGroupAtItsRequestsDeadline's own check that the group
// went: a program whose child outlives the deadline's stop fails the row at that check on the
// first run a late start did not cut short, and the check names the child still there and not the
// program's own process, which the stop ended. The line testwait writes to standard error as that
// check gives up is the failure this control reads.
func TestTheDirectDeadlineRowFailsAChildThatOutlivesTheDeadline(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Fatalf("this control's program starts its child in a session of its own with setsid, which the worker image and CI both install: %v", err)
	}
	dir := t.TempDir()
	hold, child := filepath.Join(dir, "hold"), filepath.Join(dir, "child")
	if err := os.WriteFile(hold, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	recorder := underARecorder(t, func(report testing.TB) {
		endsTheGroupAtTheDeadline(t, report, "outlives-the-deadline", outlivesTheDeadline(hold, child))
	})
	pid, err := os.ReadFile(child)
	if err != nil {
		t.Fatalf("the program's child wrote no pid: %v", err)
	}
	want := fmt.Sprintf("last read: [%s]", strings.TrimSpace(string(pid)))
	if !strings.Contains(recorder.message, "gave up waiting for the run's whole process group") || !strings.HasSuffix(recorder.message, want) {
		t.Errorf("the row failed with %q, want it to give up on its group's going with the child alone still there, %q", recorder.message, want)
	}
	lateStartRetries(t, recorder)
}

// paneUserForTheSwitch is who the round-trip runs its helpers as, the sudo it runs them through
// and the `legion` each helper is: in CI and in this pod, this process's own user, no sudo and
// a copy of this test binary, which TestMain runs as legion (testMainEnv), so what the rows read
// is the protocol itself; in the Job of the live check, where LEGION_TEST_PANE_USER names a
// second Unix user, LEGION_TEST_SUDO the real sudo and LEGION_TEST_LEGION the legion the
// operator's rule admits, the deployment's own pane user through that rule.
//
// The three go together: the rule admits one binary run as one user through one sudo
// (docs/deployment.md), so a copy of this test binary handed to that sudo is refused before the
// helper starts. A run that sets some of them and not the others is told which are missing
// rather than run as this process's own user, which would read none of what the Job is for.
func paneUserForTheSwitch(t *testing.T) (paneuser.Account, string, string) {
	t.Helper()
	name, sudo, legion := os.Getenv("LEGION_TEST_PANE_USER"), os.Getenv("LEGION_TEST_SUDO"), os.Getenv("LEGION_TEST_LEGION")
	var missing []string
	for _, variable := range []struct{ name, value string }{
		{"LEGION_TEST_PANE_USER", name}, {"LEGION_TEST_SUDO", sudo}, {"LEGION_TEST_LEGION", legion},
	} {
		if variable.value == "" {
			missing = append(missing, variable.name)
		}
	}
	switch len(missing) {
	case 0:
		account, err := paneuser.Lookup(name)
		if err != nil {
			t.Fatalf("LEGION_TEST_PANE_USER names %s: %v", name, err)
		}
		for variable, path := range map[string]string{"LEGION_TEST_SUDO": sudo, "LEGION_TEST_LEGION": legion} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("%s is %s: %v", variable, path, err)
			}
			if !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
				t.Fatalf("%s is %s, which is no absolute executable file", variable, path)
			}
		}
		return account, sudo, legion
	case 3:
	default:
		t.Fatalf("not set: %s. A run of these rows as another user needs all three of LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION", strings.Join(missing, ", "))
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
	own, err := filepath.Abs(legionCopy(t))
	if err != nil {
		t.Fatalf("the path of this test binary: %v", err)
	}
	return paneuser.Account{Name: me.Username, UID: uid, GID: gid, Home: me.HomeDir}, "", own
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
// The `warm-codegraph` row reads the detached build too, which is the `warm-codegraph-run` op:
// the helper has ended by then, and that process holds the lease and makes the codegraph calls.
// The `carry-session` row runs the daemon's own end of that op (tmux.SendSession), since the
// session travels on the helper's input part by part, as the workspace rows run the daemon's
// own answerer (daemon.PaneAct).
func TestTheRealSwitchRoundTripsEachOpWithTheHost(t *testing.T) {
	t.Parallel()
	account, sudo, legion := paneUserForTheSwitch(t)
	// One directory for everything the rows write, which the helper must be able to walk into:
	// testtmp.Dir makes it 0700, the test user's own, and under the Job's sudo the helper is
	// another user. In CI and in this pod it is the same user and this gives away nothing it did
	// not already reach. Nothing under it is a socket, so it asks for no room.
	under := testtmp.Dir(t, "")
	if err := os.Chmod(under, 0o755); err != nil {
		t.Fatal(err)
	}
	stateDir := paneDir(t, under, "state", 0o755)
	tools := paneDir(t, under, "tools", 0o755)
	if err := execfile.Write(filepath.Join(tools, "prints-its-place"), []byte(printsItsPlace), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, program := range map[string]string{"sleeps-in-its-group": sleepsInItsGroup, "ends-before-its-deadline": endsBeforeItsDeadline} {
		if err := execfile.Write(filepath.Join(tools, name), []byte(program), 0o755); err != nil {
			t.Fatal(err)
		}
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
	for name, value := range tmux.PaneUserEnvironment(theDaemonsOwn, account) {
		paneEnviron = append(paneEnviron, name+"="+value)
	}
	slices.Sort(paneEnviron)
	// The marker that makes a copy of this test binary run as `legion`, which the daemon's own
	// environment cannot carry: the pane environment drops every LEGION_* name, this one among
	// them. Under the Job's sudo the helper is the legion the operator's rule admits, which is
	// legion already and is told no marker of a test binary's.
	if sudo == "" {
		paneEnviron = append(paneEnviron, testMainEnv+"=1")
	}
	paneEnviron = append(paneEnviron, legionCopyEnviron()...)

	host, err := paneuser.NewSwitch(account, paneEnviron, sudo, legion)
	if err != nil {
		t.Fatalf("the switch: %v", err)
	}
	// Under the Job's sudo the rows leave clones, workspaces and indexes of the pane user's own
	// in this test's directory, which testtmp.Dir's removal, run as this test's user, cannot take
	// apart. This runs after every row and before that removal (cleanups run last first).
	if sudo != "" {
		t.Cleanup(func() { openThePaneUsersTrees(t, host, account, under) })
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
		// The helper holds after its answer until the daemon replies (paneuser.HostOneHeld), and
		// the daemon reads its /proc/<pid>/stat in that time, as the boot probe does: under the
		// Job's sudo that is a process of the pane user's.
		var read error
		answer, err := paneuser.HostOneHeld(t.Context(), host, paneuser.OpSelfTest, nil, func(answer paneuser.SelfTestAnswer) {
			_, read = os.ReadFile(fmt.Sprintf("/proc/%d/stat", answer.PID))
		})
		if err != nil {
			t.Fatalf("the self-test op: %v", err)
		}
		if answer.UID != account.UID || answer.GID != account.GID {
			t.Errorf("the helper ran as uid %d gid %d, want the pane user %s, uid %d gid %d", answer.UID, answer.GID, account.Name, account.UID, account.GID)
		}
		if answer.PID <= 0 {
			t.Errorf("the self-test answers the pid %d", answer.PID)
		}
		if read != nil {
			t.Errorf("the daemon could not read the self-test helper's /proc/%d/stat while that helper held: %v", answer.PID, read)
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
		endsTheGroupThroughTheSwitch(t, t, host, paneDir(t, under, "deadline", 0o777), "sleeps-in-its-group")
	})

	// A control of the row above: a program that writes both pids and exits long before its
	// deadline fails the first run a late start did not cut short at atItsDeadline's check of a
	// run that ended before its deadline, so that check can fail through the switch as well
	// (TestTheDirectDeadlineRowFailsARunThatEndsBeforeItsDeadline reads it without one).
	t.Run("the deadline row fails a run that ends before its deadline", func(t *testing.T) {
		t.Parallel()
		where := paneDir(t, under, "deadline-early", 0o777)
		failedRunOneEarly(t, underARecorder(t, func(report testing.TB) {
			endsTheGroupThroughTheSwitch(t, report, host, where, "ends-before-its-deadline")
		}))
	})

	t.Run("the daemon's own keys reach no helper", func(t *testing.T) {
		t.Parallel()
		// What the helper itself was given, as it read its own environment. The self-test's
		// helper holds after its answer until the daemon's reply, which HostOneHeld sends.
		answer, err := paneuser.HostOneHeld(t.Context(), host, paneuser.OpSelfTest, nil, func(paneuser.SelfTestAnswer) {})
		if err != nil {
			t.Fatalf("the self-test op: %v", err)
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
		var got [][]byte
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

	t.Run("configure-credential", func(t *testing.T) {
		t.Parallel()
		row := paneDir(t, under, "credential", 0o777)
		state := paneDir(t, row, "state", 0o777)
		git := theProgramOf(t, fixturegit.CompiledGit(t))
		host := paneSwitchOn(t, account, sudo, legion, paneEnviron, fixtureenv.Isolated(paneDir(t, row, "home", 0o777))...)
		// Every git of this row runs as the pane user, under the helper's isolated environment:
		// a clone under a pane user is that user's own, as boot holds it to be, so the clones
		// are made by that user and read back by it.
		gitAsThePaneUser := func(argv ...string) string {
			t.Helper()
			ran := asThePaneUser(t, t.Context(), host, append([]string{git}, argv...)...)
			if ran.Exit != 0 {
				t.Fatalf("git %q as the pane user exited %d: %s%s", argv, ran.Exit, ran.Error, ran.Stderr)
			}
			return strings.TrimSpace(ran.Stdout)
		}

		// Two clones an earlier daemon provisioned, each naming the helper of that daemon.
		var clones []string
		for _, name := range []string{"acme/widgets", "zeta/tools"} {
			located, err := workspace.Location(state, ghrepo.MustParse(name), "WIDGETS-1")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(located.Clone, 0o777); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(located.Clone, 0o777); err != nil {
				t.Fatal(err)
			}
			gitAsThePaneUser(fixturegit.InitWorkTree(located.Clone, "main")[1:]...)
			gitAsThePaneUser("--git-dir="+filepath.Join(located.Clone, ".git"), "config", "--add", "credential.helper", "!gh auth git-credential")
			clones = append(clones, located.Clone)
		}

		var kept keptRecords
		line, err := daemon.PaneAct(t.Context(), host, paneuser.OpConfigureCredential,
			paneuser.ConfigureCredentialRequest{StateDir: state, Tools: map[string]string{"git": git}},
			daemon.PaneAnswers{Wrote: paneuser.Entries{Log: slog.New(&kept), Message: "the helper rewrote a clone"}, CloneRoot: workspace.CloneRoot(state)})
		if err != nil {
			t.Fatalf("the configure-credential op: %v", err)
		}
		if line.Kind != paneuser.LineDone {
			t.Errorf("the act answered a %s line, want its done line", line.Kind)
		}
		if wrote := kept.values("clone"); !slices.Equal(wrote, clones) {
			t.Errorf("the helper named the clones %q, want both of them, %q", wrote, clones)
		}
		for _, clone := range clones {
			helper := gitAsThePaneUser("--git-dir="+filepath.Join(clone, ".git"), "config", "--get-all", "credential.helper")
			if !strings.HasSuffix(helper, workspace.GitHubCredentialHelper) {
				t.Errorf("the credential helper of %s reads %q, want it to end in %q", clone, helper, workspace.GitHubCredentialHelper)
			}
			if path := gitAsThePaneUser("--git-dir="+filepath.Join(clone, ".git"), "config", "credential.useHttpPath"); path != "true" {
				t.Errorf("credential.useHttpPath of %s = %q, want true", clone, path)
			}
		}
	})

	t.Run("workspace", func(t *testing.T) {
		t.Parallel()
		rig := newPaneWorkspaceRig(t, under, account, sudo, legion, paneEnviron, false)

		t.Run("a provision takes the daemon's store lock, checkout place and token", func(t *testing.T) {
			store, places := &countingLock{}, &countingPlaces{}
			line, err := rig.provision(t, daemon.PaneAnswers{Store: store, Slot: places.take, Token: rig.mint})
			if err != nil {
				t.Fatalf("the workspace provision: %v", err)
			}
			if line.Workspace.Dir != rig.located.Dir || line.Workspace.Clone != rig.located.Clone {
				t.Errorf("the provision answered %+v, want the workspace %+v", line.Workspace, rig.located)
			}
			if store.held() != 0 || store.taken() == 0 {
				t.Errorf("the helper took the store lock %d times and holds it %d times over at the end; want it taken and let go", store.taken(), store.held())
			}
			if places.held() != 0 || places.taken() != 1 {
				t.Errorf("the helper took %d checkout places and holds %d at the end; want one taken for the checkout and let go", places.taken(), places.held())
			}
			if rig.minted() == 0 {
				t.Error("the helper minted no token: a provision reaches GitHub under the daemon's own App token")
			}
			// The tree GitHub holds is in the workspace, and the clone is beside it.
			if body, err := os.ReadFile(filepath.Join(rig.located.Dir, "tracked.txt")); err != nil || string(body) != "tracked\n" {
				t.Errorf("the workspace holds tracked.txt = %q, %v; want the file the stand-in's repository holds", body, err)
			}
			if _, err := os.Stat(filepath.Join(rig.located.Clone, ".jj")); err != nil {
				t.Errorf("the shared clone was not made: %v", err)
			}
			if steps := rig.steps(); !slices.Contains(steps, "workspace-registration") || !slices.Contains(steps, "checkout") {
				t.Errorf("the provision began the steps %q, want the registration and the checkout among them", steps)
			}
		})

		t.Run("the git child runs on the pane's own environment and never on the token", func(t *testing.T) {
			recorded, err := os.ReadFile(rig.record)
			if err != nil {
				t.Fatalf("the recording git wrote nothing: %v", err)
			}
			ran := string(recorded)
			for _, name := range theDaemonsKeys {
				if slices.Contains(strings.Fields(ran), name) {
					t.Errorf("a git of the provision was given %s, which is the daemon's own", name)
				}
			}
			if !strings.Contains(ran, "GIT_ASKPASS") {
				t.Errorf("the provision's git holds none of the one-shot credential's names: %s", ran)
			}
			// The token in an argument, and the line the recording git writes where it finds the
			// token anywhere in the environment it was given: it travels on the helper's own pipe
			// and from there into a 0700 file of the provision's own.
			if strings.Contains(ran, rig.token) || strings.Contains(ran, "the token was in") {
				t.Errorf("the provision's git was given the token in its argv or its environment: %s", ran)
			}
		})

		t.Run("the log and step lines reach the request's Log and Steps", func(t *testing.T) {
			// A provision over a workspace whose git worktree entry is gone — a bare `git
			// worktree prune` that could not see it deletes one — restores it and logs that it
			// did, which is a line a provision sends the daemon while it runs.
			entry := filepath.Join(rig.located.Clone, ".git", "worktrees", filepath.Base(rig.located.Dir))
			if err := os.RemoveAll(entry); err != nil {
				t.Fatal(err)
			}
			rig.kept.reset()
			rig.begun = nil
			store := &countingLock{}
			if _, err := rig.provision(t, daemon.PaneAnswers{Store: store, Token: rig.mint}); err != nil {
				t.Fatalf("the second provision: %v", err)
			}
			if logged := rig.kept.messages(); !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "had lost its git worktree entry") }) {
				t.Errorf("the request's Log was given %q, want the line the restore logs", logged)
			}
			if steps := rig.steps(); !slices.Contains(steps, "configuration") {
				t.Errorf("the request's Steps began %q, want the provision's own steps", steps)
			}
		})

		t.Run("the pane-user helper pins a session checkout", func(t *testing.T) {
			const requestID = "431ddeff-48f0-4fab-9095-fb7c99bae5d4"
			target := &paneuser.SessionCheckout{Ref: "refs/heads/main", RequestID: requestID}
			line, err := rig.provision(t, daemon.PaneAnswers{Store: &countingLock{}, Token: rig.mint}, target)
			if err != nil || line.Checkout == nil || line.Checkout.Head == "" {
				t.Fatalf("the workspace helper did not return its pinned checkout: %+v, %v", line, err)
			}
			got, err := os.ReadFile(filepath.Join(rig.located.Clone, ".git", "refs", "legion", "target", requestID))
			if err != nil || strings.TrimSpace(string(got)) != line.Checkout.Head {
				t.Fatalf("target ref = %q, %v; helper returned %q", got, err, line.Checkout.Head)
			}
		})

		t.Run("the state read", func(t *testing.T) {
			state, err := daemon.PaneAct(t.Context(), rig.host, paneuser.OpWorkspace,
				paneuser.WorkspaceRequest{Act: paneuser.ActState, Tools: rig.tools, Workspace: rig.at()},
				daemon.PaneAnswers{})
			if err != nil || state.Reason != "" {
				t.Errorf("the state act answered %q, %v; want nothing to provision", state.Reason, err)
			}
			// The same read of an issue with no workspace of its own.
			absent := rig.at()
			absent.Dir = filepath.Join(filepath.Dir(absent.Dir), "widgets-43")
			missing, err := daemon.PaneAct(t.Context(), rig.host, paneuser.OpWorkspace,
				paneuser.WorkspaceRequest{Act: paneuser.ActState, Tools: rig.tools, Workspace: absent},
				daemon.PaneAnswers{})
			if err != nil || missing.Reason != "missing" {
				t.Errorf("the state act answered %q, %v for a workspace that is not there; want \"missing\"", missing.Reason, err)
			}
		})

		t.Run("a review preparation reads its commits in the shared clone", func(t *testing.T) {
			store := &countingLock{}
			// The record is the pane user's file, which this process reads and does not write, so
			// the row reads what the preparation adds past what the rows before it wrote.
			before, err := os.ReadFile(rig.record)
			if err != nil {
				t.Fatal(err)
			}
			// Both commits are the one the provision above took from the stand-in, so the shared
			// clone holds them, and the preparation reads them there and fetches nothing.
			if _, err := daemon.PaneAct(t.Context(), rig.host, paneuser.OpWorkspace, paneuser.WorkspaceRequest{
				Act: paneuser.ActPrepareReview, Tools: map[string]string{"git": rig.tools["git"]},
				CredentialDir: paneuser.CredentialsDir(rig.stateDir),
				OriginURL:     workspace.GitHubURL(rig.located.Repo),
				Workspace:     rig.at(), Base: rig.head, Head: rig.head,
			}, daemon.PaneAnswers{Store: store, Token: rig.mint}); err != nil {
				t.Fatalf("the review preparation: %v", err)
			}
			if store.held() != 0 || store.taken() == 0 {
				t.Errorf("the helper took the store lock %d times and holds it %d times over at the end; want it taken and let go", store.taken(), store.held())
			}
			// The preparation ran its reads through the git the request named, which is the
			// recording one, and was given no token.
			recorded, err := os.ReadFile(rig.record)
			if err != nil || len(recorded) <= len(before) {
				t.Fatalf("the recording git wrote nothing for the preparation: %v", err)
			}
			if ran := string(recorded[len(before):]); !strings.Contains(ran, "cat-file") || strings.Contains(ran, rig.token) || strings.Contains(ran, "the token was in") {
				t.Errorf("the preparation's git ran %q; want its object reads, with no token in its argv or its environment", ran)
			}
		})

		t.Run("a removal takes the workspace off this host", func(t *testing.T) {
			store := &countingLock{}
			if _, err := daemon.PaneAct(t.Context(), rig.host, paneuser.OpWorkspace,
				paneuser.WorkspaceRequest{Act: paneuser.ActRemove, Tools: rig.tools, Workspace: rig.at()},
				daemon.PaneAnswers{Store: store}); err != nil {
				t.Fatalf("the workspace removal: %v", err)
			}
			if _, err := os.Stat(rig.located.Dir); !os.IsNotExist(err) {
				t.Errorf("the workspace %s is still there after the removal: %v", rig.located.Dir, err)
			}
			if store.held() != 0 || store.taken() == 0 {
				t.Errorf("the removal took the store lock %d times and holds it %d times over at the end", store.taken(), store.held())
			}
		})

		t.Run("an issue removal discovers and removes its owner's task copies", func(t *testing.T) {
			if _, err := rig.provision(t, daemon.PaneAnswers{Store: &countingLock{}, Token: rig.mint}); err != nil {
				t.Fatalf("provision the issue again: %v", err)
			}
			task, err := workspace.TaskLocation(rig.located, rig.located.Bookmark+".extra")
			if err != nil {
				t.Fatal(err)
			}
			aside, unrelated := task.Dir+".removing", rig.located.Dir+".join"
			if made := asThePaneUser(t, t.Context(), rig.host, "mkdir", "-m", "0700", task.Dir, aside, unrelated); made.Exit != 0 {
				t.Fatalf("make the pane user's task copy and interrupted removal: %+v", made)
			}
			store := &countingLock{}
			if _, err := daemon.PaneAct(t.Context(), rig.host, paneuser.OpWorkspace,
				paneuser.WorkspaceRequest{Act: paneuser.ActRemoveIssue, Tools: rig.tools, Workspace: rig.at()},
				daemon.PaneAnswers{Store: store}); err != nil {
				t.Fatalf("the issue and task workspace removal: %v", err)
			}
			for _, dir := range []string{task.Dir, aside, rig.located.Dir} {
				if _, err := os.Lstat(dir); !os.IsNotExist(err) {
					t.Errorf("the working copy or interrupted removal %s remains: %v", dir, err)
				}
			}
			if _, err := os.Stat(unrelated); err != nil {
				t.Errorf("the non-task directory %s was not kept: %v", unrelated, err)
			}
			if store.held() != 0 || store.taken() < 2 {
				t.Errorf("the removal took the store lock %d times and holds it %d times over at the end, want both copies removed under it and none held", store.taken(), store.held())
			}
		})
	})

	t.Run("workspace at the configured git origin", func(t *testing.T) {
		t.Parallel()
		rig := newPaneWorkspaceRig(t, paneDir(t, under, "origin", 0o755), account, sudo, legion, paneEnviron, true)
		if sudo != "" {
			if read := asThePaneUser(t, t.Context(), rig.host, "test", "-r", rig.origin.CAFile); read.Exit == 0 {
				t.Fatal("the pane user can read the operator's original CA file")
			}
		}
		ca := rig.ca
		rig.ca = ""
		if _, err := rig.provision(t, daemon.PaneAnswers{Store: &countingLock{}, Token: rig.mint}); err == nil {
			t.Fatal("a provision without the origin's CA trusted its certificate")
		}
		rig.ca = ca
		if _, err := rig.provision(t, daemon.PaneAnswers{Store: &countingLock{}, Token: rig.mint}); err != nil {
			t.Fatalf("provision from the configured origin with its CA: %v", err)
		}
		if body, err := os.ReadFile(filepath.Join(rig.located.Dir, "tracked.txt")); err != nil || string(body) != "tracked\n" {
			t.Fatalf("the origin's workspace holds tracked.txt = %q, %v", body, err)
		}
		read := asThePaneUser(t, t.Context(), rig.host, rig.tools["git"], "--git-dir="+filepath.Join(rig.located.Clone, ".git"), "config", "remote.origin.url")
		if want := rig.origin.URL(rig.located.Repo); read.Exit != 0 || strings.TrimSpace(read.Stdout) != want {
			t.Fatalf("the clone's origin is %q, exit %d: %s%s; want %s", read.Stdout, read.Exit, read.Error, read.Stderr, want)
		}
		trusted := asThePaneUser(t, t.Context(), rig.host, rig.tools["git"], "--git-dir="+filepath.Join(rig.located.Clone, ".git"), "config", "--get-urlmatch", "http.sslCAInfo", rig.origin.URL(rig.located.Repo))
		if want := filepath.Join(rig.located.Clone, ".git", "legion-origin-ca.pem"); trusted.Exit != 0 || strings.TrimSpace(trusted.Stdout) != want {
			t.Fatalf("the clone trusts %q for its origin, exit %d: %s%s; want its kept CA copy %s", trusted.Stdout, trusted.Exit, trusted.Error, trusted.Stderr, want)
		}
		// Advance only the remote. The shared clone cannot satisfy this review without a fetch.
		git := fixturegit.Isolated(t, t.TempDir()).With(
			"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid",
			"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid")
		newHead := git.Run(filepath.Dir(rig.remote), "git", "--git-dir="+rig.remote, "commit-tree", rig.head+"^{tree}", "-p", rig.head, "-m", "the review's head")
		git.Run(filepath.Dir(rig.remote), "git", "--git-dir="+rig.remote, "update-ref", "refs/heads/main", newHead)
		prepare := func(bundle string) error {
			_, err := daemon.PaneAct(t.Context(), rig.host, paneuser.OpWorkspace, paneuser.WorkspaceRequest{
				Act: paneuser.ActPrepareReview, Tools: map[string]string{"git": rig.tools["git"]},
				CredentialDir: paneuser.CredentialsDir(rig.stateDir), Workspace: rig.at(),
				Base: rig.head, Head: newHead, OriginURL: rig.origin.URL(rig.located.Repo),
				GitBase: rig.origin.Base, GitCA: bundle,
			}, daemon.PaneAnswers{Store: &countingLock{}, Token: rig.mint})
			return err
		}
		if err := prepare(""); err == nil {
			t.Fatal("a review fetch without the origin's CA trusted its certificate or found the remote-only commit locally")
		}
		if err := prepare(ca); err != nil {
			t.Fatalf("fetch the missing review commit from the configured origin with its CA: %v", err)
		}
		found := asThePaneUser(t, t.Context(), rig.host, rig.tools["git"], "--git-dir="+filepath.Join(rig.located.Clone, ".git"), "cat-file", "-e", newHead+"^{commit}")
		if found.Exit != 0 {
			t.Fatalf("the review fetch left its head absent from the shared store: %s%s", found.Error, found.Stderr)
		}
		if info, err := os.Stat(rig.origin.CAFile); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("the operator's original CA file has info %v, %v; want its private mode unchanged", info, err)
		}
		entries, err := os.ReadDir(paneuser.CredentialsDir(rig.stateDir))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "git-origin-ca-") {
				t.Errorf("the act left its CA copy %s", entry.Name())
			}
		}
		recorded, err := os.ReadFile(rig.record)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(recorded), rig.token) || strings.Contains(string(recorded), "the token was in") {
			t.Errorf("a configured-origin git received the token in argv or environment: %s", recorded)
		}
	})

	t.Run("gate", func(t *testing.T) {
		t.Parallel()
		row := paneDir(t, under, "gate", 0o777)
		// The plugins the gate holds this deployment to, installed where Oh My Pi — started
		// under the environment the request names — looks for them, and the Oh My Pi that
		// answers the load probe about them. Both are the pane user's own, which is why the
		// whole gate runs in the helper rather than any answer of it travelling.
		home := paneDir(t, row, "home", 0o755)
		profile := filepath.Join(home, ".omp", "profiles", "gate")
		writePluginManifest(t, filepath.Join(profile, "plugins", "node_modules", "@sjawhar", "pi-legion", "package.json"),
			`{"name":"@sjawhar/pi-legion","version":"1.57.0","legion":{"daemonApiVersion":`+strconv.Itoa(theGatesContract)+`}}`)
		writePluginManifest(t, filepath.Join(profile, "plugins", "node_modules", "@sjawhar", "pi-envoy", "package.json"),
			`{"name":"@sjawhar/pi-envoy","version":"1.57.0"}`)
		loaded := filepath.Join(row, "loaded")
		omp := filepath.Join(paneDir(t, row, "bin", 0o755), "omp")
		if err := execfile.Write(omp, []byte(answersTheLoadProbe(loaded)), 0o755); err != nil {
			t.Fatal(err)
		}
		asked := paneuser.GateRequest{
			Env:        map[string]string{"HOME": home, "OMP_PROFILE": "gate", "PATH": os.Getenv("PATH")},
			WorkDir:    paneDir(t, row, "panes", 0o777),
			Invocation: shellprefix.Word(omp),
			Timeout:    testwait.Bounded(t, 30*time.Second, time.Minute),
			Contract:   theGatesContract,
		}
		var kept keptRecords
		gate := func() error {
			line, err := daemon.PaneAct(t.Context(), host, paneuser.OpGate, asked,
				daemon.PaneAnswers{Log: paneuser.Lines{Log: slog.New(&kept)}})
			if line.Kind != paneuser.LineDone {
				t.Errorf("the gate act answered a %s line, want its done line", line.Kind)
			}
			return err
		}

		// An Oh My Pi that has not loaded the plugin: the gate refuses in the helper and the
		// refusal is the daemon's own.
		want := "pi-legion 1.57.0 is installed but not loaded by omp (disabled or unregistered): run OMP_PROFILE=gate omp plugin list"
		if err := gate(); err == nil || err.Error() != want {
			t.Fatalf("the gate as the pane user = %v, want the refusal %q", err, want)
		}

		// The same gate once that Oh My Pi loads it: it passes, and what it logged there is
		// logged here.
		if err := os.WriteFile(loaded, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := gate(); err != nil {
			t.Fatalf("the gate as the pane user refused a loaded plugin of its contract: %v", err)
		}
		passed := "boot gate: pi-legion speaks this daemon's contract and loads with pi-envoy"
		if logged := kept.messages(); !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, passed) }) {
			t.Errorf("the act logged %q, want the gate's own pass line (%q) among them", logged, passed)
		}
	})

	t.Run("warm-codegraph", func(t *testing.T) {
		t.Parallel()
		row := paneDir(t, under, "warm", 0o777)
		panes, workspaceDir := paneDir(t, row, "panes", 0o777), paneDir(t, row, "workspace", 0o777)
		calls, release := filepath.Join(row, "codegraph.calls"), filepath.Join(row, "release")
		bin := paneDir(t, row, "bin", 0o755)
		if err := execfile.Write(filepath.Join(bin, "codegraph"), []byte(buildsWhileItIsHeld(calls, release)), 0o755); err != nil {
			t.Fatal(err)
		}
		// Whatever the row ends as, the build it left is let go of and reaped by nobody: it
		// holds no pipe of this test's.
		t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) })
		// This row's codegraph is the one PATH the switch carries: a helper is told the first
		// PATH of the environment the switch was made with (paneuser.NewSwitch), and sets it
		// before anything else, so that is the PATH the detached build finds its codegraph on.
		environ := slices.DeleteFunc(slices.Clone(paneEnviron), func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return name == "PATH"
		})
		host := paneSwitchOn(t, account, sudo, legion, environ, "PATH="+bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
		said := filepath.Join(panes, "codegraph-warm-"+filepath.Base(workspaceDir)+".log")
		t.Cleanup(func() {
			if t.Failed() {
				read := asThePaneUser(t, context.Background(), host, "cat", said)
				t.Logf("the build's own log %s (exit %d, %s):\n%s", said, read.Exit, read.Stderr, read.Stdout)
			}
		})

		line, err := daemon.PaneAct(t.Context(), host, paneuser.OpWarmCodegraph,
			paneuser.WarmCodegraphRequest{Dir: workspaceDir, LogDir: panes}, daemon.PaneAnswers{})
		if err != nil || line.Kind != paneuser.LineDone {
			t.Fatalf("the warm-codegraph op answered a %s line, %v; want its done line and no error", line.Kind, err)
		}

		// The helper has ended, and the build it started runs on: it takes the lease the Go
		// code takes for every warm-up of this workspace, reads the index's state and builds it.
		// The lease is the pane user's own, in a `.codegraph` only that user enters, so it is read
		// as that user.
		lease := filepath.Join(workspaceDir, ".codegraph", "legion-warm.lock")
		testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, time.Minute), testwait.Poll,
			"the detached build to read the index's state and begin it", func() bool {
				return slices.Equal(logLines(t, calls), []string{"status --json", "init"})
			})
		if !thePaneUserFinds(t, host, lease) {
			t.Errorf("the build the helper started holds no lease at %s", lease)
		}
		if _, err := os.Stat(said); err != nil {
			t.Errorf("the build's log file is not under %s: %v", panes, err)
		}

		// It ends when the build ends, and lets the lease go: a warm-up of the same workspace a
		// minute later would otherwise read the lease as a live build and skip.
		if err := os.WriteFile(release, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, time.Minute), testwait.Poll,
			"the build to end and let its lease go", func() bool { return !thePaneUserFinds(t, host, lease) })
	})

	t.Run("find-session", func(t *testing.T) {
		t.Parallel()
		row := paneDir(t, under, "find", 0o755)
		sessions := paneDir(t, row, "sessions", 0o755)
		// A session the pane user's Oh My Pi kept in the folder of another working directory,
		// which is where a session recorded in a pod lands when the claim is resumed here.
		carried := filepath.Join(paneDir(t, sessions, carriedFolder, 0o755), carriedSession)
		if err := os.WriteFile(carried, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		pane := []paneuser.SearchedDir{{Dir: sessions, What: "the pane's sessions directory"}}
		recorded := filepath.Join(row, "pod", "--pod-work--", carriedSession)

		answer := func(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
			var got [][]byte
			if err := host.Host(t.Context(), paneuser.OpFindSession, wanted, lines(&got)); err != nil {
				t.Fatalf("the find-session op: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("the find-session op answered %d lines, want one", len(got))
			}
			var answered paneuser.FindSessionAnswer
			if err := json.Unmarshal(got[0], &answered); err != nil {
				t.Fatalf("read the answer %q: %v", got[0], err)
			}
			return answered
		}

		// The recorded path, which is not there: the same session is found by its name in the
		// folder of the pane's own sessions directory that holds it, and the answer names every
		// directory the search looked in — the recorded path's own among them.
		byPath := answer(paneuser.FindSessionRequest{Recorded: recorded, Dirs: pane})
		if byPath.Found != carried || byPath.Error != "" {
			t.Errorf("the search for %s answered %q, %q; want %s", recorded, byPath.Found, byPath.Error, carried)
		}
		if want := []paneuser.SearchedDir{{Dir: filepath.Dir(filepath.Dir(recorded))}, pane[0]}; !slices.Equal(byPath.Searched, want) {
			t.Errorf("the search answered the directories %+v, want %+v", byPath.Searched, want)
		}

		// The same session by its id alone, and an id this user holds no file of.
		byID := answer(paneuser.FindSessionRequest{ID: carriedSessionID, Dirs: pane})
		if byID.Found != carried || byID.Error != "" {
			t.Errorf("the search for the session %s answered %q, %q; want %s", carriedSessionID, byID.Found, byID.Error, carried)
		}
		gone := answer(paneuser.FindSessionRequest{ID: "4f3b0b6c-0000-7000-8000-000000000000", Dirs: pane})
		if gone.Found != "" || gone.Error != "" || !slices.Equal(gone.Searched, pane) {
			t.Errorf("the search for a session this host holds no file of answered %+v; want nothing found in %s and no error", gone, sessions)
		}
	})

	t.Run("carry-session", func(t *testing.T) {
		t.Parallel()
		row := paneDir(t, under, "carry", 0o755)
		// The folder of the pane user's own sessions directory the copy lands in, made here
		// because the helper's own would be that user's alone and this test reads what it
		// wrote; and the session the daemon holds, which that user cannot read.
		folder := paneDir(t, paneDir(t, row, "sessions", 0o777), carriedFolder, 0o777)
		recorded := filepath.Join(row, "recorded.jsonl")
		// More than one part of the stream (carriedPart of internal/runtime/tmux), so the row
		// reads a session that travels in several.
		held := bytes.Repeat([]byte(`{"role":"user","content":"a line of the transcript"}`+"\n"), 12_000)
		if err := os.WriteFile(recorded, held, 0o600); err != nil {
			t.Fatal(err)
		}
		written := time.Date(2026, 11, 19, 22, 12, 27, 0, time.UTC)
		if err := os.Chtimes(recorded, written, written); err != nil {
			t.Fatal(err)
		}
		wanted := paneuser.CarrySessionRequest{Dir: folder, Name: carriedSession, Modified: written}
		carry := func(t *testing.T, from io.Reader) string {
			t.Helper()
			path, err := tmux.SendSession(t.Context(), host, wanted, from)
			if err != nil {
				t.Fatalf("the carry-session op: %v", err)
			}
			return path
		}

		// The daemon reads the file it holds, which under the Job's sudo is one the helper
		// cannot open at all, and the helper writes what reaches it on its own input.
		file, err := os.Open(recorded)
		if err != nil {
			t.Fatal(err)
		}
		path := carry(t, file)
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}

		if want := filepath.Join(folder, carriedSession); path != want {
			t.Errorf("the carry answered the path %q, want %q", path, want)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("the carried session: %v", err)
		}
		if info.Size() != int64(len(held)) {
			t.Errorf("the carried session is %d bytes, want the %d the daemon holds", info.Size(), len(held))
		}
		if !info.ModTime().Equal(written) {
			t.Errorf("the carried session was last modified %s, want the recorded session's own %s", info.ModTime(), written)
		}
		// The helper runs as the pane user under the Job's sudo, and writes the copy 0600 as
		// that user: its bytes are this process's to read only where the two are one user, as
		// they are in CI and in this pod.
		if sudo == "" {
			if body, err := os.ReadFile(path); err != nil || !bytes.Equal(body, held) {
				t.Errorf("the carried session holds %d bytes, %v; want the %d the daemon streamed", len(body), err, len(held))
			}
		}

		// A second carry of the same session overwrites nothing and answers the path all the
		// same: the file that is there is the session, and a launch resumes it.
		again := carry(t, bytes.NewReader([]byte("{}\n")))

		if again != path {
			t.Errorf("the second carry answered %q, want the path the first wrote, %q", again, path)
		}
		kept, err := os.Stat(path)
		if err != nil {
			t.Fatalf("the carried session: %v", err)
		}
		if kept.Size() != info.Size() || !kept.ModTime().Equal(info.ModTime()) {
			t.Errorf("the second carry left %d bytes last modified %s, want the first's %d and %s", kept.Size(), kept.ModTime(), info.Size(), info.ModTime())
		}
	})
}

// carriedSession is the file name of the session the find-session and carry-session rows look
// for and carry, carriedSessionID the id under its timestamp, and carriedFolder the folder Oh My
// Pi kept it in, named for the working directory it was recorded in.
const (
	carriedSessionID = "01a1f5de-4835-7667-b005-e99e3e17edd3"
	carriedSession   = "2026-11-19T22-12-27-829Z_" + carriedSessionID + ".jsonl"
	carriedFolder    = "--legion-workspaces-acme-widgets-legion-43--"
)

// theGatesContract is the daemon API contract the gate row's request asks for and its installed
// pi-legion declares. It is a number of the row's own: what the round trip reads is the gate
// running in the helper, not which contract this daemon speaks.
const theGatesContract = 3

// writePluginManifest installs a plugin manifest where Oh My Pi, started under the row's
// environment, looks for its plugins: the package's own directory under the profile's
// `plugins/node_modules`.
func writePluginManifest(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// answersTheLoadProbe is an `omp` that answers the gate's load probe the way a pane's does: it
// reports pi-legion and pi-envoy loaded from the profile the environment names, each where the
// profile holds it, once the file loaded stands, and reports pi-legion not loaded until then.
// It reads its own answer from the pane user's environment — the gate's HOME and OMP_PROFILE —
// so a helper given another environment than the request's answers for another profile.
func answersTheLoadProbe(loaded string) string {
	return `#!/bin/sh
root="$HOME/.omp"
[ -n "${OMP_PROFILE:-}" ] && root="$root/profiles/$OMP_PROFILE"
if [ ! -e ` + shellprefix.Literal(loaded) + ` ]; then
  echo LEGION_PLUGIN_LOADED=no >&2
  exit 0
fi
legion=$(cd "$root/plugins/node_modules/@sjawhar/pi-legion" && pwd -P)
envoy=$(cd "$root/plugins/node_modules/@sjawhar/pi-envoy" && pwd -P)
{
  echo "LEGION_PLUGIN_LOADED=yes"
  echo "LEGION_PLUGIN_LOADED_FROM=file://$legion/dist/legion.js?mtime=1"
  echo "LEGION_PLUGIN_ENVOY_INTERFACE=1"
  echo "LEGION_ENVOY_INTERFACE=1"
  echo "LEGION_ENVOY_LOADED_FROM=file://$envoy/dist/envoy.js?mtime=1"
} >&2
exit 0
`
}

// buildsWhileItIsHeld is a `codegraph` that records each call it was made with and holds its
// build until release stands, so a row reads the detached process while its build is in flight:
// the workspace is uninitialized, so the warm-up reads its state and then builds it.
func buildsWhileItIsHeld(calls, release string) string {
	return `#!/bin/sh
printf '%s\n' "$*" >>` + shellprefix.Literal(calls) + `
case "$1" in
status) echo '{"version":"1.6.4","initialized":false}' ;;
init) while [ ! -e ` + shellprefix.Literal(release) + ` ]; do sleep 0.05; done ;;
esac
exit 0
`
}

// paneSwitchOn is a switch of one row's own: the pane environment every row's helper runs under,
// with the row's own values after it, which outrank it where they name the same variable (os/exec
// keeps the last). A row whose helper writes files of a user's home, or reaches a GitHub stand-in
// of its own, gives them here rather than to the switch every row shares.
func paneSwitchOn(t *testing.T, account paneuser.Account, sudo, legion string, environ []string, add ...string) paneuser.Switch {
	t.Helper()
	host, err := paneuser.NewSwitch(account, append(slices.Clone(environ), add...), sudo, legion)
	if err != nil {
		t.Fatalf("the switch: %v", err)
	}
	return host
}

// theProgramOf is the program a test's tool path names, which is the path a helper is handed:
// fixturegit finds git and jj as the links internal/fixtureenv makes in the test user's own
// cache, which another user cannot enter, and under the Job's sudo the helper that runs them is
// the pane user.
func theProgramOf(t *testing.T, tool string) string {
	t.Helper()
	program, err := filepath.EvalSymlinks(tool)
	if err != nil {
		t.Fatalf("read the program %s names: %v", tool, err)
	}
	return program
}

// asThePaneUser runs argv through host's run op, as the pane user, and answers what it printed
// and its status: a file the helper made for itself is that user's, which this test's own user
// may not read under the Job's sudo. ctx is the caller's, so a cleanup runs it after the test's
// own context has ended.
func asThePaneUser(t *testing.T, ctx context.Context, host paneuser.Switch, argv ...string) paneuser.RunAnswer {
	t.Helper()
	var got [][]byte
	collect := func(line []byte) error { got = append(got, slices.Clone(line)); return nil }
	if err := host.Host(ctx, paneuser.OpRun, paneuser.RunRequest{Argv: argv, Dir: "/"}, collect); err != nil {
		t.Fatalf("run %q as the pane user: %v", argv, err)
	}
	if len(got) != 1 {
		t.Fatalf("the run of %q answered %d lines, want one", argv, len(got))
	}
	var answer paneuser.RunAnswer
	if err := json.Unmarshal(got[0], &answer); err != nil {
		t.Fatalf("read the answer %q: %v", got[0], err)
	}
	return answer
}

// thePaneUserFinds is whether path exists as the pane user sees it (`test -e`).
func thePaneUserFinds(t *testing.T, host paneuser.Switch, path string) bool {
	t.Helper()
	answer := asThePaneUser(t, t.Context(), host, "test", "-e", path)
	switch answer.Exit {
	case 0:
		return true
	case 1:
		return false
	}
	t.Fatalf("`test -e %s` as the pane user exited %d: %s%s", path, answer.Exit, answer.Error, answer.Stderr)
	return false
}

// openThePaneUsersTrees gives every user every file the pane user made under root, so that
// testtmp.Dir's removal, which runs as this test's user, takes root apart. It walks root as this
// test's user, which owns root and the state directories the rows make, and hands the pane user
// each directory of its own that it meets, which that user opens whole whatever modes it made its
// files with. The pane user cannot walk root itself: a state directory is 0710 to its group
// (paneuser.Modes.Root), which passes through it and does not list it.
func openThePaneUsersTrees(t *testing.T, host paneuser.Switch, account paneuser.Account, root string) {
	t.Helper()
	var trees []string
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) == account.UID {
			trees = append(trees, path)
			return filepath.SkipDir
		}
		return nil
	})
	if len(trees) == 0 {
		return
	}
	opened := asThePaneUser(t, context.Background(), host, append([]string{"chmod", "-R", "a+rwX", "--"}, trees...)...)
	if opened.Exit != 0 {
		t.Errorf("the pane user's chmod of its own trees %q exited %d: %s%s", trees, opened.Exit, opened.Error, opened.Stderr)
	}
}

// countingLock is the daemon's store lock as a row hands it over: it counts what the helper took
// and what it let go of again.
type countingLock struct {
	mu    sync.Mutex
	locks int
	net   int
}

func (l *countingLock) Lock() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.locks, l.net = l.locks+1, l.net+1
}

func (l *countingLock) Unlock() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.net--
}

func (l *countingLock) taken() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.locks
}

func (l *countingLock) held() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.net
}

// countingPlaces is the daemon's bound on checkouts as a row hands it over: every place is free,
// and it counts the ones the helper took and the ones it let go of.
type countingPlaces struct {
	mu    sync.Mutex
	slots int
	net   int
}

func (p *countingPlaces) take(context.Context) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.slots, p.net = p.slots+1, p.net+1
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.net--
	}, nil
}

func (p *countingPlaces) taken() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.slots
}

func (p *countingPlaces) held() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.net
}

// paneWorkspaceRig is what the workspace rows provision from and into: a GitHub stand-in that a
// real git reaches as https://github.com/acme/widgets (fixturegit.GitHubStandIn), or a configured
// TLS git origin (fixturegit.GitHost), a state directory the helper writes its clone and its
// workspace into as the pane user, the real jj and a git that records what it was given before it
// runs, and a switch whose helpers reach all three.
type paneWorkspaceRig struct {
	host     paneuser.Switch
	stateDir string
	tools    map[string]string
	located  workspace.Workspace
	// head is the one commit the stand-in's repository holds, on main, which a provision brings
	// into the shared clone.
	head string
	// remote is the bare repository served at either address. origin and ca are the configured
	// origin and its bundle's bytes, both zero for the GitHub stand-in.
	remote string
	origin workspace.GitOrigin
	ca     string
	// record is the file the recording git writes its argv and the names of its environment to,
	// and token the one the stand-in accepts, which the daemon mints and no argv or environment
	// may hold.
	record string
	token  string

	mu    sync.Mutex
	mints int
	kept  keptRecords
	begun []string
}

// recordsThenRunsGit is the git every provisioning command runs: it writes its own argv and the
// names of its environment to the file it is made with, and one line of its own where the token
// the daemon minted is anywhere in that environment, and then runs the real git with what it was
// given. The three paths and the token are written into the script as it is made, because a
// variable it read them from would itself be part of the environment this row reads.
const recordsThenRunsGit = "#!/bin/sh\n" +
	"{ echo \"argv: $*\"; env | sed 's/=.*//' | sort | tr '\\n' ' '; echo; } >>@record@\n" +
	"env | grep -qF -- @minted@ && echo 'the token was in this process environment' >>@record@\n" +
	"exec @git@ \"$@\"\n"

// newPaneWorkspaceRig stands up one row's GitHub or configured TLS git origin, its state
// directory and its switch. A configured origin's certificate is trusted only through the
// request's bundle, never through GIT_SSL_CAINFO in the helper's environment.
func newPaneWorkspaceRig(t *testing.T, under string, account paneuser.Account, sudo, legion string, environ []string, atOrigin bool) *paneWorkspaceRig {
	t.Helper()
	row := paneDir(t, under, "workspace", 0o777)
	rig := &paneWorkspaceRig{
		stateDir: paneDir(t, row, "state", 0o777),
		record:   filepath.Join(paneDir(t, row, "record", 0o777), "git"),
		token:    "ghs_" + strings.Repeat("w", 16),
	}
	home := paneDir(t, row, "home", 0o777)
	seeded, head := seedGitHubRepository(t, paneDir(t, row, "github", 0o700))
	rig.head, rig.remote = head, seeded
	var reach []string
	if atOrigin {
		origin := fixturegit.ServeGitHost(t, theProgramOf(t, fixturegit.CompiledGit(t)), "git.example.test")
		repository := filepath.Join(origin.Root, "mirror", "acme", "widgets")
		if err := os.MkdirAll(filepath.Dir(repository), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(seeded, repository); err != nil {
			t.Fatal(err)
		}
		rig.origin.Base = origin.URL("mirror")
		for _, pair := range origin.Env {
			if ca, found := strings.CutPrefix(pair, "GIT_SSL_CAINFO="); found {
				rig.origin.CAFile = ca
				body, err := os.ReadFile(ca)
				if err != nil {
					t.Fatal(err)
				}
				rig.ca = string(body)
			} else {
				reach = append(reach, pair)
			}
		}
	} else {
		github := fixturegit.NewGitHubStandIn(t, seeded, false, rig.token)
		reach = certificateEveryUserReads(t, github.Env, paneDir(t, row, "certificate", 0o755))
	}

	// The git every provisioning command runs is the recording one, by its absolute path, as the
	// daemon hands the helper the git it resolved at boot; the real git it runs is the one this
	// test process found.
	recording := filepath.Join(paneDir(t, row, "bin", 0o755), "git")
	script := strings.NewReplacer(
		"@record@", shellprefix.Literal(rig.record),
		"@minted@", shellprefix.Literal(rig.token),
		"@git@", shellprefix.Literal(theProgramOf(t, fixturegit.CompiledGit(t))),
	).Replace(recordsThenRunsGit)
	if err := execfile.Write(recording, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rig.tools = map[string]string{"git": recording, "jj": theProgramOf(t, fixturegit.CompiledJJ(t))}
	rig.host = paneSwitchOn(t, account, sudo, legion, environ, slices.Concat(
		fixtureenv.Home(home),
		[]string{
			"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid",
			"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		},
		reach,
	)...)

	// The directories of the layout are the boot's and the daemon's, as they are on a daemon's
	// host (paneuser.PrepareStateDir, internal/daemon's ensureLayout), and the clone and the
	// workspace below them are the helper's.
	if err := paneuser.PrepareStateDir(rig.stateDir, paneuser.ModesFor(account), tmux.StateDirLayout(rig.stateDir), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("prepare the state directory: %v", err)
	}
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(rig.stateDir, repo, "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	rig.located = located
	for _, dir := range []string{filepath.Dir(located.Dir), filepath.Dir(located.Clone)} {
		if err := os.MkdirAll(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	return rig
}

// certificateEveryUserReads is env, a GitHub stand-in's environment, with its GIT_SSL_CAINFO
// copied into dir at 0644: the stand-in writes its certificate where the test user alone reads
// it, and a helper's git runs as the pane user, which every user of the host is to such a file.
// The certificate is public by design, and the copy holds no key.
func certificateEveryUserReads(t *testing.T, env []string, dir string) []string {
	t.Helper()
	copied := slices.Clone(env)
	for i, pair := range copied {
		ca, found := strings.CutPrefix(pair, "GIT_SSL_CAINFO=")
		if !found {
			continue
		}
		body, err := os.ReadFile(ca)
		if err != nil {
			t.Fatal(err)
		}
		readable := filepath.Join(dir, "github-stand-in-ca.pem")
		if err := os.WriteFile(readable, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(readable, 0o644); err != nil {
			t.Fatal(err)
		}
		copied[i] = "GIT_SSL_CAINFO=" + readable
	}
	return copied
}

// provision runs the provision act with answers, which the row fills with what the daemon keeps,
// and keeps every line the act logged and every step it began.
func (r *paneWorkspaceRig) provision(t *testing.T, answers daemon.PaneAnswers, checkout ...*paneuser.SessionCheckout) (paneuser.ActLine, error) {
	t.Helper()
	answers.Log = paneuser.Lines{Log: slog.New(&r.kept)}
	answers.Step = func(name string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.begun = append(r.begun, name)
	}
	// The daemon locates the workspace of its own request, and the act may answer that one
	// alone.
	answers.Located = r.at()
	var target *paneuser.SessionCheckout
	if len(checkout) > 0 {
		target = checkout[0]
	}
	return daemon.PaneAct(t.Context(), r.host, paneuser.OpWorkspace, paneuser.WorkspaceRequest{
		Act: paneuser.ActProvision, Tools: r.tools, StateDir: r.stateDir,
		Repo: r.located.Repo.String(), Issue: "WIDGETS-42", DefaultBranch: "main",
		CredentialHelper: workspace.GitHubCredentialHelper,
		CredentialDir:    paneuser.CredentialsDir(r.stateDir),
		GitBase:          r.origin.Base, GitCA: r.ca,
		Checkout: target,
	}, answers)
}

// mint is the GitHub App token the daemon answers the helper's token question with, asked under
// the act's bounded context: the stand-in accepts it, and it is this process's to hold.
func (r *paneWorkspaceRig) mint(context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mints++
	return r.token, nil
}

func (r *paneWorkspaceRig) minted() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mints
}

func (r *paneWorkspaceRig) steps() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.begun)
}

// at is the workspace as a request names it.
func (r *paneWorkspaceRig) at() paneuser.WorkspaceAt {
	return paneuser.WorkspaceAt{
		Dir: r.located.Dir, Bookmark: r.located.Bookmark, Clone: r.located.Clone,
		Repo: r.located.Repo.String(), DefaultBranch: "main",
	}
}

// keptRecords is the plain logger a row hands an act (paneuser.Lines, paneuser.Entries), which
// keeps each record the act logged — its message and the value of each of its attributes — for
// the row to read. An act may log from more than one goroutine, so it keeps them under a lock.
// It keeps no attributes given through With, which no act calls.
type keptRecords struct {
	mu      sync.Mutex
	records []keptRecord
}

// keptRecord is one record a keptRecords kept.
type keptRecord struct {
	message string
	values  map[string]string
}

func (*keptRecords) Enabled(context.Context, slog.Level) bool { return true }

func (k *keptRecords) Handle(_ context.Context, record slog.Record) error {
	kept := keptRecord{message: record.Message, values: map[string]string{}}
	record.Attrs(func(attr slog.Attr) bool {
		kept.values[attr.Key] = attr.Value.String()
		return true
	})
	k.mu.Lock()
	defer k.mu.Unlock()
	k.records = append(k.records, kept)
	return nil
}

func (k *keptRecords) WithAttrs([]slog.Attr) slog.Handler { return k }

func (k *keptRecords) WithGroup(string) slog.Handler { return k }

// messages is the message of each record kept, in the order they were logged.
func (k *keptRecords) messages() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	messages := make([]string, 0, len(k.records))
	for _, record := range k.records {
		messages = append(messages, record.message)
	}
	return messages
}

// values is the value of key on each record kept that carries it, in the order they were logged.
func (k *keptRecords) values(key string) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var values []string
	for _, record := range k.records {
		if value, ok := record.values[key]; ok {
			values = append(values, value)
		}
	}
	return values
}

// reset forgets every record kept.
func (k *keptRecords) reset() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.records = nil
}

// seedGitHubRepository is the bare repository the stand-in serves as acme/widgets (remote): one
// commit on main holding tracked.txt (head), pushed from a colocated jj repository, as the
// daemon's own tests seed a remote.
func seedGitHubRepository(t *testing.T, root string) (remote, head string) {
	t.Helper()
	fixture := fixturegit.Isolated(t, filepath.Join(root, "home"))
	remote = filepath.Join(root, "remote.git")
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	seed := filepath.Join(root, "seed")
	fixture.Run(root, fixturegit.JJInit(seed, true)...)
	if err := os.WriteFile(filepath.Join(seed, "tracked.txt"), []byte("tracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixture.Run(seed, "jj", "describe", "-m", "the tree GitHub holds", "-R", seed)
	fixture.Run(seed, "jj", "git", "remote", "add", "origin", remote, "-R", seed)
	fixture.Run(seed, "jj", "bookmark", "set", "main", "-R", seed)
	fixture.Run(seed, "jj", "git", "push", "--remote", "origin", "--bookmark", "exact:main", "--allow-empty-description", "-R", seed)
	return remote, strings.TrimSpace(fixture.Out(root, "git", "--git-dir="+remote, "rev-parse", "refs/heads/main"))
}
