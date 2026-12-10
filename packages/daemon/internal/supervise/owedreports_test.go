package supervise

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// reported is one durable transition the daemon was told about (Machine.OnDurableState), with the
// claim copy it was told it under: the daemon reads the issue, the role and the generation from
// that copy, so which claim a report carries is as much of the fact as the state is.
type reported struct {
	claim Claim
	state ClaimState
}

// watchReports installs the daemon's callback and returns a reader of what it was told, in order.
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

// states is the transitions alone, for a test that holds which were reported and in what order.
func states(reports []reported) []ClaimState {
	seen := make([]ClaimState, 0, len(reports))
	for _, r := range reports {
		seen = append(seen, r.state)
	}
	return seen
}

// A report is made after the write of the transition it reports, so a decision whose write the
// database did not take makes none: the daemon would otherwise be told a claim fact the row does
// not hold and nothing would ever put there. The report is owed with the write, and the repair
// makes it when the write lands — unless what it would tell the daemon has stopped being true,
// which is the two drops below.
//
// The measured incident lost the working report of a turn that started, and with it the daemon's
// record that a woken pod's role came back and took work.
func TestTheOwedReportsAreMadeWhenTheWriteLandsAndNotBefore(t *testing.T) {
	// Two decisions fail under the same outage, each owing the report its write would have
	// carried. Both are made when the repair lands, in the order the decisions made them: the
	// daemon learns what it would have learnt had every write been taken, only later. Neither is
	// made before, because until the write lands the row says neither.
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

	// A claim write that lands while a write is owed is the repair, whichever decision made it:
	// the mark goes, the report the failed decision owed is made, and no later repair is left
	// anything to do. Here the delivery's table is the one the outage is on, so the
	// confirmation's write — the claim and the delivery together — is refused while the claim's
	// own writes land, and the foreign turn that follows writes the claim alone and settles it.
	// What the delivery's own write still owes is untouched by that: the outage on its table
	// outlives the claim write, and when it lifts the delivery is written with nothing reported,
	// since a report belongs to a claim write and this one was made long ago.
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
		// No prompt result follows this turn's end, so the task is still the claim's and the
		// repair still owes both rows; the claim goes idle, then its agent starts a turn of its
		// own, which confirms nothing and whose claim-only write lands.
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

	// The order is what this one holds, so the reports it owes and the report the landing
	// decision makes of its own are of different transitions: a reader of the three can tell
	// which came first. The claim owes a ready and a working under an outage on the claims
	// table; a task queued while the agent is in its turn gives it a pending delivery, written
	// to a table the outage is not on; then the outage moves to that delivery's table, so the
	// repair — which writes the claim and the delivery together where one is pending — is
	// refused at the head of the next decision, while that decision's own claim-only write
	// lands. The write that lands is the repair, so it makes the two owed reports before the
	// report of its own transition. Left to a later repair, the daemon would hear the newest
	// fact first and the two older ones behind it, which is the order nothing lived.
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
		// The task is queued while the agent is in a turn, so nothing is sent and the only write
		// is the delivery's own, which this outage is not on: the claim comes to hold a pending
		// delivery with its claim write still owed, which is what makes the repair a write of
		// both rows.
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

		// The outage moves from the claims table to the deliveries table.
		h.store.fail("PutClaim", nil)
		h.store.fail("PutDelivery", brokenConnection())
		attempted := counted.mark()

		// The agent says it is ready again, which persists the claim alone (reready).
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

	// A report of a generation the claim has left is dropped too: the daemon keys the workflow
	// fact on the claim's generation, so the report names a fact of a run that is over. The
	// process died while the write was owed and the claim relaunched into a new generation, which
	// is the run that is now standing.
	t.Run("a report of a generation the claim has left is dropped", func(t *testing.T) {
		h := newHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		owedAt := h.generation()
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		// The process dies: the claim relaunches into the next generation, and that launch's own
		// write is refused by the same outage, so the mark is still standing when it lands.
		_ = h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
		if now := h.generation(); now == owedAt {
			t.Fatalf("the claim is still at generation %d; the death was to relaunch it into the next", now)
		}
		if h.m.owedWrite == nil {
			t.Fatal("the failed launch write cleared the mark the turn start left")
		}

		h.store.fail("PutClaim", nil)
		h.advance(testProbe) // the relaunch waiting on the probe interval; its decision repairs first

		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady}) {
			t.Fatalf("the daemon was told %v; the owed working named a generation the claim has left", seen)
		}
		if dropped := h.logs.lines("an owed report is dropped", "the claim has left the generation it was owed at"); len(dropped) != 1 {
			t.Fatalf("the dropped report is logged %d times, want once: %v", len(dropped), dropped)
		}
	})

	// The other drop, and with the generation one the only drop there is: a repair whose own write
	// the server judged. The machine never makes such a write again: the decision ends there,
	// making no other claim write, and the machine is built again over the row the store holds, so
	// no write of this claim is coming to put the row where the owed reports say it is, and a
	// report of a state the store never took would tell the daemon more than the store can say. The
	// reports go with the mark, and the line the drop writes is all that is left of them, which is
	// why this row reads it whole rather than counting it.
	t.Run("a repair whose own write the server judged drops the reports it held", func(t *testing.T) {
		h, counted := newCountedHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		// A second decision fails under the same outage and owes a report of its own: the mark
		// is still one, and the reports it holds are two, which is what the count on the drop's
		// line is of. The turn end between them owes no report — idle is no transition the
		// daemon is told — and its write fails with the rest.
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

		// The outage lifts, and what refuses the repair is the server itself: a unique violation is
		// a decision about that very write, which the machine never makes again.
		refusal := &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint", Severity: "ERROR"}
		h.store.fail("PutClaim", refusal)
		attempted := counted.mark()

		// A task queued while the agent is in its turn: the repair runs at the head of that
		// decision and is refused there, and the decision ends with it.
		if err := h.handle(RequestDeliver{Claim: testToken, Task: "the task"}); !errors.Is(err, refusal) {
			t.Fatalf("the deliver whose repair the server refused returned %v, want the refusal", err)
		}

		if h.m.owedWrite != nil {
			t.Fatal("the repair the server refused kept the mark; that write would be made again at every decision for the life of the daemon")
		}
		// Memory is the row the store holds, which the owed turn starts never reached.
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
		if got, ok := line.attr("droppedStops"); !ok || got.Int64() != 0 {
			t.Fatalf("the line reads droppedStops %v (present %v), want 0: the mark held no pause stop", got, ok)
		}
		// The reports went with the mark, and this line is the only record that they did: it
		// says how many of them the write was holding (R6).
		if got, ok := line.attr("droppedReports"); !ok || got.Int64() != 2 {
			t.Fatalf("the line reads droppedReports %v (present %v), want 2: the reports the dropped write held", got, ok)
		}

		// The decision made no other claim write after the refusal: the task's own delivery write
		// is not made, and the deliver's asker asks again.
		if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaim"}) {
			t.Fatalf("the decision asked for %v, want the refused repair alone", asked)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending = %+v, want none: the decision ended at the refused repair", p)
		}

		// Nor does a later write make them true. The store takes claim writes again, the task is
		// delivered again a probe interval on, past the window in which no claim write of the
		// refused claim reaches the store, a turn starts on it and its write lands, and the daemon
		// is told of that turn's working alone, not of the two the drop took.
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

	// The report a repair makes carries the claim of its own decision, not the claim the repair
	// wrote. The two differ whenever the claim decided on while the database was away: here the
	// turn the report is of has ended, so the repair writes an idle claim, and the working the
	// daemon is told is the turn's own.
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

type toldTurnEdge struct {
	start bool
	at    time.Time
}

// String is the edge as a failure names it: which edge, and its moment to the nanosecond.
func (e toldTurnEdge) String() string {
	edge := "end"
	if e.start {
		edge = "start"
	}
	return edge + " at " + e.at.Format(time.RFC3339Nano)
}

// sameEdges reports whether got and want are the same edges in the same order, each at the same
// moment.
func sameEdges(got, want []toldTurnEdge) bool {
	return slices.EqualFunc(got, want, func(a, b toldTurnEdge) bool { return a.start == b.start && a.at.Equal(b.at) })
}

func watchTurnEdges(h *harness) func() []toldTurnEdge {
	var mu sync.Mutex
	var seen []toldTurnEdge
	h.m.OnTurnEdge(func(_ Claim, start bool, at time.Time) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, toldTurnEdge{start: start, at: at})
	})
	return func() []toldTurnEdge {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// A turn edge is told only once a claim write carrying it has landed in the store: an edge whose
// write failed or waited in the writes-wait window stays untold until the repair (or a later claim
// write) lands carrying it, with start told before end; a refused write that rebuilds over the
// store's row tells no refused edge and leaves told edges true of what the store holds.
func TestTurnEdgesAreToldOnlyOnceTheirClaimWriteLands(t *testing.T) {
	t.Run("owed start and end stay untold until repair lands, start before end", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		edges := watchTurnEdges(h)
		h.store.fail("PutClaim", brokenConnection())

		h.advance(time.Second)
		startAt := h.clock.Now()
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("turn start under broken connection answered nil")
		}
		if got := edges(); len(got) != 0 {
			t.Fatalf("edges told after failed start write = %+v, want none", got)
		}

		h.advance(time.Second)
		endAt := h.clock.Now()
		if err := h.handle(StreamTurnEnd{Claim: testToken}); err == nil {
			t.Fatal("turn end under broken connection answered nil")
		}
		if got := edges(); len(got) != 0 {
			t.Fatalf("edges told after failed end write = %+v, want none", got)
		}

		h.store.fail("PutClaim", nil)
		h.observe(runtime.Alive)
		want := []toldTurnEdge{{start: true, at: startAt}, {start: false, at: endAt}}
		if got := edges(); !sameEdges(got, want) {
			t.Fatalf("edges told after repair = %+v, want %+v", got, want)
		}
	})

	t.Run("turn start in writes-wait window is told only when window-end repair lands", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateIdle)
		edges := watchTurnEdges(h)

		s.refuseCalls("PutClaim")
		if err := h.m.EntryGiven(h.ctx, 1); err == nil {
			t.Fatal("EntryGiven under refusal answered nil")
		}
		s.refuseWhere(nil)

		h.advance(time.Second)
		startAt := h.clock.Now()
		if err := h.handle(StreamTurnStart{Claim: testToken}); !errors.Is(err, errWritesWait) {
			t.Fatalf("turn start in writes-wait window answered %v, want errWritesWait", err)
		}
		if got := edges(); len(got) != 0 {
			t.Fatalf("edges told while write waited = %+v, want none", got)
		}

		h.advance(testProbe)
		want := []toldTurnEdge{{start: true, at: startAt}}
		if got := edges(); !sameEdges(got, want) {
			t.Fatalf("edges told after window-end repair = %+v, want %+v", got, want)
		}
	})

	t.Run("refused turn start rebuilds over store row and tells nothing", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateIdle)
		edges := watchTurnEdges(h)

		s.refuseCalls("PutClaim")
		h.advance(time.Second)
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("refused turn start answered nil")
		}
		if got := edges(); len(got) != 0 {
			t.Fatalf("edges told after refused turn start = %+v, want none", got)
		}
		s.refuseWhere(nil)

		h.advance(testProbe + time.Second)
		laterStart := h.clock.Now()
		h.must(StreamTurnStart{Claim: testToken})
		want := []toldTurnEdge{{start: true, at: laterStart}}
		if got := edges(); !sameEdges(got, want) {
			t.Fatalf("edges told after later landing start = %+v, want %+v", got, want)
		}
	})
}

// microStore is a refusingStore that keeps a turn's times to the microsecond, as the store's
// timestamptz columns keep claims.last_turn_start and last_turn_end: the claim PutClaim stores and
// the row ReadClaim answers carry them truncated (toMicroseconds).
type microStore struct{ *refusingStore }

func toMicroseconds(c Claim) Claim {
	c.LastTurnStart, c.LastTurnEnd = c.LastTurnStart.Truncate(time.Microsecond), c.LastTurnEnd.Truncate(time.Microsecond)
	return c
}

func (s microStore) PutClaim(ctx context.Context, c Claim) error {
	return s.refusingStore.PutClaim(ctx, toMicroseconds(c))
}

func (s microStore) ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error) {
	c, found, err := s.refusingStore.ReadClaim(ctx, token)
	return toMicroseconds(c), found, err
}

// lostClaimAnswerStore is a microStore whose PutClaim, while lose is set, stores the claim and
// then answers lose: a claim write whose commit landed although its call returned an error, so the
// machine records nothing of it landing (claimLanded).
type lostClaimAnswerStore struct {
	microStore
	mu   sync.Mutex
	lose error
}

func (s *lostClaimAnswerStore) loseAnswers(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lose = err
}

func (s *lostClaimAnswerStore) PutClaim(ctx context.Context, c Claim) error {
	if err := s.microStore.PutClaim(ctx, c); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lose
}

// A turn's edges are kept and told at the store's precision, the microsecond (claimLanded,
// Machine.OnTurnEdge), while the clock stamps them with nanoseconds, and a refused claim write
// takes back no edge the row holds that no decision told (rebuild). The start a repair lands, in a
// decision whose own write the store then refuses, is told once, as the store holds it, at that
// decision's end; so is a start whose write landed although its call failed, at the end of a later
// decision whose write the store refuses; and an edge told once is not told again when a later
// rebuild reads its row back.
func TestATurnEdgeIsToldOnceAtTheStoresPrecisionAcrossARefusedWrite(t *testing.T) {
	t.Parallel()
	// nanos moves the clock to a moment whose nanoseconds the store does not keep.
	const nanos = time.Second + 123*time.Nanosecond
	microHarness := func(t *testing.T) (*harness, *refusingStore) {
		t.Helper()
		return refusingHarness(t, queuedClaim(), func(h *harness) { h.deps.Store = microStore{h.deps.Store.(*refusingStore)} })
	}
	wantEdges := func(t *testing.T, when string, got, want []toldTurnEdge) {
		t.Helper()
		if !sameEdges(got, want) {
			t.Errorf("%s the edges told are %v, want %v", when, got, want)
		}
	}
	// rowStart is the turn start the store holds, which must be the clock's moment to the
	// microsecond and not the clock's moment itself.
	rowStart := func(t *testing.T, h *harness, started time.Time) time.Time {
		t.Helper()
		row := h.store.load(h.token)
		if row.State != StateWorking || !row.LastTurnStart.Equal(started.Truncate(time.Microsecond)) || row.LastTurnStart.Equal(started) {
			t.Fatalf("the store holds the claim %s with its turn started %s, want working from %s, the start %s to the microsecond",
				row.State, row.LastTurnStart, started.Truncate(time.Microsecond), started)
		}
		return row.LastTurnStart
	}

	t.Run("a start a repair lands is told although the decision's own write is then refused", func(t *testing.T) {
		t.Parallel()
		h, s := microHarness(t)
		h.reach(StateReady)
		edges := watchTurnEdges(h)
		h.store.fail("PutClaim", brokenConnection())
		h.advance(nanos)
		started := h.clock.Now()
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed answered nil")
		}
		wantEdges(t, "after the start whose write failed,", edges(), nil)

		// The turn end's decision repairs first, which lands the owed start, and then its own write,
		// the idle claim, is refused: the decision ends by building the machine over the row.
		h.store.fail("PutClaim", nil)
		s.refuseWhere(func(method string, c Claim) bool { return method == "PutClaim" && c.State == StateIdle })
		if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, s.err) {
			t.Fatalf("the turn end answered %v, want the store's refusal of its write", err)
		}
		want := []toldTurnEdge{{start: true, at: rowStart(t, h, started)}}
		wantEdges(t, "after the repair landed the start and the end's write was refused,", edges(), want)

		// Past the window the refusal opened, an end that lands is told alone.
		s.refuseWhere(nil)
		h.advance(testProbe + nanos)
		ended := h.clock.Now()
		h.must(StreamTurnEnd{Claim: testToken})
		want = append(want, toldTurnEdge{start: false, at: ended.Truncate(time.Microsecond)})
		wantEdges(t, "after the end landed,", edges(), want)
	})

	t.Run("a start whose write landed although its call failed is told once a refused write rebuilds over its row", func(t *testing.T) {
		t.Parallel()
		var lost *lostClaimAnswerStore
		h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
			lost = &lostClaimAnswerStore{microStore: microStore{h.deps.Store.(*refusingStore)}}
			h.deps.Store = lost
		})
		h.reach(StateReady)
		edges := watchTurnEdges(h)

		// The start's write lands in the store and its call answers a broken connection, so the
		// machine owes the write and records nothing of the row it put there.
		lost.loseAnswers(brokenConnection())
		h.advance(nanos)
		started := h.clock.Now()
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write answered a broken connection answered nil")
		}
		at := rowStart(t, h, started)
		wantEdges(t, "after the start whose write landed and answered a broken connection,", edges(), nil)

		// The turn end's decision repairs first, and the store refuses that write: the decision
		// ends by building the machine over the row, whose start is neither the one the machine
		// last recorded landing nor the one it last told.
		lost.loseAnswers(nil)
		s.refuseCalls("PutClaim")
		if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, s.err) {
			t.Fatalf("the turn end answered %v, want the store's refusal of its repair", err)
		}
		want := []toldTurnEdge{{start: true, at: at}}
		wantEdges(t, "after the repair was refused and the machine rebuilt over the row,", edges(), want)

		// Past the window the refusal opened, an end that lands is told alone.
		s.refuseWhere(nil)
		h.advance(testProbe + nanos)
		ended := h.clock.Now()
		h.must(StreamTurnEnd{Claim: testToken})
		want = append(want, toldTurnEdge{start: false, at: ended.Truncate(time.Microsecond)})
		wantEdges(t, "after the end landed,", edges(), want)
	})

	t.Run("an edge told once is not told again when a rebuild reads its row back", func(t *testing.T) {
		t.Parallel()
		h, s := microHarness(t)
		h.reach(StateReady)
		edges := watchTurnEdges(h)
		h.advance(nanos)
		started := h.clock.Now()
		h.must(StreamTurnStart{Claim: testToken})
		want := []toldTurnEdge{{start: true, at: rowStart(t, h, started)}}
		wantEdges(t, "after the start landed,", edges(), want)

		s.refuseCalls("PutClaim")
		if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, s.err) {
			t.Fatalf("the turn end answered %v, want the store's refusal of its write", err)
		}
		wantEdges(t, "after the end's write was refused and the machine rebuilt over the row,", edges(), want)
	})
}
