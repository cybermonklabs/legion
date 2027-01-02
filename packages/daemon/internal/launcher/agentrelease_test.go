package launcher

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReleaseTakesAClosedGateAndAnOpenEndsIt(t *testing.T) {
	t.Parallel()
	gate := &toldOrders{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{},
		child: &child{generation: 7, runEnded: make(chan struct{}), orders: gate}}
	order := func(op shimwire.AdmissionOp) shimwire.LauncherAdmissionAnswer {
		return m.admission(shimwire.LauncherAdmission{ID: "a-" + string(op), Generation: 7, Op: op})
	}
	if answer := order(shimwire.AdmissionOpRelease); answer.Error == nil || answer.Error.Code != shimwire.OrderMalformed ||
		!strings.Contains(answer.Error.Message, "closed gate") || answer.Validate() != nil {
		t.Fatalf("a release while the gate is open: %#v, want a valid malformed answer that asks for a closed gate", answer)
	}
	for _, tc := range []struct {
		op   shimwire.AdmissionOp
		want shimwire.LauncherAdmissionStatus
	}{
		{shimwire.AdmissionOpClose, shimwire.LauncherAdmissionStatus{Closed: true}},
		{shimwire.AdmissionOpRelease, shimwire.LauncherAdmissionStatus{Closed: true, Released: true}},
		{shimwire.AdmissionOpRelease, shimwire.LauncherAdmissionStatus{Closed: true, Released: true}},
		{shimwire.AdmissionOpStatus, shimwire.LauncherAdmissionStatus{Closed: true, Released: true}},
		{shimwire.AdmissionOpOpen, shimwire.LauncherAdmissionStatus{}},
		{shimwire.AdmissionOpStatus, shimwire.LauncherAdmissionStatus{}},
	} {
		answer := order(tc.op)
		if answer.Status == nil || *answer.Status != tc.want || answer.Validate() != nil {
			t.Fatalf("the launcher answered %s with %#v (status %+v), want the status %+v", tc.op, answer, answer.Status, tc.want)
		}
	}
	// Each release reads the gate before and after it gives anything back.
	if want := []string{"status", "close", "status", "status", "status", "status", "status", "open", "status"}; !slices.Equal(gate.ops, want) {
		t.Fatalf("the runner was told %q, want %q: a release changes no gate", gate.ops, want)
	}
}

// TestTheGateCountsWhatTheRunnerStillHasToSendOnTheWire shows that the launcher puts each count of the
// runner into its answer.
func TestTheGateCountsWhatTheRunnerStillHasToSendOnTheWire(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		runner agentrun.Admission
		want   shimwire.LauncherAdmissionStatus
	}{
		"an end that the daemon has not confirmed": {agentrun.Admission{EndsUnsent: true}, shimwire.LauncherAdmissionStatus{EndsUnsent: true}},
		"a declared wait that is not sent":         {agentrun.Admission{WaitsUnsent: true}, shimwire.LauncherAdmissionStatus{WaitsUnsent: true}},
		"a report that is not sent":                {agentrun.Admission{ReportsUnsent: true}, shimwire.LauncherAdmissionStatus{ReportsUnsent: true}},
		"owed work":                                {agentrun.Admission{WorkOwed: true}, shimwire.LauncherAdmissionStatus{WorkOwed: true}},
	} {
		gate := &toldOrders{toldGate: toldGate{status: tc.runner}}
		m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{},
			child: &child{generation: 7, runEnded: make(chan struct{}), orders: gate}}
		answer := m.admission(shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpStatus})
		if answer.Status == nil || *answer.Status != tc.want {
			t.Errorf("%s: the launcher answered %+v, want %+v", name, answer.Status, tc.want)
		}
	}
}

// TestAnOrderOfALineThatHasEndedChangesNothing hands out an order, ends its line, and then applies it, as
// the goroutine of an ended connection would: the order runs nothing, and the gate keeps what the next
// connection made of it.
func TestAnOrderOfALineThatHasEndedChangesNothing(t *testing.T) {
	t.Parallel()
	gate := &toldOrders{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{},
		child: &child{generation: 7, runEnded: make(chan struct{}), orders: gate}}
	older := &admissions{gate: &m.admitting}
	older.more.L = &older.mu
	older.take(shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpClose})
	order, ok := older.next()
	if !ok {
		t.Fatal("the line handed out no order")
	}
	older.end()
	if answer := m.admission(shimwire.LauncherAdmission{ID: "b-1", Generation: 7, Op: shimwire.AdmissionOpOpen}); answer.Status == nil {
		t.Fatalf("the next connection's open: %#v", answer)
	}
	if _, applied := older.apply(func() shimwire.LauncherAdmissionAnswer { return m.admission(order) }); applied {
		t.Error("an order of a line that has ended applied")
	}
	if want := []string{"open"}; !slices.Equal(gate.ops, want) {
		t.Fatalf("the runner was told %q, want %q: the order of the ended line has the last word", gate.ops, want)
	}
}

// TestTheEndOfALineWaitsForTheOrderThatApplies ends a line while one of its orders holds the gate: the end
// comes after the order.
func TestTheEndOfALineWaitsForTheOrderThatApplies(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester"}
	line := &admissions{gate: &m.admitting}
	line.more.L = &line.mu
	applying, finish := make(chan struct{}), make(chan struct{})
	applied := make(chan bool, 1)
	go func() {
		_, ok := line.apply(func() shimwire.LauncherAdmissionAnswer {
			close(applying)
			<-finish
			return shimwire.LauncherAdmissionAnswer{}
		})
		applied <- ok
	}()
	<-applying
	ended := make(chan struct{})
	go func() { line.end(); close(ended) }()
	select {
	case <-ended:
		t.Fatal("the line ended while one of its orders applied")
	case <-time.After(200 * time.Millisecond):
	}
	close(finish)
	if !<-applied {
		t.Error("the order that began before the end did not apply")
	}
	<-ended
}

// TestAReleaseGivesBackWhatRunsBesideTheAgentAndKeepsTheAgent is the launcher's half of a suspend and
// resume: the release ends the program beside the agent, which gives back its roles and registration as it
// leaves, and no agent program ends or starts; the open starts the program beside the agent again, told
// that it resumes.
func TestAReleaseGivesBackWhatRunsBesideTheAgentAndKeepsTheAgent(t *testing.T) {
	t.Parallel()
	const runs = `while :; do sleep 0.02; done`
	for name, tc := range map[string]struct {
		leaves string
		says   string
	}{
		"gives back":     {leaves: `trap 'echo >>"$1/left"; exit 0' TERM`},
		"cannot give up": {leaves: `trap 'exit 4' TERM`, says: "did not confirm"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, command, env, dir, active := agentOrder(t)
			m.cfg.RolesDir = shortTempDir(t)
			seen := t.TempDir()
			command.Agent.Beside = [][]string{{"/bin/sh", "-c", `
				[ -z "$AGENT_ACP_RESUMED" ] || { echo "$AGENT_ACP_RESUMED" >>"$1/resumed"; exec sleep 600; }
				` + tc.leaves + `
				echo >>"$1/starts"
				` + runs, "beside", seen}}
			gate := &toldOrders{}
			agentFile := filepath.Join(seen, "agent")
			heldRunner(m, func(ctx context.Context, host agentrun.Host, daemon agentrun.Daemon) error {
				process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", `echo $$ >>"$0"; exec sleep 600`, agentFile}})
				if err != nil {
					return err
				}
				daemon.Opened(gate)
				<-ctx.Done()
				return process.End(context.Background())
			})
			ctx, end := context.WithCancel(t.Context())
			defer end()
			if err := m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})}); err != nil {
				t.Fatal(err)
			}
			if !untilFile(t, filepath.Join(seen, "starts")) || !untilFile(t, agentFile) {
				t.Fatal("the agent or the program beside it did not start")
			}
			order := func(op shimwire.AdmissionOp) shimwire.LauncherAdmissionAnswer {
				return m.admission(shimwire.LauncherAdmission{ID: "a-" + string(op), Generation: 7, Op: op})
			}
			for range 2000 {
				if order(shimwire.AdmissionOpStatus).Status != nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			agent := agentPID(t, agentFile)
			time.Sleep(100 * time.Millisecond)

			if answer := order(shimwire.AdmissionOpClose); answer.Status == nil || !answer.Status.Closed {
				t.Fatalf("the close: %#v", answer)
			}
			answer := order(shimwire.AdmissionOpRelease)
			if answer.Validate() != nil {
				t.Fatalf("the release's answer %#v is not valid", answer)
			}
			if tc.says == "" {
				if answer.Status == nil || !answer.Status.Released || !answer.Status.Closed {
					t.Fatalf("the release: %#v, want a closed gate whose roles are given back", answer)
				}
				if _, err := os.Stat(filepath.Join(seen, "left")); err != nil {
					t.Errorf("the program beside the agent did not leave at the release: %v", err)
				}
			} else if answer.Error == nil || answer.Error.Code != shimwire.OrderNotKnown || !strings.Contains(answer.Error.Message, tc.says) {
				t.Fatalf("the release: %#v, want not-known that says %q", answer, tc.says)
			}
			time.Sleep(1500 * time.Millisecond)
			if starts, err := os.ReadFile(filepath.Join(seen, "starts")); err != nil || len(starts) != 1 {
				t.Errorf("the program beside the agent started %d times (%v), want once before the open", len(starts), err)
			}
			if _, err := os.Stat(filepath.Join(seen, "resumed")); err == nil {
				t.Error("the program beside the agent started again before the open")
			}
			if status := order(shimwire.AdmissionOpStatus).Status; status == nil || status.Released != (tc.says == "") {
				t.Errorf("the status after the release: %+v, want released %v", status, tc.says == "")
			}

			if answer := order(shimwire.AdmissionOpOpen); answer.Status == nil || answer.Status.Closed || answer.Status.Released {
				t.Fatalf("the open: %#v, want an open gate whose roles are taken again", answer)
			}
			if !untilFile(t, filepath.Join(seen, "resumed")) {
				t.Fatal("the program beside the agent did not start again at the open")
			}
			time.Sleep(100 * time.Millisecond)
			if resumed, err := os.ReadFile(filepath.Join(seen, "resumed")); err != nil || string(resumed) != "1\n" {
				t.Errorf("the starts after the open say %q (%v), want one that knows that it resumes", resumed, err)
			}
			if again := agentPID(t, agentFile); again != agent {
				t.Errorf("the agent program is %d after the open, want %d: it ended or started again", again, agent)
			}
			if err := syscall.Kill(agent, 0); err != nil {
				t.Errorf("the agent program %d does not run after the suspend and the resume: %v", agent, err)
			}
			closes := 0
			for _, op := range gate.ops {
				if op == "close" {
					closes++
				}
			}
			if closes != 1 || gate.ops[len(gate.ops)-1] != "open" {
				t.Errorf("the runner was told %q, want one close and an open at the end", gate.ops)
			}
			end()
			<-active.runEnded
		})
	}
}

// agentPID is the process of the agent, which wrote its number once for each start.
func agentPID(t *testing.T, file string) int {
	t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(text))
	if len(lines) != 1 {
		t.Fatalf("the agent program started %d times (%q), want once", len(lines), text)
	}
	pid, err := strconv.Atoi(lines[0])
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// When the reader of a connection ends, no admission order of the connection applies any more, though the teardown
// of the connection has not run: an order that waits for the gate behind one that applies never applies.
//
// Controls (run first): a reader that leaves the end of the line to the teardown, and an end that waits for the gate
// before it ends the line, each let the waiting order apply or never end the line, and the case fails.
func TestNoAdmissionOrderAppliesAfterTheReaderOfItsConnectionEnds(t *testing.T) {
	t.Parallel()
	gate := &toldOrders{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{},
		child: &child{generation: 7, runEnded: make(chan struct{}), orders: gate}}
	line := &admissions{gate: &m.admitting}
	line.more.L = &line.mu
	applying, finish := make(chan struct{}), make(chan struct{})
	go line.apply(func() shimwire.LauncherAdmissionAnswer {
		close(applying)
		<-finish
		return shimwire.LauncherAdmissionAnswer{}
	})
	<-applying
	waited := make(chan bool, 1)
	go func() {
		_, applied := line.apply(func() shimwire.LauncherAdmissionAnswer {
			return m.admission(shimwire.LauncherAdmission{ID: "a-2", Generation: 7, Op: shimwire.AdmissionOpClose})
		})
		waited <- applied
	}()
	daemonEnd, launcherEnd := net.Pipe()
	t.Cleanup(func() { _ = launcherEnd.Close() })
	_ = daemonEnd.Close()
	read := make(chan struct{})
	go func() {
		m.readCommands(newCommandQueue(), shimwire.NewReader(launcherEnd), nil, line)
		close(read)
	}()
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the line to end when its reader ends", func() bool {
		line.mu.Lock()
		defer line.mu.Unlock()
		return line.ended
	})
	close(finish)
	if <-waited {
		t.Error("an order that waited for the gate applied after the reader of its connection ended")
	}
	<-read
	if slices.Contains(gate.ops, "close") {
		t.Errorf("the runner was told %q, want no close of the ended connection", gate.ops)
	}
}

// The line of a connection ends before the end of its agent calls takes the manager's lock: while another holder keeps
// that lock, an order that waits for the gate still finds the line ended, and does not apply.
//
// Control (run first): a reader that ends the agent calls before it ends the line waits for the manager's lock with the
// line still open, and the case fails.
func TestTheLineEndsBeforeTheEndOfTheAgentCallsTakesTheManagersLock(t *testing.T) {
	t.Parallel()
	gate := &toldOrders{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{},
		child: &child{generation: 7, runEnded: make(chan struct{}), orders: gate}}
	line := &admissions{gate: &m.admitting}
	line.more.L = &line.mu
	applying, finish := make(chan struct{}), make(chan struct{})
	go line.apply(func() shimwire.LauncherAdmissionAnswer {
		close(applying)
		<-finish
		return shimwire.LauncherAdmissionAnswer{}
	})
	<-applying
	waited := make(chan bool, 1)
	go func() {
		_, applied := line.apply(func() shimwire.LauncherAdmissionAnswer {
			return m.admission(shimwire.LauncherAdmission{ID: "a-2", Generation: 7, Op: shimwire.AdmissionOpClose})
		})
		waited <- applied
	}()
	m.mu.Lock() // Another holder of the manager's lock, such as a slot's report.
	held := true
	t.Cleanup(func() {
		if held {
			m.mu.Unlock()
		}
		select {
		case <-finish:
		default:
			close(finish)
		}
	})
	calls := &agentCalls{waits: map[string]chan shimwire.Frame{}}
	daemonEnd, launcherEnd := net.Pipe()
	t.Cleanup(func() { _ = launcherEnd.Close() })
	_ = daemonEnd.Close()
	read := make(chan struct{})
	go func() {
		m.readCommands(newCommandQueue(), shimwire.NewReader(launcherEnd), calls, line)
		close(read)
	}()
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the line to end while another holder keeps the manager's lock", func() bool {
		line.mu.Lock()
		defer line.mu.Unlock()
		return line.ended
	})
	close(finish)
	if <-waited {
		t.Error("an order that waited for the gate applied while the end of the agent calls waited for the manager's lock")
	}
	held = false
	m.mu.Unlock()
	<-read
	m.mu.Lock()
	ended := calls.ended
	m.mu.Unlock()
	if !ended {
		t.Error("the agent calls of the connection did not end with its reader")
	}
	if slices.Contains(gate.ops, "close") {
		t.Errorf("the runner was told %q, want no close of the ended connection", gate.ops)
	}
}

// The launcher counts work of its own in each of its slots, which no agent's turn counts: a command that it runs for a
// role, such as the warming of CodeGraph, or the reports that a slot's last agent left and that it still sends. The
// admission answer of one slot names the work of another, and a launcher with none names none.
//
// Controls (run first): a launcher that reads only the slot of the order, or one that ignores its role commands,
// answers with no work of its own, and a case fails.
func TestTheGateCountsTheLaunchersOwnWorkInEachSlot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set  func(*manager)
		want string
	}{
		"nothing":                         {set: func(*manager) {}},
		"a role command":                  {set: func(m *manager) { m.roleCommands = map[*roleCommandHold]bool{{}: true} }, want: "reviewer"},
		"reports that it still sends":     {set: func(m *manager) { m.sender = &reportSender{} }, want: "reviewer"},
		"a command that outlived its end": {set: func(m *manager) { m.commandsLeft.Add(1) }, want: "reviewer"},
	} {
		tester := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{},
			child: &child{generation: 7, runEnded: make(chan struct{}), orders: &toldOrders{}}}
		reviewer := &manager{role: "reviewer", private: t.TempDir(), requests: map[string]request{}}
		tester.slots = []*manager{tester, reviewer}
		reviewer.slots = tester.slots
		tc.set(reviewer)
		answer := tester.admission(shimwire.LauncherAdmission{ID: "a-1", Generation: 7, Op: shimwire.AdmissionOpStatus})
		switch {
		case answer.Status == nil:
			t.Errorf("%s: the launcher answered %#v, want a status", name, answer)
		case tc.want == "" && answer.Status.LauncherWork != "":
			t.Errorf("%s: the launcher names work of its own %q, want none", name, answer.Status.LauncherWork)
		case !strings.Contains(answer.Status.LauncherWork, tc.want):
			t.Errorf("%s in another slot: the launcher names work of its own %q, want the %s slot named", name, answer.Status.LauncherWork, tc.want)
		}
	}
}

// workSent waits for the next state that the slot sends, after the before ones it sent earlier, and requires it to
// name the launcher's own work with want, or to name none when want is empty. It gives the count of states so far.
func workSent(t *testing.T, out *lockedBuffer, before int, step, want string) int {
	t.Helper()
	var states []shimwire.LauncherState
	testwait.Eventually(t, "the launcher sends the slot's state after "+step, func() bool {
		text := out.String()
		if whole := strings.LastIndex(text, "\n"); whole >= 0 {
			states = decodeStates(t, text[:whole+1])
		}
		return len(states) > before
	})
	child := states[before].Child
	switch {
	case child == nil:
		t.Fatalf("after %s the slot sent %#v, want the state of its agent", step, states[before])
	case want == "" && child.LauncherWork != "":
		t.Fatalf("after %s the slot's state names work of the launcher %q, want none", step, child.LauncherWork)
	case !strings.Contains(child.LauncherWork, want):
		t.Fatalf("after %s the slot's state names work of the launcher %q, want %q", step, child.LauncherWork, want)
	}
	return len(states)
}

// The state of a slot's agent names the launcher's own work in any of its slots, as the admission answer does, and the
// launcher sends each slot's state again when that work starts or ends: a command that it runs for a role, one that
// outlived its end, and the reports that a slot's last agent left and that it still sends. The daemon starts an
// issue's quiet period only when the last of that work ends.
//
// Controls (run first): a state that leaves the launcher's work out, a count that leaves out a command that outlived
// its end, and a hold, release or end of that work that sends no state each fail a step.
func TestTheStateOfEachSlotFollowsTheLaunchersOwnWork(t *testing.T) {
	t.Parallel()
	slots := func(t *testing.T, other *manager) *lockedBuffer {
		out := &lockedBuffer{}
		builder := &manager{role: "builder", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out),
			child: &child{generation: 7, pid: 42}}
		builder.slots = []*manager{builder, other}
		other.slots = builder.slots
		return out
	}
	t.Run("a command of another slot", func(t *testing.T) {
		t.Parallel()
		reviewer := &manager{role: "reviewer", private: t.TempDir(), requests: map[string]request{}}
		out := slots(t, reviewer)
		hold, err := reviewer.holdRoleCommand(3, func() {})
		if err != nil {
			t.Fatal(err)
		}
		sent := workSent(t, out, 0, "the start of a command", "role reviewer runs 1 command(s)")
		reviewer.releaseRoleCommand(hold)
		sent = workSent(t, out, sent, "the end of the command", "")
		hold, err = reviewer.holdRoleCommand(3, func() {})
		if err != nil {
			t.Fatal(err)
		}
		sent = workSent(t, out, sent, "the start of a second command", "role reviewer runs 1 command(s)")
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		gone := make(chan struct{})
		if err := reviewer.awaitRoleCommand(ended, roleCommand{Argv: []string{"warm"}}, func() error { <-gone; return nil }, func() {}); !errors.Is(err, errCommandLeft) {
			t.Fatalf("the command that does not end was awaited with %v, want %v", err, errCommandLeft)
		}
		reviewer.releaseRoleCommand(hold)
		sent = workSent(t, out, sent, "the release of a command that outlived its end", "role reviewer runs 1 command(s)")
		close(gone)
		workSent(t, out, sent, "the end of the command that outlived its end", "")
	})
	for name, end := range map[string]func(m *manager, board *reportBoard){
		"the reports that a slot still sends":           func(_ *manager, board *reportBoard) { board.answersWith(answers(http.StatusOK, receiptOfLeft)) },
		"the reports that the next run of a slot takes": func(m *manager, _ *reportBoard) { m.takeReports(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := agentManager(t)
			board := newReportBoard(t)
			board.answersWith(losesAnswers)
			pod := board.podWithLogin(t)
			m.cfg.StateHome, m.cfg.roleFixedRoot, m.agentRuns = pod.StateHome, pod.roleFixedRoot, true
			m.writer, m.agentCalls = shimwire.NewWriter(io.Discard), &agentCalls{waits: map[string]chan shimwire.Frame{}}
			leaveReport(t, m.cfg.StateHome, m.role)
			out := slots(t, m)
			life, stop := context.WithCancel(context.Background())
			t.Cleanup(func() { stop(); m.takeReports(nil) })
			m.sendReports(life)
			sent := workSent(t, out, 0, "the start of the sender", "role a still sends the reports")
			end(m, board)
			workSent(t, out, sent, "the end of the sender", "")
		})
	}
}
