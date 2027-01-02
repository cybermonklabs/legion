package paneusertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
}

const endEnv = "LEGION_PANEUSERTEST_END"

const (
	graceEnv = "LEGION_PANEUSERTEST_GRACE"
	delayEnv = "LEGION_PANEUSERTEST_DELAY"
)

func StandIn(t *testing.T, account paneuser.Account, body string) *Helper {
	t.Helper()
	return standIn(t, account, realEnd(t, procgroup.StopGraceNow(), procgroup.WaitDelayNow()), body, 0, 0)
}

func StandInStopping(t *testing.T, account paneuser.Account, body string) *Helper {
	t.Helper()
	return standIn(t, account, realEnd(t, RowGrace, RowDelay), body, RowGrace, RowDelay)
}

func StandInWithEnd(t *testing.T, account paneuser.Account, end, body string) *Helper {
	t.Helper()
	return standIn(t, account, end, body, 0, 0)
}

func realEnd(t *testing.T, grace, delay time.Duration) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("this test binary: %v", err)
	}
	return "export " + endEnv + "=1 " + graceEnv + "=" + grace.String() + " " + delayEnv + "=" + delay.String() + "\n" +
		"exec " + shellprefix.Literal(self) + "\n"
}

func standIn(t *testing.T, account paneuser.Account, end, body string, grace, delay time.Duration) *Helper {
	t.Helper()
	dir := t.TempDir()
	h := &Helper{pids: filepath.Join(dir, "pid")}
	legion := filepath.Join(dir, "legion")
	script := "#!/bin/sh\n" +
		"if [ \"$3\" = " + paneuser.OpEnd + " ]; then\n" +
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
		host, err = paneuser.NewSwitchStopping(account, environ, "", legion, grace, delay)
	} else {
		host, err = paneuser.NewSwitch(account, environ, "", legion)
	}
	if err != nil {
		t.Fatalf("the stand-in's switch: %v", err)
	}
	h.Switch = host
	t.Cleanup(func() {
		if pid, ok := PIDIn(h.pids); ok {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return h
}

func init() {
	if os.Getenv(endEnv) == "" {
		return
	}
	os.Exit(serveEnd())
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
