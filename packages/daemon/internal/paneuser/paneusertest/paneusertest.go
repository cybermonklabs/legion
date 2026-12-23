// Package paneusertest is the pane user's helper as a test stands it in: a switch whose helper is a
// shell script of the test's own, run as the test's own user (StandIn, StandInStopping for a row
// that runs beside others and gives its switch a short stop of its own, or StandInWithEnd for a
// row whose end op is a script of its own too), the self-test's helper that answers its own pid
// (AnswersItsOwnPID), and the two helpers every act that waits on the pane user is held to — one
// the pane user stopped with SIGSTOP (Stops), and one that writes a line with no end
// (WritesAnEndlessLine) — with the short bound such a row gives the op it sends (Bound) and the
// reads of its verdict: the act answered (Ended), it failed naming the op and the bound
// (NamesTheBound), the pid a script wrote (PIDIn), a process still runs (Running), the helper
// goes (Gone) or goes and is reaped (Reaped), and what it said of a long text the helper wrote is
// cut to the bound (CutToTheBound).
//
// No read of a verdict holds a call to a short span of its own: the end of a helper takes the
// stop's grace and delay, the end op's start and its scan of /proc, each as long as a loaded
// machine makes it, and a call that waits on the pane user past its bound waits for ever. So each
// wait is testwait's (testwait.Receive, testwait.Until), and a call that waits for ever fails by
// name there (INFRA-7852).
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

// RowBound is the bound a row gives the op it sends (Bound): long enough for a helper that answers
// to answer, short enough that a row reads the end in a second.
const RowBound = time.Second

// RowGrace and RowDelay are the stop a row gives a helper that has not stopped once it is told to:
// the grace between the SIGTERM and the SIGKILL of its group, and the delay a child holding its
// pipe gets (procgroup's StopGrace and WaitDelay, a second each in the product). Every end of a
// helper spends both after the op's bound, twice for a helper that does not stop (the switch's
// own wait, then the end's), so a row reads an end in a second or two rather than in the
// product's five. Bound gives them to the whole test binary, StandInStopping to one switch.
const (
	RowGrace = 200 * time.Millisecond
	RowDelay = 500 * time.Millisecond
)

// Bound gives op the bound span for the rest of t (paneuser.Bounds), and procgroup's grace and
// delay the row's (RowGrace, RowDelay). All three are variables of the whole test binary, so t
// may not be parallel: t.Setenv, which refuses a parallel test, holds it to that. Subtests of t
// may run beside each other under the bounds t gave. A parallel row whose op's bound is its
// caller's own, as the boot probe's is, gives its switch the row's stop alone (StandInStopping).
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

// set gives *variable value until t ends.
func set(t *testing.T, variable *time.Duration, value time.Duration) {
	previous := *variable
	*variable = value
	t.Cleanup(func() { *variable = previous })
}

// Helper is one stand-in helper: the switch that runs it, and the file each run of it writes its
// pid to first.
type Helper struct {
	Switch paneuser.Switch
	pids   string
}

// endEnv makes this test binary, run by a stand-in for the end op, the real end
// (paneuser.EndSession) rather than the tests (init).
const endEnv = "LEGION_PANEUSERTEST_END"

// graceEnv and delayEnv hand that run the stop's grace and delay of the switch that started it
// (procgroup.StopGraceBound and WaitDelayBound as they stood, which Bound shortens, or the row's
// own stop, StandInStopping), so the end gives a stand-in the stop a row's own Host gives it.
const (
	graceEnv = "LEGION_PANEUSERTEST_GRACE"
	delayEnv = "LEGION_PANEUSERTEST_DELAY"
)

// StandIn is a helper whose every op but the end is the shell script body, run as this process's
// own user through a switch with no sudo, as paneuser.NewSwitch's empty sudo runs it. The script
// writes its pid to a file first, which Gone reads, and t's cleanup kills that process where it is
// still there, so a row that failed leaves nothing running. The end op (paneuser.OpEnd) is the
// real one: the script runs this test binary for it, which init turns into the end, so a row
// reads the daemon's real end of a helper that will not stop.
func StandIn(t *testing.T, account paneuser.Account, body string) *Helper {
	t.Helper()
	return standIn(t, account, realEnd(t, procgroup.StopGraceNow(), procgroup.WaitDelayNow()), body, 0, 0)
}

// StandInStopping is StandIn whose switch, and the real end it runs, give a helper that has not
// stopped once it is told to the row's stop (RowGrace, RowDelay) as a stop of that switch's own
// (paneuser.NewSwitchStopping), and leave procgroup's alone: a row that runs beside others, and
// so may not call Bound, reads the end of a helper that will not stop in a second or two.
func StandInStopping(t *testing.T, account paneuser.Account, body string) *Helper {
	t.Helper()
	return standIn(t, account, realEnd(t, RowGrace, RowDelay), body, RowGrace, RowDelay)
}

// StandInWithEnd is StandIn whose end op is the shell script end rather than the real one, for a
// row that reads what the daemon makes of an end helper's answer: the end is the pane user's too.
// The helper exits once end has run, with end's status, so end never runs into body.
func StandInWithEnd(t *testing.T, account paneuser.Account, end, body string) *Helper {
	t.Helper()
	return standIn(t, account, end, body, 0, 0)
}

// realEnd is the end op's script of a stand-in whose end is the real one: it runs this test
// binary, which init turns into the end, handing it grace and delay as the stop it gives.
func realEnd(t *testing.T, grace, delay time.Duration) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("this test binary: %v", err)
	}
	// The caller waits for this child's exit. Keep race detection, but do not
	// spend its one-second exit delay after the helper has finished its work.
	gorace := strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
	return "export " + endEnv + "=1 " + graceEnv + "=" + grace.String() + " " + delayEnv + "=" + delay.String() + "\n" +
		"export GORACE=" + shellprefix.Literal(gorace) + "\n" +
		"exec " + shellprefix.Literal(self) + "\n"
}

// standIn is the stand-in helper whose end op is the script end and whose every other op is the
// script body, through a switch with no sudo whose stop is grace and delay where both are set
// (paneuser.NewSwitchStopping), and procgroup's otherwise (paneuser.NewSwitch).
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

// init makes this test binary the end op's helper where a stand-in ran it for that op (endEnv):
// it reads the request on its standard input as `legion worker-shim host end` reads it, ends the
// session it names (paneuser.EndSession) and answers its done line, and exits before any test
// runs.
func init() {
	if os.Getenv(endEnv) == "" {
		return
	}
	os.Exit(serveEnd())
}

func serveEnd() int {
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
	done := paneuser.ActLine{Kind: paneuser.LineDone}
	if err := paneuser.EndSession(ctx, wanted.Session); err != nil {
		done.Error = err.Error()
	}
	if err := json.NewEncoder(os.Stdout).Encode(done); err != nil {
		return 1
	}
	return 0
}

// Stops is a helper that writes each of lines, one protocol line each, and then stops itself with
// SIGSTOP, as any process of the pane user's may stop it (StopsForGood). It ignores SIGTERM, which
// a SIGCONT would otherwise let end it, and SIGPIPE, so only a kill ends it.
func Stops(lines ...string) string {
	return written(lines) + "trap '' TERM PIPE\n" + StopsForGood
}

// StopsForGood is the end of a stand-in script that stops itself with SIGSTOP and, once a SIGCONT
// resumes it, sleeps a day, longer than any test binary's deadline: a stand-in the switch resumed
// and left behind is still there when Gone or ReapedAt give up, no later than that deadline, and
// never ends by itself into a pass.
const StopsForGood = "kill -STOP $$\nexec sleep 86400\n"

// WritesAnEndlessLine is a helper that writes each of lines and then a line that never ends, a
// byte every 50 ms and no newline, far below the length the switch refuses a line at. It ignores
// SIGPIPE and its input, so neither the close of its input nor of its output stops it.
func WritesAnEndlessLine(lines ...string) string {
	return written(lines) + "trap '' PIPE\nwhile :; do printf x 2>/dev/null; sleep 0.05; done\n"
}

// AnswersItsOwnPID is a helper that reads its request and answers answer, as the self-test's
// helper does, with the pid of its own process in place of answer's: with no sudo, the process the
// switch started, whose /proc entry a row reads. It then runs then, the rest of its script. The
// line is answer as JSON with a pid of 0, which sed puts the shell's own pid ($$) in place of.
func AnswersItsOwnPID(answer paneuser.SelfTestAnswer, then string) string {
	answer.PID = 0
	// A SelfTestAnswer holds ints, strings and slices of them alone, which always marshal.
	line, _ := json.Marshal(answer)
	return "read -r _ || exit 1\n{\n" + written([]string{string(line)}) + "} | sed 's/\"pid\":0/\"pid\":'$$'/'\n" + then
}

// written is the script that writes lines, one a line.
func written(lines []string) string {
	var script strings.Builder
	for _, line := range lines {
		script.WriteString("printf '%s\\n' " + shellprefix.Literal(line) + "\n")
	}
	return script.String()
}

// Ended runs act, which sends op through a stand-in, and answers its error. It waits for the
// answer with testwait.Receive: a call that waits on a helper of the pane user's past op's bound
// waits for ever, so it fails there by name, and one a loaded machine makes slow passes.
func Ended(t *testing.T, op string, act func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- act() }()
	return testwait.Receive(t, "the "+op+" act's answer", done)
}

// NamesTheBound fails t unless err is the end of op's bound: a paneuser.BoundError of op and its
// bound, whose words name both.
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

// Gone fails t unless the process the helper's last run wrote its pid as goes: no process of that
// pid, or one that has exited and is not yet reaped. A call whose bound ended its helper answers
// once that helper is gone, unless the kill did not end it within the stop's delay, as a loaded
// machine can make a killed process's exit take; the call then answers at once and reaps it
// whenever it does end (finish). So Gone waits for it with testwait.Until.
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

// Reaped fails t unless the helper's last run goes and is reaped: no process of the pid it wrote
// is left, not even one that has exited and waits to be reaped. A stand-in runs with no sudo, so
// that run is the very process the switch started for its op, which the daemon's user may signal
// and must reap, however the end of it went. It waits as Gone does.
func (h *Helper) Reaped(t *testing.T) {
	t.Helper()
	ReapedAt(t, "the stand-in helper", h.pids)
}

// ReapedAt is Reaped of the process that wrote its pid to the file pids, such as an end op's
// script of a row's own (StandInWithEnd); what names it in the failure.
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

// StateOf is what a process's /proc/<pid>/stat gives after the process's name: its state, then
// its parent's pid and every field after them, space-separated. The name ends at the last ')',
// since a name may hold one.
func StateOf(stat []byte) string {
	return strings.TrimSpace(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
}

// Running is what pid's /proc/<pid>/stat gives after its name (StateOf), and whether that process
// still runs: not where the read fails or gives no state, nor where the process has exited and
// waits to be reaped (Z) or is dead (X).
func Running(pid int) (state string, ok bool) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", false
	}
	state = StateOf(stat)
	return state, state != "" && !strings.HasPrefix(state, "Z") && !strings.HasPrefix(state, "X")
}

// PIDIn is the pid written to the file pids, and false where none is.
func PIDIn(pids string) (int, bool) {
	read, err := os.ReadFile(pids)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(read)))
	return pid, err == nil && pid > 0
}

// CutToTheBound fails t unless said — an error the daemon answered, or a value it logged, that
// carries a text a process of the pane user wrote, mark followed by a run of fill, wrote bytes of
// ASCII in all — carries at most paneuser.LineKept bytes of that text, its start among them, and
// names the bytes it cut, as paneuser.CutText cuts it: the mark between the text's two ends
// (redact.EndsMark) counts every byte the cut left out, which for ASCII is the same count for
// every text of that length, the mark's own bytes taken from the bound.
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
