package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// claimChanges keeps every change of the claim its machine told (Deps.ClaimChanged), with what
// the callback read of the machine at the moment it was told: whether a decision was in flight
// (Machine.Deciding) and whether Machine.Claim, which waits for the machine's lock, answered.
type claimChanges struct {
	mu    sync.Mutex
	told  []toldChange
	since int
}

// toldChange is one call of Deps.ClaimChanged: the view the decision replaced, the view it
// published, and what the callback could read of the machine then.
type toldChange struct {
	before, after ClaimView
	deciding      Event
	read          bool
	readState     ClaimState
}

// tell is the callback: it reads the machine's claim under its lock, bounded, so a call made
// inside the decision is recorded as one that could not read it rather than hanging the test.
func (c *claimChanges) tell(m func() *Machine) func(before, after ClaimView) {
	return func(before, after ClaimView) {
		machine := m()
		change := toldChange{before: before, after: after, deciding: machine.Deciding()}
		read := make(chan Claim, 1)
		go func() { read <- machine.Claim() }()
		select {
		case claimed := <-read:
			change.read, change.readState = true, claimed.State
		case <-time.After(5 * time.Second):
		}
		c.mu.Lock()
		c.told = append(c.told, change)
		c.mu.Unlock()
	}
}

// step is every change told since the last step.
func (c *claimChanges) step() []toldChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	told := append([]toldChange(nil), c.told[c.since:]...)
	c.since = len(c.told)
	return told
}

// A claim's machine tells the daemon each change of the claim that a row waiting for that claim
// waits on: its state, its launch
// (Generation), its ready (the count of its readies, Readies, which a ready the agent sends again
// moves too, its state and its LastReady left as they were), its turn start (LastTurnStart), its
// pending delivery (the delivery itself, or its confirmation), the end of a send in flight, and a
// caller refused the machine's lock while a decision held it (PublishUpdateAsk's ErrMachineBusy).
// It tells each after the decision that made it, with the lock released, so the callback reads
// the machine's claim without waiting on anything; and it tells nothing for a decision that
// changed none of them, a turn's tool step. A ready writes one Info line, `supervise: ready`,
// naming the claim and its generation, which a reader of the daemon's log counts the claim's
// readies by.
func TestClaimChangedIsToldAfterEachDecision(t *testing.T) {
	h := newBareHarness(t)
	changes := &claimChanges{}
	h.deps.ClaimChanged = changes.tell(func() *Machine { return h.m })
	c := queuedClaim()
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)

	// told fails the test unless the step told at least one change, every one of them after its
	// decision, and one of them is a change want names.
	told := func(what string, want func(before, after ClaimView) bool) {
		t.Helper()
		step := changes.step()
		if len(step) == 0 {
			t.Fatalf("%s: told nothing, want the change told", what)
		}
		found := false
		for _, change := range step {
			if change.deciding != nil || !change.read {
				t.Fatalf("%s: told inside the decision (deciding %T, claim read %t), want it told once the decision ended",
					what, change.deciding, change.read)
			}
			if change.readState != change.after.State {
				t.Fatalf("%s: told a view in state %s while the machine holds %s, want the view the decision published",
					what, change.after.State, change.readState)
			}
			found = found || want(change.before, change.after)
		}
		if !found {
			t.Fatalf("%s: told %d changes, none of them this one", what, len(step))
		}
	}

	h.launch()
	told("the launch", func(before, after ClaimView) bool {
		return before.Generation == 0 && after.Generation == 1 && after.State == StateLaunching
	})
	h.connect()
	told("the shim's hello", func(before, after ClaimView) bool {
		return before.State == StateLaunching && after.State == StateShimConnected
	})
	h.register()
	told("the registration", func(before, after ClaimView) bool { return after.State == StateRegistered })

	h.advance(time.Second)
	h.ready()
	told("the ready", func(before, after ClaimView) bool {
		return after.State == StateReady && !after.LastReady.Equal(before.LastReady) && after.LastReady.Equal(h.clock.Now()) &&
			after.Readies == before.Readies+1
	})
	readies := h.records.of("supervise: ready")
	if len(readies) != 1 || readies[0].level != slog.LevelInfo {
		t.Fatalf("the ready wrote %d supervise: ready lines (%+v), want one at Info", len(readies), readies)
	}
	if token, ok := readies[0].attr("claim"); !ok || token.String() != string(h.token) {
		t.Fatalf("the ready line names claim %v, want %s", token, h.token)
	}
	if generation, ok := readies[0].attr("generation"); !ok || generation.Uint64() != 1 {
		t.Fatalf("the ready line names generation %v, want 1", generation)
	}

	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	step := changes.step()
	pendingQueued, sendEnded := false, false
	for _, change := range step {
		pendingQueued = pendingQueued || (change.before.Pending == nil && change.after.Pending != nil)
		sendEnded = sendEnded || (change.before.SendInFlight && !change.after.SendInFlight)
	}
	if !pendingQueued || !sendEnded {
		t.Fatalf("the delivery told %d changes, the task queued %t and its send ended %t; want both told", len(step), pendingQueued, sendEnded)
	}

	h.advance(time.Second)
	h.must(StreamTurnStart{Claim: h.token})
	told("the turn's start", func(before, after ClaimView) bool {
		return after.State == StateWorking && after.LastTurnStart.Equal(h.clock.Now()) &&
			before.Pending != nil && after.Pending != nil && before.Pending.ConfirmedAt.IsZero() && !after.Pending.ConfirmedAt.IsZero()
	})

	h.advance(time.Second)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	h.stepped("bash", "toolu_turn1_0", "", true)
	if step := changes.step(); len(step) != 0 {
		t.Fatalf("the turn's tool steps told %d changes (%+v), want none: they change nothing a waiting row waits on", len(step), step)
	}

	h.must(StreamTurnEnd{Claim: h.token})
	told("the turn's end", func(before, after ClaimView) bool { return before.State == StateWorking && after.State == StateIdle })

	// The agent sends its ready again, as its session does when it takes its Envoy role back:
	// the idle claim stays idle and its ready keeps its date, and the count of its readies moves.
	h.advance(time.Second)
	h.ready()
	told("the ready sent again", func(before, after ClaimView) bool {
		return before.State == StateIdle && after.State == StateIdle && after.LastReady.Equal(before.LastReady) &&
			after.Readies == before.Readies+1
	})

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	told("the operator's suspension", func(before, after ClaimView) bool { return after.State == StateSuspended && after.RuleHolds() })
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	told("the operator's resume", func(before, after ClaimView) bool {
		return before.RuleHolds() && !after.RuleHolds() && after.Generation == 2
	})

	// A section that holds the lock and changes nothing of the claim, which refuses the update
	// ask's try of the lock: its end tells that refusal, and only that.
	h.m.mu.Lock()
	_, err := h.m.PublishUpdateAsk(context.Background(), PodRound("pod-1"), func(context.Context) (bool, error) {
		t.Error("the ask over a held lock published")
		return false, nil
	})
	h.m.unlock()
	if !errors.Is(err, ErrMachineBusy) {
		t.Fatalf("the ask over a held lock = %v, want ErrMachineBusy", err)
	}
	told("the refused lock", func(before, after ClaimView) bool {
		return before.State == after.State && before.Generation == after.Generation
	})
	h.m.mu.Lock()
	h.m.unlock()
	if step := changes.step(); len(step) != 0 {
		t.Fatalf("a second section that changed nothing told %d changes, want none: the refusal was told once", len(step))
	}
}

// claimChanged names, on its own, each change of the claim a row waiting for that claim waits on
// (Deps.ClaimChanged): with the state the same on both sides, a launch (Generation), a ready
// (Readies, as a ready the agent sends again moves it alone), a turn's start alone
// (LastTurnStart, as busyTurnBegun moves it), a pending delivery queued, retired or replaced, its
// confirmation given or taken back, the end of a send in flight, the end of a suspension that
// holds, and the end of a launch's wait for its spec's reads; and it names none of a send that
// begins, a hold that begins, a spec-read wait that begins, or a turn's tool step, which writes
// nothing of the view.
func TestClaimChangedNamesEachChangeOnItsOwn(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	confirmed := &Delivery{ID: "outbox:1", ConfirmedAt: at}
	unconfirmed := &Delivery{ID: "outbox:1"}
	working := func(change func(*ClaimView)) ClaimView {
		v := ClaimView{Claim: Claim{State: StateWorking, Generation: 1, LastReady: at.Add(-time.Minute), LastTurnStart: at,
			Pending: confirmed}}
		if change != nil {
			change(&v)
		}
		return v
	}
	held := func(v *ClaimView) { v.SuspensionHeld, v.SuspensionHeldBy = true, SuspendedByOperator }
	specReads := func(v *ClaimView) { v.LaunchWaitsForReads = true }
	for _, tc := range []struct {
		name          string
		before, after ClaimView
		want          bool
	}{
		{"a launch", working(nil), working(func(v *ClaimView) { v.Generation = 2 }), true},
		{"a ready", working(nil), working(func(v *ClaimView) { v.Readies = 1 }), true},
		{"a turn's start alone", working(nil), working(func(v *ClaimView) { v.LastTurnStart = at.Add(time.Second) }), true},
		{"a delivery queued", working(func(v *ClaimView) { v.Pending = nil }), working(nil), true},
		{"a delivery retired", working(nil), working(func(v *ClaimView) { v.Pending = nil }), true},
		{"a delivery replaced", working(nil), working(func(v *ClaimView) { v.Pending = &Delivery{ID: "outbox:2"} }), true},
		{"a delivery confirmed", working(func(v *ClaimView) { v.Pending = unconfirmed }), working(nil), true},
		{"a confirmation taken back", working(nil), working(func(v *ClaimView) { v.Pending = unconfirmed }), true},
		{"a send that ends", working(func(v *ClaimView) { v.SendInFlight = true }), working(nil), true},
		{"a hold that ends", working(held), working(nil), true},
		{"a spec-read wait that ends", working(specReads), working(nil), true},
		{"a send that begins", working(nil), working(func(v *ClaimView) { v.SendInFlight = true }), false},
		{"a hold that begins", working(nil), working(held), false},
		{"a spec-read wait that begins", working(nil), working(specReads), false},
		{"a turn's tool step", working(nil), working(nil), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.before.State != tc.after.State {
				t.Fatalf("the row changes the state, %s to %s, want it the same on both sides", tc.before.State, tc.after.State)
			}
			if got := claimChanged(tc.before, tc.after); got != tc.want {
				t.Fatalf("claimChanged = %t, want %t", got, tc.want)
			}
		})
	}
}

// refusingChanges is a refusing harness over a queued claim (refusingHarness) whose machine tells
// each change of its claim to the claimChanges it returns.
func refusingChanges(t *testing.T) (*harness, *refusingStore, *claimChanges) {
	t.Helper()
	changes := &claimChanges{}
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.ClaimChanged = changes.tell(func() *Machine { return h.m })
	})
	return h, s, changes
}

// describe is each change in told in a line of what a waiting row reads of it, for a failure.
func describe(told []toldChange) []string {
	lines := make([]string, 0, len(told))
	view := func(v ClaimView) string {
		pending := "none"
		if v.Pending != nil {
			pending = v.Pending.ID
			if !v.Pending.ConfirmedAt.IsZero() {
				pending += " confirmed"
			}
		}
		return fmt.Sprintf("%s gen %d readies %d pending %s sending %t", v.State, v.Generation, v.Readies, pending, v.SendInFlight)
	}
	for _, change := range told {
		lines = append(lines, view(change.before)+" -> "+view(change.after))
	}
	return lines
}

// readiesTold is every move of the count of readies the changes told, each as the count it moved
// to; it fails the test where a change told a count that fell.
func readiesTold(t *testing.T, told []toldChange) []uint64 {
	t.Helper()
	var moves []uint64
	for _, change := range told {
		if change.after.Readies < change.before.Readies {
			t.Fatalf("a change told the count of readies falling from %d to %d", change.before.Readies, change.after.Readies)
		}
		if change.after.Readies != change.before.Readies {
			moves = append(moves, change.after.Readies)
		}
	}
	return moves
}

// readyRefusedAtItsSecondWrite brings the claim to its relaunch's registration, its first ready
// counted, through a process that died while the claim was idle, and posts the relaunch's ready
// with the decision's second claim write refused: its first, the ready's own write, lands and is
// counted, and the next, the delivery of the daemon's own that tells the agent what the relaunch
// ended (queueRelaunch), is refused in the same decision.
func readyRefusedAtItsSecondWrite(t *testing.T, h *harness, s *refusingStore, changes *claimChanges) {
	t.Helper()
	h.reach(StateIdle)
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	h.wantState(StateRegistered)
	if got := h.m.View().Readies; got != 1 {
		t.Fatalf("the view counts %d readies before the relaunch's ready, want the first launch's 1", got)
	}
	changes.step()
	mark, n := s.mark(), 0
	s.refuseWhere(func(string, Claim) bool { n++; return n == 2 })
	if err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); !errors.Is(err, s.err) {
		t.Fatalf("the ready returned %v (writes %v), want the store's refusal", err, s.since(mark))
	}
	s.refuseWhere(nil)
	if asked := s.since(mark); len(asked) != 2 || asked[0] != "PutClaim" || asked[1] != "PutDelivery"+refusedCall {
		t.Fatalf("the ready asked for the claim writes %v; want its own PutClaim landed and the relaunch's PutDelivery refused, or this proves nothing", asked)
	}
	if stored := h.store.load(h.token); stored.State != StateReady {
		t.Fatalf("the row holds %s after the ready's own write landed, want %s", stored.State, StateReady)
	}
}

// A claim write the store refused builds the machine again over the claim's row (rebuild), and
// the rebuild keeps what the claim's changes are read against: the count of the claim's readies,
// which never falls (Machine.readies), the view the last decision ended on (Machine.told), and a
// caller refused the machine's lock meanwhile (Machine.busyRefused). So each change the store took
// is told once, at the end of the decision in which the read of the row lands, and a refused lock
// is told at the end of the decision that held it.
//
// A machine that rebuilt any of the three as a daemon start does would fail here: a count set
// back to 0 is a fall (and a ready to the daemon's hook, which compares the counts), a told view
// set to the rebuilt one tells nothing of what the store took before the refusal, and a refusal
// mark cleared tells nothing of the refused lock.
func TestARefusedWriteKeepsWhatTheClaimsChangesAreReadAgainst(t *testing.T) {
	t.Run("a read that lands tells the change the store took once, at the refused decision's end", func(t *testing.T) {
		h, s, changes := refusingChanges(t)
		readyRefusedAtItsSecondWrite(t, h, s, changes)
		told := changes.step()
		// The refused decision's own change comes first; any after it is a later decision's.
		if len(told) == 0 {
			t.Fatal("the refused decision told nothing, want the change the store took: registered to ready")
		}
		if before, after := told[0].before, told[0].after; before.State != StateRegistered || after.State != StateReady {
			t.Fatalf("the refused decision told %q first, want registered to ready, the row the store took", describe(told))
		}
		if changed := readiesTold(t, told[:1]); !slices.Equal(changed, []uint64{2}) {
			t.Fatalf("the refused decision told %q first, want the count of readies moving to 2 there", describe(told))
		}
		if moves := readiesTold(t, told); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the count of readies was told moving to %v, want once, to 2", moves)
		}
		if got := h.m.View().Readies; got != 2 {
			t.Fatalf("the view counts %d readies after the rebuild, want the 2 the store took", got)
		}
	})

	t.Run("a read that fails and lands later tells the rest of the change at the end of the decision it lands in", func(t *testing.T) {
		h, s, changes := refusingChanges(t)
		h.store.fail("ReadClaim", brokenConnection())
		readyRefusedAtItsSecondWrite(t, h, s, changes)
		// The refused decision tells what it published at its write that landed, and no move of
		// the count, which it publishes nothing more of while the read is owed.
		refused := changes.step()
		if moves := readiesTold(t, refused); len(moves) != 0 {
			t.Fatalf("the refused decision whose read failed told the count of readies moving to %v, want no move: it publishes nothing more", moves)
		}
		h.store.fail("ReadClaim", nil)
		h.advance(testProbe)
		if lines := h.records.of(RereadLine); len(lines) != 1 {
			t.Fatalf("the read of the row was logged %d times, want once, at the probe interval", len(lines))
		}
		landed := changes.step()
		if moves := readiesTold(t, landed); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the decision in which the read landed told the count of readies moving to %v, want once, to 2", moves)
		}
		told := append(refused, landed...)
		states := 0
		for _, change := range told {
			if change.before.State == StateRegistered && change.after.State == StateReady {
				states++
			}
		}
		if states != 1 {
			t.Fatalf("the change registered to ready was told %d times in %q, want once", states, describe(told))
		}
		if got := h.m.View().Readies; got != 2 {
			t.Fatalf("the view counts %d readies once the read landed, want the 2 the store took", got)
		}
	})

	t.Run("a lock refused while the refused decision held it is told at that decision's end", func(t *testing.T) {
		h, s, changes := refusingChanges(t)
		h.reach(StateReady)
		changes.step()
		var askErr error
		s.refuseWhere(func(method string, _ Claim) bool {
			if method != "PutClaim" {
				return false
			}
			_, askErr = h.m.PublishUpdateAsk(context.Background(), PodRound("pod-1"), func(context.Context) (bool, error) {
				t.Error("the ask over the refused decision's lock published")
				return false, nil
			})
			return true
		})
		if err := h.handle(StreamTurnStart{Claim: h.token}); !errors.Is(err, s.err) {
			t.Fatalf("the turn start returned %v, want the store's refusal", err)
		}
		s.refuseWhere(nil)
		if !errors.Is(askErr, ErrMachineBusy) {
			t.Fatalf("the ask inside the refused decision answered %v, want ErrMachineBusy", askErr)
		}
		told := changes.step()
		if len(told) != 1 {
			t.Fatalf("the refused decision told %d changes %q, want one: the refused lock", len(told), describe(told))
		}
		if before, after := told[0].before, told[0].after; before.State != StateReady || after.State != StateReady || after.Readies != before.Readies {
			t.Fatalf("the refused decision told %s to %s with %d to %d readies, want the claim as it was: the store took nothing",
				before.State, after.State, before.Readies, after.Readies)
		}
	})
}

// A ready whose write the store refused, which the agent's plugin asks again inside the window that
// holds the claim's writes after the refusal (writesWait), is counted once, by the write at the
// window's end that lands it (TimerWindowEnd, makeOwedReports): that decision tells the count's one
// move, in a state that says the claim is ready, so the daemon makes due at once every row that
// waits for the claim's ready (internal/daemon's claimChanged),
// and the ready is logged once.
func TestAReadyRetriedInsideTheWindowIsCountedOnceByTheWriteAtItsEnd(t *testing.T) {
	h, s, changes := refusingChanges(t)
	h.reach(StateRegistered)
	changes.step()
	s.refuseCalls("PutClaim")
	if err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); !errors.Is(err, s.err) {
		t.Fatalf("the ready returned %v, want the store's refusal", err)
	}
	s.refuseWhere(nil)
	mark := s.mark()
	// The plugin makes three attempts in all, a second apart: the refused one, then two retries,
	// each inside the window.
	for range 2 {
		h.advance(time.Second)
		if err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); !errors.Is(err, errWritesWait) {
			t.Fatalf("a retry of the ready inside the window returned %v, want the window's wait", err)
		}
	}
	if asked := s.since(mark); len(asked) != 0 {
		t.Fatalf("the retries inside the window asked for the claim writes %v, want none", asked)
	}
	if stored := h.store.load(h.token); stored.State != StateRegistered {
		t.Fatalf("the row holds %s inside the window, want %s", stored.State, StateRegistered)
	}
	inside := changes.step()
	if moves := readiesTold(t, inside); len(moves) != 0 {
		t.Fatalf("the window told the count of readies moving to %v before any ready reached the store, want no move", moves)
	}

	h.advance(testProbe)
	if stored := h.store.load(h.token); stored.State != StateReady {
		t.Fatalf("the row holds %s after the window's end, want %s: the window's end writes what is owed", stored.State, StateReady)
	}
	atEnd := changes.step()
	if moves := readiesTold(t, atEnd); !slices.Equal(moves, []uint64{1}) {
		t.Fatalf("the window's end told the count of readies moving to %v, want once, to 1", moves)
	}
	for _, change := range atEnd {
		if change.after.Readies != change.before.Readies && !SaidReady(change.after.State) {
			t.Fatalf("the count moved in state %s, which says no ready: the daemon makes no row that waits for the ready due", change.after.State)
		}
	}
	if got := h.m.View().Readies; got != 1 {
		t.Fatalf("the view counts %d readies, want 1", got)
	}
	if lines := h.records.of(readyLine); len(lines) != 1 {
		t.Fatalf("the ready was logged %d times, want once, at the write that landed it", len(lines))
	}
}

// readyAgain is the agent's ready posted again at the claim's launch, as its plugin's retry or a
// ready its session sends when it takes its Envoy role back; it returns the ready route's answer.
func readyAgain(h *harness) error {
	return h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
}

// A ready and the agent's plugin's retries of it are one chain, which counts once, at the first of
// its writes that lands, whichever decision lands it (countReady); readyArrived decides which
// ready is a retry. Each case holds the count's moves the claim's changes told, which make due the
// rows that wait for the claim's ready, and the ready lines.
func TestAReadyRetryCountsNothingOnceItsReadyHasLanded(t *testing.T) {
	// owedReady posts the claim's first ready with its write failing for a passing fault, so the
	// write is owed and the route answers a failure, then lets the store take writes again.
	owedReady := func(t *testing.T, h *harness) {
		t.Helper()
		h.reach(StateRegistered)
		h.store.fail("PutClaim", brokenConnection())
		if err := readyAgain(h); err == nil {
			t.Fatal("the ready whose write failed was answered with a success, want a failure for the plugin to retry")
		}
		h.store.fail("PutClaim", nil)
		if stored := h.store.load(h.token); stored.State != StateRegistered {
			t.Fatalf("the row holds %s after the ready's failed write, want %s", stored.State, StateRegistered)
		}
	}

	t.Run("an owed ready that its retry's decision lands is counted once", func(t *testing.T) {
		h, _, changes := refusingChanges(t)
		owedReady(t, h)
		if err := readyAgain(h); err != nil {
			t.Fatalf("the plugin's retry was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{1}) {
			t.Fatalf("the count of readies was told moving to %v, want once, to 1: the repair at the retry's head and the retry's own write land one ready", moves)
		}
		if lines := h.records.of(readyLine); len(lines) != 1 {
			t.Fatalf("the ready was logged %d times, want once", len(lines))
		}
	})

	t.Run("an owed ready that a later decision lands counts nothing more when its retry lands, and a ready sent after it counts", func(t *testing.T) {
		h, _, changes := refusingChanges(t)
		owedReady(t, h)
		h.observe(runtime.Alive)
		if stored := h.store.load(h.token); stored.State != StateReady {
			t.Fatalf("the row holds %s after the probe's decision, want %s: its repair lands the owed write", stored.State, StateReady)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{1}) {
			t.Fatalf("the probe's decision told the count of readies moving to %v, want once, to 1", moves)
		}
		if err := readyAgain(h); err != nil {
			t.Fatalf("the plugin's retry was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); len(moves) != 0 {
			t.Fatalf("the retry of the ready that landed told the count of readies moving to %v, want no move", moves)
		}
		if lines := h.records.of(readyLine); len(lines) != 1 {
			t.Fatalf("the ready and its retry were logged %d times, want once", len(lines))
		}
		// The session takes its Envoy role back and sends its ready again: a new ready.
		if err := readyAgain(h); err != nil {
			t.Fatalf("the ready sent again was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the ready sent again told the count of readies moving to %v, want once, to 2", moves)
		}
		if lines := h.records.of(readyLine); len(lines) != 2 {
			t.Fatalf("the readies were logged %d times, want twice: the first and the one sent again", len(lines))
		}
	})

	t.Run("a ready counted at its own write, whose next write was refused, counts nothing when its retry inside the window lands", func(t *testing.T) {
		h, s, changes := refusingChanges(t)
		readyRefusedAtItsSecondWrite(t, h, s, changes)
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the relaunch's ready told the count of readies moving to %v, want once, to 2", moves)
		}
		h.advance(time.Second)
		if err := readyAgain(h); !errors.Is(err, errWritesWait) {
			t.Fatalf("the plugin's retry inside the window was answered %v, want the window's wait", err)
		}
		h.advance(testProbe)
		if lines := h.records.of(repairedWriteLine); len(lines) == 0 {
			t.Fatal("the window's end made no owed write, so this proves nothing")
		}
		if moves := readiesTold(t, changes.step()); len(moves) != 0 {
			t.Fatalf("the retry and the window's end told the count of readies moving to %v, want no move", moves)
		}
		if got := h.m.View().Readies; got != 2 {
			t.Fatalf("the view counts %d readies, want 2: the first launch's and the relaunch's", got)
		}
		if lines := h.records.of(readyLine); len(lines) != 2 {
			t.Fatalf("the readies were logged %d times, want twice: the first launch's and the relaunch's", len(lines))
		}
	})

	t.Run("a ready the plugin gave up on counts once when its write lands, and the next ready counts once the plugin's attempts are spent", func(t *testing.T) {
		h, _, changes := refusingChanges(t)
		h.reach(StateRegistered)
		h.store.fail("PutClaim", brokenConnection())
		// The plugin's three attempts, a second apart, each answered with a failure.
		for attempt := range 3 {
			if attempt > 0 {
				h.advance(time.Second)
			}
			if err := readyAgain(h); err == nil {
				t.Fatalf("attempt %d of the ready whose write fails was answered with a success", attempt+1)
			}
		}
		h.store.fail("PutClaim", nil)
		h.observe(runtime.Alive)
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{1}) {
			t.Fatalf("the probe that landed the given-up ready told the count of readies moving to %v, want once, to 1", moves)
		}
		// Inside the bound, a fourth ready is no retry of the plugin's, which has spent its
		// attempts: it counts.
		h.advance(time.Second)
		if err := readyAgain(h); err != nil {
			t.Fatalf("the ready sent after the plugin gave up was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the ready sent after the plugin gave up told the count of readies moving to %v, want once, to 2", moves)
		}
		if lines := h.records.of(readyLine); len(lines) != 2 {
			t.Fatalf("the readies were logged %d times, want twice", len(lines))
		}
	})

	t.Run("a ready past the bound of a failed ready that landed counts", func(t *testing.T) {
		h, _, changes := refusingChanges(t)
		owedReady(t, h)
		h.observe(runtime.Alive)
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{1}) {
			t.Fatalf("the probe's decision told the count of readies moving to %v, want once, to 1", moves)
		}
		h.advance(readyRetryBound + time.Second)
		if err := readyAgain(h); err != nil {
			t.Fatalf("the ready past the bound was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the ready past the bound told the count of readies moving to %v, want once, to 2: the plugin waits no longer than the bound", moves)
		}
	})

	t.Run("a new launch's ready inside the last launch's retry bound starts a chain of its own", func(t *testing.T) {
		h, s, changes := refusingChanges(t)
		readyRefusedAtItsSecondWrite(t, h, s, changes)
		h.advance(time.Second)
		if err := readyAgain(h); !errors.Is(err, errWritesWait) {
			t.Fatalf("the plugin's retry inside the window was answered %v, want the window's wait", err)
		}
		failed := chainFailedAt(h)
		h.advance(testProbe)
		changes.step()
		// The process dies inside the retry bound, and the relaunch's agent says it is ready.
		h.observe(runtime.Gone)
		h.wantState(StateLaunching)
		h.connect()
		h.register()
		if !h.clock.Now().Before(failed.Add(readyRetryBound)) {
			t.Fatalf("the new launch's ready comes %s after the last failed answer, past the bound, so this proves nothing", h.clock.Now().Sub(failed))
		}
		if err := readyAgain(h); err != nil {
			t.Fatalf("the new launch's ready was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{3}) {
			t.Fatalf("the new launch's ready told the count of readies moving to %v, want once, to 3: a chain is of one launch", moves)
		}
	})

	t.Run("a ready counted at its own write whose settle write is refused counts nothing when its retries land", func(t *testing.T) {
		h, s, changes := refusingChanges(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
		h.store.fail("PutDelivery", brokenConnection())
		h.advance(2 * testRPC)
		h.store.fail("PutDelivery", nil)
		h.m.mu.Lock()
		unsaved, pending := h.m.unsaved, h.m.pendingWriteMethod()
		h.m.mu.Unlock()
		if !unsaved {
			t.Fatal("control: the take-back left the delivery saved, so no settle writes it: this proves nothing")
		}
		changes.step()
		// The session sends its ready again. The pending delivery's write fails for a passing
		// fault at the settle before the row, and is refused at the settle after it, once the
		// ready's own write has landed.
		mark, writes := s.mark(), 0
		s.refuseWhere(func(method string, _ Claim) bool {
			if method != pending {
				return false
			}
			writes++
			if writes == 1 {
				s.err = brokenConnection()
			} else {
				s.err = checkRefusal()
			}
			return true
		})
		err := readyAgain(h)
		s.refuseWhere(nil)
		asked := s.since(mark)
		if !errors.Is(err, s.err) || len(asked) < 3 || asked[len(asked)-1] != pending+refusedCall {
			t.Fatalf("the ready returned %v and asked for the claim writes %v; want its own write landed between the two settles and the second settle's write refused, or this proves nothing", err, asked)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the ready told the count of readies moving to %v, want once, to 2", moves)
		}
		// The plugin's two retries: one inside the window, and one after its end, both within the
		// bound of the answer before each, the second's own write landing.
		h.advance(time.Second)
		if err := readyAgain(h); !errors.Is(err, errWritesWait) {
			t.Fatalf("the first retry was answered %v, want the window's wait", err)
		}
		h.advance(testProbe)
		if err := readyAgain(h); err != nil {
			t.Fatalf("the second retry was answered %v, want a success: its own write lands", err)
		}
		if moves := readiesTold(t, changes.step()); len(moves) != 0 {
			t.Fatalf("the retries of the ready that landed told the count of readies moving to %v, want no move: the route answered the ready a failure", moves)
		}
	})

	t.Run("a retry the route accepted inside the bound counts nothing however late it reaches the machine", func(t *testing.T) {
		h, _, changes := refusingChanges(t)
		owedReady(t, h)
		failed := chainFailedAt(h)
		h.observe(runtime.Alive)
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{1}) {
			t.Fatalf("the probe's decision told the count of readies moving to %v, want once, to 1", moves)
		}
		// The plugin waited its longest wait, 30 s, and the retry took 9 s more to reach the route,
		// which accepted it 39 s after the failed answer; the route's own work then held it until
		// a minute past that answer before it reached the machine.
		h.advance(time.Minute)
		retry := RequestReady{Claim: h.token, Generation: h.generation(), Session: session, Arrived: failed.Add(39 * time.Second)}
		if err := h.handle(retry); err != nil {
			t.Fatalf("the retry was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); len(moves) != 0 {
			t.Fatalf("the retry the route accepted inside the bound told the count of readies moving to %v, want no move", moves)
		}
	})

	t.Run("a ready the route accepted before its chain's failed answer starts a chain of its own", func(t *testing.T) {
		h, _, changes := refusingChanges(t)
		owedReady(t, h)
		failed := chainFailedAt(h)
		if failed.IsZero() {
			t.Fatal("the ready whose write failed left its chain no failed answer, so this proves nothing")
		}
		h.observe(runtime.Alive)
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{1}) {
			t.Fatalf("the probe's decision told the count of readies moving to %v, want once, to 1", moves)
		}
		// The session took its Envoy role back while the failed ready was being decided: the route
		// accepted its ready a second before the failed answer, and it reaches the machine after
		// that answer. The plugin sends a retry only once the answer it retries has come, so this
		// ready is no retry of the chain's.
		h.advance(time.Second)
		early := RequestReady{Claim: h.token, Generation: h.generation(), Session: session, Arrived: failed.Add(-time.Second)}
		if err := h.handle(early); err != nil {
			t.Fatalf("the ready accepted before the failed answer was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the ready accepted before the chain's failed answer told the count of readies moving to %v, want once, to 2: a retry comes after the answer it retries", moves)
		}
	})

	t.Run("an answer the plugin does not retry ends the chain", func(t *testing.T) {
		for _, answer := range []struct {
			name string
			// refuse posts a ready of the claim's launch that the machine refuses, failing the
			// test where the refusal is not of the kind the row names, and returns its answer.
			refuse func(t *testing.T, h *harness) error
			// status is the status the route answers that refusal with (AnswerStatus).
			status int
			// again brings the claim to the next ready its agent sends, inside the bound.
			again func(h *harness)
		}{
			{
				name: "a claim refusal: the ready of another session",
				refuse: func(t *testing.T, h *harness) error {
					err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: "ses_another"})
					if !errors.Is(err, claim.SameAgentRefusal) {
						t.Fatalf("the ready of another session was answered %v, want the claim refusal of another session, or this proves nothing", err)
					}
					return err
				},
				status: claim.SameAgentRefusal.Status,
				// The session takes its Envoy role back and sends its ready.
				again: func(*harness) {},
			},
			{
				// A ready of the launch the operator's suspension stopped, which reaches the machine
				// after that suspension.
				name: "a request the claim's state refuses: a ready that reaches the claim its operator suspended",
				refuse: func(t *testing.T, h *harness) error {
					h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
					err := readyAgain(h)
					var refused *RefusedError
					if !errors.As(err, &refused) || refused.State != StateSuspended || refused.Request != "ready" {
						t.Fatalf("the ready of the suspended claim was answered %v, want the suspended state's refusal of the ready, or this proves nothing", err)
					}
					return err
				},
				status: http.StatusConflict,
				// The operator resumes the claim, and its agent registers and sends its ready. That
				// ready is of the resume's launch, which starts a chain of its own whatever the
				// refusal left, so it is the chain's failed answer, read after the refusal, that
				// shows this answer ended the chain.
				again: func(h *harness) {
					h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
					h.connect()
					h.register()
				},
			},
		} {
			t.Run(answer.name, func(t *testing.T) {
				h, _, changes := refusingChanges(t)
				owedReady(t, h)
				h.observe(runtime.Alive)
				if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{1}) {
					t.Fatalf("the probe's decision told the count of readies moving to %v, want once, to 1", moves)
				}
				h.advance(time.Second)
				err := answer.refuse(t, h)
				if status := AnswerStatus(err); status != answer.status {
					t.Fatalf("the refused ready's answer %v is answered at status %d, want %d, which the plugin does not retry", err, status, answer.status)
				}
				if failed := chainFailedAt(h); !failed.IsZero() {
					t.Fatalf("the chain holds a failed answer at %s after an answer the plugin does not retry, want none", failed)
				}
				h.advance(time.Second)
				answer.again(h)
				if err := readyAgain(h); err != nil {
					t.Fatalf("the next ready was answered %v, want a success", err)
				}
				if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{2}) {
					t.Fatalf("the next ready told the count of readies moving to %v, want once, to 2: the plugin retries no such answer", moves)
				}
			})
		}
	})

	t.Run("the route's own failed answer is one of the chain's", func(t *testing.T) {
		h, _, changes := refusingChanges(t)
		owedReady(t, h)
		first := chainFailedAt(h)
		h.observe(runtime.Alive)
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{1}) {
			t.Fatalf("the probe's decision told the count of readies moving to %v, want once, to 1", moves)
		}
		// Attempt 2, 35 s after attempt 1's failed answer: the route answers 503 itself.
		h.advance(35 * time.Second)
		routeFailed := h.clock.Now()
		h.m.ReadyFailedAtRoute(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
		// Attempt 3, 30 s after the 503: past the bound of attempt 1's failed answer and inside the
		// 503's, so only the 503 makes it the plugin's retry. It reaches the machine, and its own
		// write fails for a passing fault, which a probe's decision then lands.
		h.advance(30 * time.Second)
		if now := h.clock.Now(); !now.After(first.Add(readyRetryBound)) || now.After(routeFailed.Add(readyRetryBound)) {
			t.Fatalf("the third attempt comes %s after the first failed answer and %s after the 503, want past the bound of the first and inside the 503's, or this proves nothing",
				now.Sub(first), now.Sub(routeFailed))
		}
		h.store.fail("PutClaim", brokenConnection())
		if err := readyAgain(h); err == nil {
			t.Fatal("the third attempt whose write failed was answered with a success, so this proves nothing")
		}
		h.store.fail("PutClaim", nil)
		h.observe(runtime.Alive)
		if moves := readiesTold(t, changes.step()); len(moves) != 0 {
			t.Fatalf("the plugin's last retry, and the probe that landed its write, told the count of readies moving to %v, want no move", moves)
		}
		// The plugin has spent its attempts, so the next ready inside the bound is a new one.
		h.advance(time.Second)
		if err := readyAgain(h); err != nil {
			t.Fatalf("the ready after the plugin's last attempt was answered %v, want a success", err)
		}
		if moves := readiesTold(t, changes.step()); !slices.Equal(moves, []uint64{2}) {
			t.Fatalf("the ready after the plugin's last attempt told the count of readies moving to %v, want once, to 2", moves)
		}
	})
}

// chainFailedAt is when the ready route last answered a ready of the claim's chain with a failure
// the plugin retries (readyChain.failedAt).
func chainFailedAt(h *harness) time.Time {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if h.m.readyChain == nil {
		return time.Time{}
	}
	return h.m.readyChain.failedAt
}

// An owed write that lands reports what its decisions owed, and only an owed ready counts a ready:
// a turn's start whose write failed for a passing fault, landed later by a probe's decision, makes
// its owed working report and moves no count, so no row that waits for the claim's ready is made
// due at a turn's start.
func TestAnOwedReportThatIsNoReadyCountsNoReady(t *testing.T) {
	h, _, changes := refusingChanges(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	changes.step()
	for _, method := range []string{"PutClaim", "PutDelivery", "PutClaimAndDelivery"} {
		h.store.fail(method, brokenConnection())
	}
	if err := h.handle(StreamTurnStart{Claim: h.token}); err == nil {
		t.Fatal("the turn start whose write failed returned no error")
	}
	if h.m.owedWrite == nil || len(h.m.owedWrite.reports) == 0 || h.m.owedWrite.reports[0].state != StateWorking {
		t.Fatal("the turn start owes no working report, so this proves nothing")
	}
	for _, method := range []string{"PutClaim", "PutDelivery", "PutClaimAndDelivery"} {
		h.store.fail(method, nil)
	}
	h.observe(runtime.Alive)
	if h.m.owedWrite != nil {
		t.Fatal("the probe's decision left the write owed, so this proves nothing")
	}
	if moves := readiesTold(t, changes.step()); len(moves) != 0 {
		t.Fatalf("the owed working report told the count of readies moving to %v, want no move", moves)
	}
	if got := h.m.View().Readies; got != 1 {
		t.Fatalf("the view counts %d readies, want the 1 of the claim's ready", got)
	}
}
