package supervise

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type reported struct {
	claim Claim
	state ClaimState
}

func watchReports(h *harness) func() []reported {
	var mu sync.Mutex
	var seen []reported
	h.m.OnDurableState(func(c Claim, state ClaimState) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, reported{claim: c, state: state})
	})
	return func() []reported {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func states(reports []reported) []ClaimState {
	seen := make([]ClaimState, 0, len(reports))
	for _, r := range reports {
		seen = append(seen, r.state)
	}
	return seen
}

func TestAnAskedStopOfAChildsOwnArchitectIsReportedOnceItsRowHoldsIt(t *testing.T) {
	t.Parallel()
	architect := subArchitectClaim()
	stopOf := func(c Claim, by Asker) Event { return RequestStop{Claim: c.Token, By: by} }
	for _, tc := range []struct {
		name  string
		claim Claim
		end   Event
		want  []ClaimState
	}{
		{name: "an operator's stop", claim: architect, end: stopOf(architect, AskedByOperator), want: []ClaimState{StateQueued}},
		{name: "the controller's stop", claim: architect, end: stopOf(architect, AskedByController), want: []ClaimState{StateQueued}},
		{name: "the daemon's own stop", claim: architect, end: stopOf(architect, AskedByDaemon)},
		{name: "the daemon's end of its session", claim: architect, end: RequestEnd{Claim: architect.Token, Reason: "the test ends its session"}},
		{name: "an operator's stop of a worker", claim: queuedClaim(), end: stopOf(queuedClaim(), AskedByOperator)},
		{name: "an operator's stop of the root's architect", claim: rootClaim(), end: stopOf(rootClaim(), AskedByOperator)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, tc.claim)
			h.reach(StateIdle)
			reports := watchReports(h)

			h.must(tc.end)

			h.wantState(StateQueued)
			seen := reports()
			if !slices.Equal(states(seen), tc.want) {
				t.Fatalf("the daemon was told %v, want %v", states(seen), tc.want)
			}
			for _, r := range seen {
				if stored := h.store.load(tc.claim.Token); !r.claim.StopHolds() || !stored.StopHolds() {
					t.Fatalf("the reported claim holds its stop = %t and its row %t, want both", r.claim.StopHolds(), stored.StopHolds())
				}
			}
		})
	}
	t.Run("a stop whose write failed is reported when the write lands", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, architect)
		h.reach(StateIdle)
		reports := watchReports(h)
		h.store.fail("PutClaim", brokenConnection())
		if err := h.handle(stopOf(architect, AskedByOperator)); err == nil {
			t.Fatal("the stop whose write failed returned no error")
		}
		if seen := reports(); len(seen) != 0 {
			t.Fatalf("the daemon was told %v while the write was still owed", states(seen))
		}
		h.store.fail("PutClaim", nil)
		h.must(stopOf(architect, AskedByOperator))
		if seen := states(reports()); len(seen) == 0 || seen[0] != StateQueued {
			t.Fatalf("the daemon was told %v once the write landed, want the stop", seen)
		}
	})
}

// TestAnEndIsReportedWhereItLeavesTheClaimOver: a stop of a worker or an architect, asked or the daemon's own, its
// own exit and the daemon's end of its session leave the claim queued with no process. On an issue that left the
// workflow (a done issue) the store marks that claim over, and the end reports the queued state with the mark, so the
// daemon's task observation can wake the issue's task reconcile: a worker's claim, or an architect's that holds an
// owner's task, may hold the done issue's task. On an open issue the end reports nothing, as before. A write the
// database did not take owes the report to the write that lands, which makes it only where that write leaves the
// claim over.
func TestAnEndIsReportedWhereItLeavesTheClaimOver(t *testing.T) {
	t.Parallel()
	worker := queuedClaim()
	ends := []struct {
		name    string
		claim   Claim
		reports bool // on a done issue
		end     func(h *harness) Event
	}{
		{"an operator's stop", worker, true, func(*harness) Event { return RequestStop{Claim: worker.Token, By: AskedByOperator, Asked: true} }},
		{"the controller's stop", worker, true, func(*harness) Event { return RequestStop{Claim: worker.Token, By: AskedByController, Asked: true} }},
		{"the daemon's own stop", worker, true, func(*harness) Event { return RequestStop{Claim: worker.Token, By: AskedByDaemon} }},
		{"the worker's own exit", worker, true, func(h *harness) Event {
			return RequestExit{Claim: worker.Token, Generation: h.generation(), Session: h.claim().Session, Reason: "done"}
		}},
		{"the daemon's end of the worker's session", worker, true, func(*harness) Event {
			return RequestEnd{Claim: worker.Token, Reason: "the test ends its session"}
		}},
		{"an operator's stop of the root's architect", rootClaim(), true, func(*harness) Event {
			return RequestStop{Claim: rootClaim().Token, By: AskedByOperator, Asked: true}
		}},
		{"the daemon's own stop of the root's architect", rootClaim(), true, func(*harness) Event {
			return RequestStop{Claim: rootClaim().Token, By: AskedByDaemon}
		}},
		{"the root's architect's own exit", rootClaim(), true, func(h *harness) Event {
			return RequestExit{Claim: rootClaim().Token, Generation: h.generation(), Session: h.claim().Session, Reason: "tree waiting"}
		}},
		{"the daemon's end of the root's architect's session", rootClaim(), true, func(*harness) Event {
			return RequestEnd{Claim: rootClaim().Token, Reason: "the test ends its session"}
		}},
	}
	for _, tc := range ends {
		for _, done := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, issue done %t", tc.name, done), func(t *testing.T) {
				t.Parallel()
				h := newHarnessOf(t, tc.claim)
				h.reach(StateIdle)
				if done {
					h.store.leaveWorkflow(tc.claim.Issue)
				}
				reports := watchReports(h)
				h.must(tc.end(h))
				h.wantState(StateQueued)
				requireOverReport(t, reports(), done && tc.reports)
			})
		}
	}
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprintf("a stop whose write failed, issue done %t", done), func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, worker)
			h.reach(StateIdle)
			if done {
				h.store.leaveWorkflow(worker.Issue)
			}
			reports := watchReports(h)
			h.store.fail("PutClaim", brokenConnection())
			if err := h.handle(RequestStop{Claim: worker.Token, By: AskedByOperator, Asked: true}); err == nil {
				t.Fatal("the stop whose write failed returned no error")
			}
			if h.m.owedWrite == nil {
				t.Fatal("the stop whose write failed left no owed write")
			}
			if seen := reports(); len(seen) != 0 {
				t.Fatalf("the daemon was told %v while the write was still owed", states(seen))
			}
			h.store.fail("PutClaim", nil)
			// The over mark's move makes no claim write of its own on a queued claim (over_test.go), so the only
			// report can be the owed one, made by the repair write the decision starts with.
			h.must(OverMoved{Claim: worker.Token})
			if h.m.owedWrite != nil {
				t.Fatal("the owed write is still owed after a decision that repairs it")
			}
			requireOverReport(t, reports(), done)
		})
	}
}

// TestTheDaemonsEndOverAProcessItFoundGoneIsReportedWhereItLeavesTheClaimOver: the daemon's end of a session over a
// process the daemon already found gone (deadEnd) leaves the claim queued with no process, as the daemon's other end
// does. The process is found gone by a death whose take-back the store did not write (the death then reported
// nothing), or by a read of the process that no death judged. On a done issue the end reports the queued state with
// the over mark, so the daemon's task observation can wake the issue's task reconcile; on an open issue it reports
// nothing.
func TestTheDaemonsEndOverAProcessItFoundGoneIsReportedWhereItLeavesTheClaimOver(t *testing.T) {
	t.Parallel()
	for _, found := range []struct {
		name string
		gone func(t *testing.T) *harness
	}{
		{"a death whose take-back the store did not write", func(t *testing.T) *harness {
			h, _ := workingOverADeadProcessTheTakeBackMissed(t)
			return h
		}},
		{"a read that found the process gone", func(t *testing.T) *harness {
			h := newHarness(t)
			h.reach(StateWorking)
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
				t.Fatalf("the read of the claim's process answered %q, want %q", got, ProcessGone)
			}
			return h
		}},
	} {
		for _, done := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, issue done %t", found.name, done), func(t *testing.T) {
				t.Parallel()
				h := found.gone(t)
				if done {
					h.store.leaveWorkflow(h.claim().Issue)
				}
				if !h.m.deadTurn() {
					t.Fatalf("the claim is %s over a process gone %t, want a turn over a process the daemon found gone",
						h.claim().State, h.m.processGone)
				}
				reports := watchReports(h)
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
				if c := h.claim(); c.Locator != nil {
					t.Fatalf("the ended claim records the process %+v, want it let go", c.Locator)
				}
				requireOverReport(t, reports(), done)
			})
		}
	}
}

// TestAFreshSessionOverAProcessTheDaemonFoundGoneReportsTheEndWhereItLeavesTheClaimOver: a person's fresh session of
// a claim whose process a read found gone ends that session through the daemon's end over a dead process
// (freshSessionOf, deadEnd) before it launches the new agent. On a done issue that end reports the queued, over
// claim first, as the fresh session of an idle claim does through the daemon's end; on an open issue no report
// names an over claim.
func TestAFreshSessionOverAProcessTheDaemonFoundGoneReportsTheEndWhereItLeavesTheClaimOver(t *testing.T) {
	t.Parallel()
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprintf("issue done %t", done), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateWorking)
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
				t.Fatalf("the read of the claim's process answered %q, want %q", got, ProcessGone)
			}
			if done {
				h.store.leaveWorkflow(h.claim().Issue)
			}
			reports := watchReports(h)
			h.must(RequestFreshSession{Claim: h.token, By: AskedByOperator})
			seen := reports()
			over := slices.IndexFunc(seen, func(r reported) bool { return ClaimOver(&r.claim) })
			if !done {
				if over >= 0 {
					t.Fatalf("the fresh session on an open issue told the daemon %v, with an over claim at %d; want none over",
						states(seen), over)
				}
				return
			}
			if over != 0 || seen[0].state != StateQueued {
				t.Fatalf("the fresh session on a done issue told the daemon %v, over claim at %d; want the queued, over end first",
					states(seen), over)
			}
		})
	}
}

// requireOverReport requires one report, of the queued state of a claim the store marked over, where over, and
// none otherwise.
func requireOverReport(t *testing.T, seen []reported, over bool) {
	t.Helper()
	if !over {
		if len(seen) != 0 {
			t.Fatalf("the end told the daemon %v, want nothing", states(seen))
		}
		return
	}
	if !slices.Equal(states(seen), []ClaimState{StateQueued}) {
		t.Fatalf("the end on a done issue told the daemon %v, want [queued]", states(seen))
	}
	if c := seen[0].claim; !ClaimOver(&c) {
		t.Fatalf("the reported claim is %s, over %t; want it queued and over", c.State, c.Over)
	}
}

func TestTheOwedReportsAreMadeWhenTheWriteLandsAndNotBefore(t *testing.T) {
	t.Parallel()
	t.Run("two decisions' reports are made in the order they were owed", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateRegistered)
		reports := watchReports(h)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err == nil {
			t.Fatal("the ready whose write failed returned no error")
		}
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		if seen := reports(); len(seen) != 0 {
			t.Fatalf("the daemon was told %v while the writes were still owed", states(seen))
		}

		h.store.fail("PutClaim", nil)
		h.observe(runtime.Alive)

		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking}) {
			t.Fatalf("the repair reported %v, want ready then working, in the order the decisions owed them", seen)
		}
		if stored := h.store.load(testToken); stored.State != StateWorking {
			t.Fatalf("the repaired row reads %s, want working: the reports follow the write, never lead it", stored.State)
		}
	})

	t.Run("a claim write that lands makes the owed report", func(t *testing.T) {
		h := newHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		h.store.fail("PutDelivery", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the confirmation whose write failed returned no error")
		}
		if h.m.owedWrite == nil {
			t.Fatal("the failed confirmation left no mark")
		}
		_ = h.handleQuiet(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking, StateWorking}) {
			t.Fatalf("the daemon was told %v, want the ready, the confirmation's owed working, and the foreign turn's own", seen)
		}
		if h.m.owedWrite != nil {
			t.Fatal("the claim write that landed left the write owed; a landing claim write is the repair")
		}

		h.store.fail("PutDelivery", nil)
		h.observe(runtime.Alive)

		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking, StateWorking}) {
			t.Fatalf("the daemon was told %v; the owed report was made when the claim write landed, and nothing is owed since", seen)
		}
	})

	t.Run("a repair that fails at the head of a decision whose own write lands reports the owed first", func(t *testing.T) {
		h, counted := newCountedHarness(t)
		reports := watchReports(h)
		h.reach(StateRegistered)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err == nil {
			t.Fatal("the ready whose write failed returned no error")
		}
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		if h.claim().Pending == nil {
			t.Fatal("the queued task left no pending delivery; a repair of both rows is what this test needs")
		}
		if h.m.owedWrite == nil {
			t.Fatal("the delivery's own write cleared the mark the two failed decisions left")
		}
		if seen := reports(); len(seen) != 0 {
			t.Fatalf("the daemon was told %v while the writes were still owed", states(seen))
		}

		h.store.fail("PutClaim", nil)
		h.store.fail("PutDelivery", brokenConnection())
		attempted := counted.mark()

		h.must(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})

		if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaimAndDelivery", "PutClaim"}) {
			t.Fatalf("the decision asked for %v, want the repair of both rows, refused, and then its own claim write", asked)
		}
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking, StateReady}) {
			t.Fatalf("the daemon was told %v, want the owed ready and working, in that order, and the landing decision's own ready last", seen)
		}
		if h.m.owedWrite != nil {
			t.Fatal("the claim write that landed left the write owed; a landing claim write is the repair")
		}
		if repaired := h.records.of(repairedWriteLine); len(repaired) != 1 {
			t.Fatalf("the repaired line was written %d times, want once", len(repaired))
		} else if store, ok := repaired[0].attr("store"); !ok || store.String() != "PutClaim" {
			t.Fatalf("the repaired line names the store method %v, want the claim write that landed", store)
		}
	})

	t.Run("a report of a generation the claim has left is dropped", func(t *testing.T) {
		h := newHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		owedAt := h.generation()
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		_ = h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
		if now := h.generation(); now == owedAt {
			t.Fatalf("the claim is still at generation %d; the death was to relaunch it into the next", now)
		}
		if h.m.owedWrite == nil {
			t.Fatal("the failed launch write cleared the mark the turn start left")
		}

		h.store.fail("PutClaim", nil)
		h.advance(testProbe)

		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady}) {
			t.Fatalf("the daemon was told %v; the owed working named a generation the claim has left", seen)
		}
		if dropped := h.logs.lines("an owed report is dropped", "the claim has left the generation it was owed at"); len(dropped) != 1 {
			t.Fatalf("the dropped report is logged %d times, want once: %v", len(dropped), dropped)
		}
	})

	t.Run("a repair whose own write the server judged drops the reports it held", func(t *testing.T) {
		h, counted := newCountedHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		if err := h.handleQuiet(StreamTurnEnd{Claim: testToken}); err == nil {
			t.Fatal("the turn end whose write failed returned no error")
		}
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the second turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		if h.m.owedWrite == nil {
			t.Fatal("the failed turn starts left no mark; the working reports they owe are what this row drops")
		}
		if held := len(h.m.owedWrite.reports); held != 2 {
			t.Fatalf("the mark holds %d reports, want the two working transitions whose writes failed", held)
		}
		written := len(h.records.of(RefusedWriteLine))

		refusal := &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint", Severity: "ERROR"}
		h.store.fail("PutClaim", refusal)
		attempted := counted.mark()

		if err := h.handle(RequestDeliver{Claim: testToken, Task: "the task"}); !errors.Is(err, refusal) {
			t.Fatalf("the deliver whose repair the server refused returned %v, want the refusal", err)
		}

		if h.m.owedWrite != nil {
			t.Fatal("the repair the server refused kept the mark; that write would be made again at every decision for the life of the daemon")
		}
		h.wantState(StateReady)
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady}) {
			t.Fatalf("the daemon was told %v, want the ready alone: the owed working names a state the store never took", seen)
		}
		lines := h.records.of(RefusedWriteLine)[written:]
		if len(lines) != 1 {
			t.Fatalf("the drop wrote %d lines, want the one that is the whole record of it: %v", len(lines), lines)
		}
		line := lines[0]
		if got, ok := line.attr("claim"); !ok || got.String() != string(h.token) {
			t.Fatalf("the line carries claim %v (present %v), want %s", got, ok, h.token)
		}
		if got, ok := line.attr("store"); !ok || got.String() != "PutClaim" {
			t.Fatalf("the line names the store method %v, want the repair's own claim write", got)
		}
		if got, ok := line.attr("error"); !ok {
			t.Fatal("the line carries no error; it is the only record of what the server refused")
		} else if err, isErr := got.Any().(error); !isErr || !errors.Is(err, refusal) {
			t.Fatalf("the line carries error %v, want the server's own refusal %v", got, refusal)
		}
		if got, ok := line.attr("sqlstate"); !ok || got.String() != refusal.Code {
			t.Fatalf("the line reads sqlstate %v (present %v), want %s: the server's code for the refused write", got, ok, refusal.Code)
		}
		if got, ok := line.attr("droppedReports"); !ok || got.Int64() != 2 {
			t.Fatalf("the line reads droppedReports %v (present %v), want 2: the reports the dropped write held", got, ok)
		}

		if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaim"}) {
			t.Fatalf("the decision asked for %v, want the refused repair alone", asked)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending = %+v, want none: the decision ended at the refused repair", p)
		}

		h.store.fail("PutClaim", nil)
		h.advance(testProbe)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)
		if stored := h.store.load(testToken); stored.State != StateWorking {
			t.Fatalf("the turn's start stored %s, want working: this row needs a later write that lands", stored.State)
		}
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking}) {
			t.Fatalf("the daemon was told %v after a write that landed, want the ready and this turn's working: the dropped reports are gone for good", seen)
		}
	})

	t.Run("each report carries the claim of its own decision", func(t *testing.T) {
		h := newHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		_ = h.handle(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)

		h.store.fail("PutClaim", nil)
		h.observe(runtime.Alive)

		seen := reports()
		if states := states(seen); !slices.Equal(states, []ClaimState{StateReady, StateWorking}) {
			t.Fatalf("the daemon was told %v, want ready then the owed working", states)
		}
		owed := seen[len(seen)-1]
		if owed.claim.State != StateWorking {
			t.Fatalf("the owed report carries a claim reading %s, want the working claim of the decision that owed it", owed.claim.State)
		}
		if owed.claim.Generation != h.generation() {
			t.Fatalf("the owed report carries generation %d, want %d: the daemon keys the fact on it",
				owed.claim.Generation, h.generation())
		}
		if stored := h.store.load(testToken); stored.State != StateIdle {
			t.Fatalf("the repaired row reads %s, want idle: the repair writes the claim as the machine holds it now", stored.State)
		}
	})
}
