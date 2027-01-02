package paneusertest

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const RowBound = time.Second

const (
	RowGrace = 200 * time.Millisecond
	RowDelay = 500 * time.Millisecond
)

func Bound(t *testing.T, op string, span time.Duration) {
	t.Helper()
	t.Setenv("LEGION_PANEUSERTEST_BOUND", op)
	bound, ok := paneuser.Bounds[op]
	if !ok {
		t.Fatalf("paneuser.Bounds names no op %q", op)
	}
	set(t, bound, span)
	set(t, &procgroup.StopGraceBound, RowGrace)
	set(t, &procgroup.WaitDelayBound, RowDelay)
}

func set(t *testing.T, variable *time.Duration, value time.Duration) {
	previous := *variable
	*variable = value
	t.Cleanup(func() { *variable = previous })
}

type Helper struct {
	Switch paneuser.Switch
	pids   string
	sudos  string
}

const endEnv = "LEGION_PANEUSERTEST_END"

const (
	sudoEnv     = "LEGION_PANEUSERTEST_SUDO"
	sudoUserEnv = "LEGION_PANEUSERTEST_SUDO_USER"
	sudoPIDs    = "sudo"
	childPIDs   = "child"
)

const (
	graceEnv = "LEGION_PANEUSERTEST_GRACE"
	delayEnv = "LEGION_PANEUSERTEST_DELAY"
)

func StandIn(t *testing.T, account paneuser.Account, body string) *Helper {
	t.Helper()
	return standIn(t, account, "", realEnd(t, procgroup.StopGraceNow(), procgroup.WaitDelayNow()), body, 0, 0)
}

func StandInStopping(t *testing.T, account paneuser.Account, body string) *Helper {
	t.Helper()
	return standIn(t, account, "", realEnd(t, RowGrace, RowDelay), body, RowGrace, RowDelay)
}

func StandInWithEnd(t *testing.T, account paneuser.Account, end, body string) *Helper {
	t.Helper()
	return standIn(t, account, "", end, body, 0, 0)
}

// StandInWithEndUnderSudo is StandInWithEnd with a stand-in sudo in front of each helper.
// The switch starts the stand-in sudo as it starts the real one.
// The stand-in sudo refuses any argument shape but the switch's own.
// It writes its pid to SudoPIDs(op), starts the helper as its child, waits for it to exit,
// and exits with the helper's status.
// At the end of the test, each helper still in the session of its stand-in sudo is killed.
func StandInWithEndUnderSudo(t *testing.T, account paneuser.Account, end, body string) *Helper {
	t.Helper()
	sudos := t.TempDir()
	for _, kind := range []string{sudoPIDs, childPIDs} {
		if err := os.Mkdir(filepath.Join(sudos, kind), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sudo := filepath.Join(t.TempDir(), "sudo")
	script := "#!/bin/sh\n" +
		"export " + sudoEnv + "=" + shellprefix.Literal(sudos) + " " + sudoUserEnv + "=" + shellprefix.Literal(account.Name) + "\n" +
		"exec " + shellprefix.Literal(testBinary(t)) + " \"$@\"\n"
	if err := execfile.Write(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	h := standIn(t, account, sudo, end, body, 0, 0)
	h.sudos = sudos
	t.Cleanup(func() { killChildrenOfSudo(sudos) })
	return h
}

// SudoPIDs is the file where the stand-in sudo of op writes its own pid.
// It is the pid of the process the switch started for op.
func (h *Helper) SudoPIDs(op string) string {
	return filepath.Join(h.sudos, sudoPIDs, op)
}

func testBinary(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("this test binary: %v", err)
	}
	return self
}

func realEnd(t *testing.T, grace, delay time.Duration) string {
	t.Helper()
	return "export " + endEnv + "=1 " + graceEnv + "=" + grace.String() + " " + delayEnv + "=" + delay.String() + "\n" +
		"exec " + shellprefix.Literal(testBinary(t)) + "\n"
}

func standIn(t *testing.T, account paneuser.Account, sudo, end, body string, grace, delay time.Duration) *Helper {
	t.Helper()
	dir := t.TempDir()
	h := &Helper{pids: filepath.Join(dir, "pid")}
	legion := filepath.Join(dir, "legion")
	script := "#!/bin/sh\n" +
		"if [ \"$2\" = " + paneuser.OpEnd + " ]; then\n" +
		end +
		"exit\n" +
		"fi\n" +
		"echo $$ >" + shellprefix.Literal(h.pids) + "\n" + body
	if err := execfile.Write(legion, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	environ := []string{"PATH=" + os.Getenv("PATH")}
	var host paneuser.Switch
	var err error
	if grace > 0 && delay > 0 {
		host, err = paneuser.NewSwitchStopping(account, environ, sudo, legion, grace, delay)
	} else {
		host, err = paneuser.NewSwitch(account, environ, sudo, legion)
	}
	if err != nil {
		t.Fatalf("the stand-in's switch: %v", err)
	}
	h.Switch = host
	if sudo == "" {
		t.Cleanup(func() {
			if pid, ok := PIDIn(h.pids); ok {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})
	}
	return h
}

func killChildrenOfSudo(sudos string) {
	entries, _ := os.ReadDir(filepath.Join(sudos, childPIDs))
	for _, entry := range entries {
		child, started := PIDIn(filepath.Join(sudos, childPIDs, entry.Name()))
		sudo, ran := PIDIn(filepath.Join(sudos, sudoPIDs, entry.Name()))
		if started && ran && inSession(child, sudo) {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
	}
}

func inSession(pid, session int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	fields := strings.Fields(StateOf(stat))
	return len(fields) > 3 && fields[3] == strconv.Itoa(session)
}

func init() {
	if os.Getenv(sudoEnv) != "" {
		os.Exit(serveSudo())
	}
	if os.Getenv(endEnv) == "" {
		return
	}
	os.Exit(serveEnd())
}

func serveSudo() int {
	sudos, user := os.Getenv(sudoEnv), os.Getenv(sudoUserEnv)
	for _, name := range []string{sudoEnv, sudoUserEnv} {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintf(os.Stderr, "the stand-in sudo could not unset %s: %v\n", name, err)
			return 1
		}
	}
	shape := []string{"-n", "-E", "-H", "-u", user, "--"}
	args := os.Args[1:]
	if user == "" || len(args) <= len(shape) || !slices.Equal(args[:len(shape)], shape) {
		fmt.Fprintf(os.Stderr, "the stand-in sudo takes %q and then a command, not %q\n", shape, args)
		return 1
	}
	argv := args[len(shape):]
	op := argv[len(argv)-1]
	if op == "" || op != filepath.Base(op) || strings.HasPrefix(op, ".") {
		fmt.Fprintf(os.Stderr, "the stand-in sudo names its pid file after the command's last argument, and %q is no file name\n", op)
		return 1
	}
	if err := writePID(filepath.Join(sudos, sudoPIDs), op, os.Getpid()); err != nil {
		fmt.Fprintf(os.Stderr, "the stand-in sudo could not write its pid: %v\n", err)
		return 1
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "the stand-in sudo could not start %q: %v\n", argv, err)
		return 1
	}
	if err := writePID(filepath.Join(sudos, childPIDs), op, cmd.Process.Pid); err != nil {
		fmt.Fprintf(os.Stderr, "the stand-in sudo could not write its child's pid: %v\n", err)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return 1
	}
	err := cmd.Wait()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	fmt.Fprintf(os.Stderr, "the stand-in sudo could not wait for %q: %v\n", argv, err)
	return 1
}

func writePID(dir, name string, pid int) error {
	temp, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	_, err = temp.WriteString(strconv.Itoa(pid) + "\n")
	if closed := temp.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(temp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return err
}

func serveEnd() int {
	recordEndStarted()
	for name, bound := range map[string]*time.Duration{graceEnv: &procgroup.StopGraceBound, delayEnv: &procgroup.WaitDelayBound} {
		if span, err := time.ParseDuration(os.Getenv(name)); err == nil {
			*bound = span
		}
	}
	var asked paneuser.Request
	if err := json.NewDecoder(os.Stdin).Decode(&asked); err != nil {
		fmt.Fprintf(os.Stderr, "read the end request: %v\n", err)
		return 1
	}
	var wanted paneuser.EndRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		fmt.Fprintf(os.Stderr, "read the end request's body: %v\n", err)
		return 1
	}
	ctx := context.Background()
	if !asked.Deadline.IsZero() {
		var passed context.CancelFunc
		ctx, passed = context.WithDeadline(ctx, asked.Deadline)
		defer passed()
	}
	recordEnd("end_started", map[string]any{"session": wanted.Session, "deadline": asked.Deadline})
	done := paneuser.ActLine{Kind: paneuser.LineDone}
	if err := paneuser.EndSession(ctx, wanted.Session); err != nil {
		done.Error = err.Error()
	}
	recordEnd("end_returned", map[string]any{"session": wanted.Session, "error": done.Error})
	if err := json.NewEncoder(os.Stdout).Encode(done); err != nil {
		return 1
	}
	recordEnd("end_answered", nil)
	return 0
}

func Stops(lines ...string) string {
	return written(lines) + "trap '' TERM PIPE\n" + StopsForGood
}

const StopsForGood = "kill -STOP $$\nexec sleep 86400\n"

func WritesAnEndlessLine(lines ...string) string {
	return written(lines) + "trap '' PIPE\nwhile :; do printf x 2>/dev/null; sleep 0.05; done\n"
}

func AnswersItsOwnPID(answer paneuser.SelfTestAnswer, then string) string {
	answer.PID = 0
	line, _ := json.Marshal(answer)
	return "read -r _ || exit 1\n{\n" + written([]string{string(line)}) + "} | sed 's/\"pid\":0/\"pid\":'$$'/'\n" + then
}

func written(lines []string) string {
	var script strings.Builder
	for _, line := range lines {
		script.WriteString("printf '%s\\n' " + shellprefix.Literal(line) + "\n")
	}
	return script.String()
}

func Ended(t *testing.T, op string, act func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- act() }()
	return testwait.Receive(t, "the "+op+" act's answer", done)
}

func NamesTheBound(t *testing.T, err error, op string) {
	t.Helper()
	var bound *paneuser.BoundError
	switch {
	case err == nil:
		t.Fatalf("the %s act answered no error, want the end of its bound", op)
	case !errors.As(err, &bound) || bound.Op != op || bound.Bound != paneuser.Bound(op):
		t.Fatalf("the %s act answered %v, want the end of its bound of %s", op, err, paneuser.Bound(op))
	case !strings.Contains(err.Error(), op) || !strings.Contains(err.Error(), paneuser.Bound(op).String()):
		t.Fatalf("the %s act answered %q, which does not name both the op and its bound of %s", op, err, paneuser.Bound(op))
	}
}

func (h *Helper) Gone(t *testing.T) {
	t.Helper()
	pid, ok := PIDIn(h.pids)
	if !ok {
		t.Fatal("the stand-in helper never ran: it wrote no pid")
	}
	testwait.Until(t, fmt.Sprintf("the stand-in helper, pid %d, to go after its act answered (the last read is its stat after its name: its state first)", pid), func() (string, bool) {
		state, running := Running(pid)
		return state, !running
	})
}

func (h *Helper) Reaped(t *testing.T) {
	t.Helper()
	ReapedAt(t, "the stand-in helper", h.pids)
}

func ReapedAt(t *testing.T, what, pids string) {
	t.Helper()
	pid, ok := PIDIn(pids)
	if !ok {
		t.Fatalf("%s never ran: it wrote no pid to %s", what, pids)
	}
	testwait.Until(t, fmt.Sprintf("%s, pid %d, to be ended and reaped after its act answered (the last read is its stat after its name: its state first)", what, pid), func() (string, bool) {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return "gone", true
		}
		return StateOf(stat), false
	})
}

func StateOf(stat []byte) string {
	return strings.TrimSpace(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
}

func Running(pid int) (state string, ok bool) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", false
	}
	state = StateOf(stat)
	return state, state != "" && !strings.HasPrefix(state, "Z") && !strings.HasPrefix(state, "X")
}

func PIDIn(pids string) (int, bool) {
	read, err := os.ReadFile(pids)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(read)))
	return pid, err == nil && pid > 0
}

func CutToTheBound(t *testing.T, said, mark, fill string, wrote int) {
	t.Helper()
	cut := strings.TrimSpace(strings.Trim(paneuser.CutText(strings.Repeat("x", wrote)), "x"))
	switch kept := strings.Count(said, fill); {
	case !strings.Contains(said, mark):
		t.Fatalf("the daemon said %d bytes that hold nothing of the %d the helper wrote (%.200q…), want a bounded part of them", len(said), wrote, said)
	case kept > paneuser.LineKept:
		t.Errorf("the daemon said %d bytes of the %d the helper wrote, want at most %d (paneuser.LineKept)", kept, wrote, paneuser.LineKept)
	case wrote <= paneuser.LineKept || !strings.HasPrefix(cut, "["):
		t.Fatalf("test setup: a text of %d bytes is no text the bound of %d cuts", wrote, paneuser.LineKept)
	case !strings.Contains(said, cut):
		t.Errorf("the daemon said %d bytes of the %d the helper wrote and named no %q, want the bytes it cut named", kept, wrote, cut)
	}
}
