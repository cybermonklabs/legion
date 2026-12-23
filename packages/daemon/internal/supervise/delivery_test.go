package supervise

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestATaskQueuedBeforeReadyIsDeliveredOnceAtReady(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	queued := h.pending()
	if stored, ok := h.store.delivery(testToken); !ok || stored.ID != queued.ID || stored.Task != "implement the plan" {
		t.Fatalf("stored delivery %+v, want the queued task", stored)
	}
	h.connect()
	h.register()
	h.wantPrompts(0)

	h.ready()

	sent := h.wantPrompts(1)[0]
	if sent.DeliveryID != queued.ID || sent.Message != "implement the plan" {
		t.Errorf("sent %+v, want the queued task under its delivery id", sent)
	}
	if h.pending().DeliveredAt.IsZero() {
		t.Error("the published delivery has no DeliveredAt")
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.wantState(StateWorking)
	if h.pending().ConfirmedAt.IsZero() {
		t.Error("the agent's take did not confirm the delivery")
	}
	if stored, _ := h.store.delivery(testToken); stored.ConfirmedAt.IsZero() {
		t.Error("the confirmation was not persisted")
	}

	h.must(StreamTurnEnd{Claim: testToken})

	h.wantState(StateIdle)
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending %+v after its turn ended, want none", p)
	}
	if _, ok := h.store.delivery(testToken); ok {
		t.Error("the store still holds the delivery its turn finished")
	}
	h.advance(10 * testRPC)
	h.wantPrompts(1)
	h.wantBudgets(Budgets{})
}

// The phase entry a confirmed task's retire leaves on the claim, durably, beside the run: the
// worker goes on working that entry in whatever turn comes next — one an Envoy notice starts,
// with no delivery behind it — and the completion it reports there is still that entry's. A
// later task that carries no entry, a resume or a production check's look, moves the run on
// and leaves the entry alone, so a resumed worker's in-flight completion is never refused.
func TestARetiredTasksEntryStaysOnTheClaimAndAResumeLeavesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "test it", Generation: 7, Entry: 1})
	if p := h.pending(); p.Entry != 1 {
		t.Fatalf("the queued delivery carries entry %d, want the start's 1", p.Entry)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.Entry != 1 {
		t.Fatalf("the stored delivery is %+v, want it to carry entry 1: a restart reads the entry back", stored)
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if got := h.claim().ServingEntry(""); got != 1 {
		t.Fatalf("during the task's turn the claim serves entry %d, want 1", got)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServedEntry != 1 || stored.ServingGeneration != 7 {
		t.Fatalf("after the turn the stored claim serves entry %d of run %d, want 1 of 7",
			stored.ServedEntry, stored.ServingGeneration)
	}
	if got := h.claim().ServingEntry(""); got != 1 {
		t.Fatalf("after the turn the claim serves entry %d, want 1: its next turn's completion is still this entry's", got)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "resume the phase", Generation: 8})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if got := h.claim().ServingEntry(""); got != 1 {
		t.Fatalf("during the resume's turn the claim serves entry %d, want the 1 it was given: a resume hands out none", got)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServedEntry != 1 || stored.ServingGeneration != 8 {
		t.Fatalf("after the resume the stored claim serves entry %d of run %d, want 1 of 8",
			stored.ServedEntry, stored.ServingGeneration)
	}
}

// A confirmed look stays on the claim across phase work. Only another look replaces it: the
// completion request itself, not the pending task's phase, says whether it reports a look.
func TestARetiredLooksTaskLeavesItsLookOnTheClaimUntilAnotherLooksTask(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)
	look := CheckLook{Look: 2, OpenedAt: opened}
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "Production check of LEGION-209.", Generation: 7, CheckLook: look, LookID: "LOOKIDOFLOOKTWO"})
	if p := h.pending(); p.CheckLook != look || p.LookID != "LOOKIDOFLOOKTWO" {
		t.Fatalf("the queued delivery carries look %+v and look id %q, want the start's %+v and %q", p.CheckLook, p.LookID, look, "LOOKIDOFLOOKTWO")
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.CheckLook != look || stored.LookID != "LOOKIDOFLOOKTWO" {
		t.Fatalf("the stored delivery is %+v, want it to carry %+v and look id %q: a restart reads the look back", stored, look, "LOOKIDOFLOOKTWO")
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if got := h.claim().ServingCheck(); got != look {
		t.Fatalf("during the look's turn the claim serves %+v, want %+v", got, look)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServingCheckLook != look {
		t.Fatalf("after the turn the stored claim serves look %+v, want %+v", stored.ServingCheckLook, look)
	}
	if got := h.claim().ServingCheck(); got != look {
		t.Fatalf("after the turn the claim serves look %+v, want %+v: its next turn's report is still this look's", got, look)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "Continue Workflow. Issue: LEGION-209. Phase: testing.", Generation: 8, Phase: phase.Testing, Entry: 2})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if got := h.claim().ServingCheck(); got != look {
		t.Fatalf("during the phase task's turn the claim serves look %+v, want %+v", got, look)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServingCheckLook != look {
		t.Fatalf("after the phase task's turn the stored claim serves look %+v, want %+v", stored.ServingCheckLook, look)
	}
	next := CheckLook{Look: 3, OpenedAt: opened}
	h.must(RequestDeliver{Claim: testToken, Task: "check again", Generation: 8, CheckLook: next})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if got := h.claim().ServingCheck(); got != next {
		t.Fatalf("during the next look's turn the claim serves %+v, want %+v", got, next)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if got, stored := h.claim().ServingCheck(), h.store.load(testToken).ServingCheckLook; got != next || stored != next {
		t.Fatalf("after the next look the claim serves %+v, stored %+v, want %+v", got, stored, next)
	}
}

// The retro run a confirmed task's retire leaves on the claim, durably, as it leaves a look: the
// agent of the retro Legion runs after an issue's close goes on working that retro in whatever
// turn comes next, and the completion it reports there is still that retro's report
// (api/handoff.go), where it would otherwise be refused as a completion on a done issue. A task
// of a phase takes it back, since a worker in the workflow again reports its phase.
func TestARetiredRetrosTaskLeavesItsRunOnTheClaimAndAPhaseTaskTakesItBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "Continue Closed. Issue: LEGION-209. Phase: retro.", Generation: 7, RetroRun: 7})
	if p := h.pending(); p.RetroRun != 7 {
		t.Fatalf("the queued delivery carries retro run %d, want the start's 7", p.RetroRun)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.RetroRun != 7 {
		t.Fatalf("the stored delivery is %+v, want it to carry retro run 7: a restart reads the run back", stored)
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("during the retro's turn the claim serves retro run %d, want 7", got)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServingRetroRun != 7 {
		t.Fatalf("after the turn the stored claim serves retro run %d, want 7", stored.ServingRetroRun)
	}
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("after the turn the claim serves retro run %d, want 7: its next turn's report is still this retro's", got)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "Continue Workflow. Issue: LEGION-209. Phase: testing.", Generation: 8, Phase: phase.Testing, Entry: 2})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if got := h.claim().ServingRetro(); got != 0 {
		t.Fatalf("during the phase task's turn the claim serves retro run %d, want none: its completion is the phase's", got)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServingRetroRun != 0 {
		t.Fatalf("after the phase task's turn the stored claim serves retro run %d, want none", stored.ServingRetroRun)
	}
}

// The retro run a claim serves outlasts what the daemon does to the claim's process: a restart
// builds the machine again from what the store holds, and the rule's resume of the claim's kept
// session (the retro's agent suspended by an idle release, then woken for the retro or a finding,
// as the daemon's wake and its retro start resume it) relaunches it. The claim's next turn there
// is still the retro's, as the run and the entry are, so its report is taken and not refused.
func TestAClaimServingARetroKeepsItAcrossARestartAndARelaunchOfItsSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "Continue Closed. Issue: LEGION-209. Phase: retro.", Generation: 7, RetroRun: 7})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("after the retro's turn the claim serves retro run %d, want 7", got)
	}

	h.restart()
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("after a daemon restart the claim serves retro run %d, want the 7 the store held", got)
	}

	before := h.generation()
	h.must(RequestSuspend{Claim: testToken, Reason: "the idle pod was released", By: SuspendedByReleased})
	h.must(RequestRuleResume{Claim: testToken, Reason: "a wake for the retro's finding"})
	h.wantCalls("Resume", 1)
	h.relaunched()
	if h.generation() == before {
		t.Fatalf("the claim is at launch %d after the resume, want another launch of the kept session", h.generation())
	}
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("after a relaunch in the kept session the claim serves retro run %d, want 7", got)
	}
}

// A claim that owes a look and a retro serves them in turn, and each report is routed to its own
// handler. A task queued during the running turn of the other kind is published into that turn,
// takes the taken delivery onto the claim as what it was left serving, and leaves that marker
// standing until the queued task's own card takes it: the look's report is still the look's while
// the retro waits, and the retro's the retro's while a look waits. The taken look then takes the
// retro back, so a report from its turn that names no check is no retro's. The taken retro leaves
// the look on the claim, as a phase task does: only a completion's checkOpenedAt makes it a report
// on that look, and the look is what such a report is attributed to.
func TestARetroAndALookOfOneClaimAreServedInTurn(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)
	look := CheckLook{Look: 2, OpenedAt: opened}
	const lookTask, retroTask = "Production check of LEGION-209.", "Continue Closed. Issue: LEGION-209. Phase: retro."
	lookTurn := func(h *harness) {
		h.must(RequestDeliver{Claim: testToken, Task: lookTask, Generation: 7, CheckLook: look})
	}
	retroTurn := func(h *harness) {
		h.must(RequestDeliver{Claim: testToken, Task: retroTask, Generation: 7, RetroRun: 7})
	}
	t.Run("a retro queued behind a look's running turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		lookTurn(h)
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		retroTurn(h)
		if got, serving := h.claim().ServingCheck(), h.claim().ServingRetro(); got != look || serving != 0 {
			t.Fatalf("while the look's turn runs the claim serves look %+v and retro run %d, want %+v and none: the retro's task is not taken yet", got, serving, look)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		if got, serving := h.claim().ServingCheck(), h.claim().ServingRetro(); serving != 7 || got != look {
			t.Fatalf("while the retro's own turn runs the claim serves retro run %d and look %+v, want 7 and %+v", serving, got, look)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		if stored := h.store.load(testToken); stored.ServingRetroRun != 7 || stored.ServingCheckLook != look {
			t.Fatalf("after the retro's turn the stored claim serves retro run %d and look %+v, want 7 and %+v", stored.ServingRetroRun, stored.ServingCheckLook, look)
		}
	})
	t.Run("a look queued behind a retro's running turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		retroTurn(h)
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		lookTurn(h)
		if got, serving := h.claim().ServingRetro(), h.claim().ServingCheck(); got != 7 || serving != (CheckLook{}) {
			t.Fatalf("while the retro's turn runs the claim serves retro run %d and look %+v, want 7 and none: the look's task is not taken yet", got, serving)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		if got, serving := h.claim().ServingRetro(), h.claim().ServingCheck(); got != 0 || serving != look {
			t.Fatalf("while the look's own turn runs the claim serves retro run %d and look %+v, want none and %+v", got, serving, look)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		if stored := h.store.load(testToken); stored.ServingRetroRun != 0 || stored.ServingCheckLook != look {
			t.Fatalf("after the look's turn the stored claim serves retro run %d and look %+v, want none and %+v", stored.ServingRetroRun, stored.ServingCheckLook, look)
		}
	})
}

// The task of the retro Legion runs after an issue's close names no phase, so no phase drops it,
// and a todo that takes the issue into a new run ends that retro and stops no claim. So the send
// asks whether the retro the task names is still open (Deps.RetroAfterCloseHolds), of that task
// alone, and drops a task whose retro is not: nothing is published, and the delivery is retired,
// in memory and in the store, leaving the claim free for its next task. A task that reaches a
// claim whose process is launching waits unsent for its ready; one that reaches a claim in the
// running turn of another task is decided at once, since no turn holds a task back. A task whose
// retro is still open is published as before.
func TestATaskOfARetroAfterACloseIsSentOnlyWhileThatRetroIsOpen(t *testing.T) {
	t.Parallel()
	const retroTask, retroID = "Continue Closed. Issue: LEGION-209. Phase: retro.", "outbox:31"
	for _, window := range []struct {
		name string
		// before brings the claim to where the retro's task is delivered, and answers how many
		// tasks were published on the way; after ends the wait the task is held in, nil where the
		// send decides it at once. The claim is left in state free when nothing is published.
		before func(h *harness) int
		after  func(h *harness)
		free   ClaimState
	}{
		{name: "waiting for the ready of a process that is launching", before: func(h *harness) int {
			h.reach(StateRegistered)
			return 0
		}, after: func(h *harness) { h.ready() }, free: StateReady},
		{name: "delivered in the running turn of another task", before: func(h *harness) int {
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing.",
				Phase: phase.Implementing, Generation: 8, Entry: 2})
			h.must(StreamTurnStart{Claim: testToken})
			h.take()
			return 1
		}, free: StateWorking},
	} {
		for _, answer := range []struct {
			name string
			open bool
		}{
			{name: "the retro is open: its task is sent", open: true},
			{name: "a todo ended the retro: its task is dropped", open: false},
		} {
			t.Run(window.name+", "+answer.name, func(t *testing.T) {
				h := newBareHarness(t)
				var asked []RetroRun
				h.deps.RetroAfterCloseHolds = func(_ context.Context, issue string, run RetroRun) (bool, error) {
					if issue != "LEGION-209" {
						t.Errorf("asked whether a retro of %s is open, want the claim's issue LEGION-209", issue)
					}
					asked = append(asked, run)
					return answer.open, nil
				}
				c := queuedClaim()
				if err := h.store.PutClaim(h.ctx, c); err != nil {
					t.Fatal(err)
				}
				h.start(c)
				sent := window.before(h)
				h.must(RequestDeliver{Claim: testToken, ID: retroID, Task: retroTask, Generation: 7, RetroRun: 7})
				if window.after != nil {
					h.wantPrompts(sent)
					if p := h.pending(); p.ID != retroID || p.RetroRun != 7 || !p.DeliveredAt.IsZero() {
						t.Fatalf("the claim holds %+v before the wait ends, want the retro's task %s of run 7, unsent", p, retroID)
					}
					window.after(h)
				}
				if answer.open {
					if last := h.wantPrompts(sent + 1)[sent]; last.DeliveryID != retroID || !strings.HasSuffix(last.Message, retroTask) {
						t.Fatalf("published %+v, want the retro's task under %s", last, retroID)
					}
				} else {
					h.wantPrompts(sent)
					h.wantState(window.free)
					if p := h.claim().Pending; p != nil {
						t.Fatalf("the claim still holds %+v, want the retro's task retired", p)
					}
					if stored, ok := h.store.delivery(testToken); ok {
						t.Fatalf("the store still holds the delivery %+v, want it retired", stored)
					}
					if lines := h.logs.lines("a retro of no phase that no longer holds", "delivery="+retroID, "run=7"); len(lines) != 1 {
						t.Fatalf("the log says of the drop %q, want one line naming the delivery and the run", lines)
					}
				}
				if len(asked) == 0 || slices.ContainsFunc(asked, func(run RetroRun) bool { return run != 7 }) {
					t.Fatalf("the send asked about retro runs %v, want run 7 alone: only the retro's task is asked about", asked)
				}
			})
		}
	}
}

func TestADeliveryToAnIdleClaimIsSentAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestDeliver{Claim: testToken, Task: "the next task"})
	if sent := h.wantPrompts(2)[1]; sent.Message != "the next task" {
		t.Errorf("sent %+v, want the next task", sent)
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.wantState(StateWorking)
	if h.pending().ConfirmedAt.IsZero() {
		t.Error("the agent's take on the idle claim did not confirm its delivery")
	}
}

func TestATaskGivenBeforeReadyWaitsForReady(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateQueued, StateLaunching, StateShimConnected, StateRegistered} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})

			h.wantPrompts(0)
			h.wantState(state)
			h.reach(StateReady)
			if sent := h.wantPrompts(1)[0]; sent.Message != "the task" || sent.DeliveryID != h.pending().ID {
				t.Errorf("sent %+v at ready, want the task queued before it", sent)
			}
		})
	}
}

// A second delivery is refused for an untaken delivery the claim already holds, whatever its
// state: no agent has taken that task, so accepting over it would lose a task. The refusal is
// ErrDeliveryPending, and it says so rather than naming the state. A task a turn has taken holds
// nothing back (TestANewerTaskTakesThePlaceOfOneATurnHasTaken).
func TestASecondDeliveryWhileOneIsPendingIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "row-1"})
	if !h.pending().ConfirmedAt.IsZero() {
		t.Fatalf("the pending delivery at ready is confirmed %+v, want the untaken task this test is about", h.pending())
	}

	err := h.handle(RequestDeliver{Claim: testToken, Task: "another", ID: "row-2"})

	var refused *RefusedError
	if !errors.As(err, &refused) || !errors.Is(err, ErrDeliveryPending) || err.Error() != "deliver refused: a delivery is already pending" {
		t.Fatalf("a second delivery returned %v, want the pending-delivery refusal", err)
	}
	if h.pending().Task != "implement the plan" {
		t.Errorf("pending %+v, want the first task kept", h.pending())
	}
}

// A delivery whose task a turn has taken holds nothing back: the worker read it, and what the
// delivery records is the turn in flight. A newer task takes its place — the phase's own next
// start, which the daemon queues while that turn runs — and it is published at once, into the
// running turn, since the agent reads its cards at its next step. So the newer task names the task
// it replaces (Delivery.Replaces), in its text and in its message's payload, and the agent drops
// that task rather than finish it first. Refused instead, the newer task would leave the phase
// waiting on a worker that has finished.
func TestANewerTaskTakesThePlaceOfOneATurnHasTaken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	taken := h.pending()
	if taken.ConfirmedAt.IsZero() {
		t.Fatalf("the pending delivery at working is %+v, want the task this turn took", taken)
	}
	sentBefore := len(h.prompts())

	h.must(RequestDeliver{Claim: testToken, Task: "the newer phase start", ID: "row-2", Generation: 8})

	got := h.pending()
	if got.Task != "the newer phase start" || got.Generation != 8 || got.Replaces != taken.ID || !got.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the newer task untaken in the taken one's place, naming %s as the task it replaces", got, taken.ID)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.ID != "row-2" || stored.Replaces != taken.ID {
		t.Fatalf("the store holds %+v (held %t), want row-2 naming %s as the task it replaces", stored, ok, taken.ID)
	}
	published := h.tasks.all()
	if len(published) != sentBefore+1 || published[sentBefore].Payload["delivery_id"] != "row-2" {
		t.Fatalf("published %+v while the turn runs, want the newer task published at once into it", published)
	}
	if replaces, _ := published[sentBefore].Payload["replaces"].(string); replaces != taken.ID {
		t.Fatalf("the newer task's payload names %q as the task it replaces, want %q", replaces, taken.ID)
	}
	if !strings.Contains(published[sentBefore].Message, taken.ID) {
		t.Fatalf("the newer task's text does not name the delivery %q it replaces", taken.ID)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if again := h.prompts(); len(again) != sentBefore+1 {
		t.Fatalf("published %+v at the turn's end, want nothing again: the newer task is out already", again)
	}
	if p := h.pending(); p.ID != "row-2" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after the taken task's turn ended, want row-2 waiting for its own card", p)
	}
}

func TestASendWithNoConnectionRequeuesWithoutACharge(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.conns.Remove(testToken)

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})

			h.wantPrompts(base)
			h.wantBudgets(Budgets{})
			if !h.pending().DeliveredAt.IsZero() {
				t.Error("a delivery with no connection reads as delivered")
			}
			if lines := h.logs.lines("no connection"); len(lines) != 1 {
				t.Errorf("logged %v, want the missing connection once", lines)
			}

			h.connect()

			if sent := h.wantPrompts(base + 1)[base]; sent.DeliveryID != h.pending().ID {
				t.Errorf("sent %+v, want the queued delivery", sent)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

// A publish lost to the transport was never the agent's answer: it is published again at the
// shim's next hello, uncharged, under the same key.
func TestATransportErrorRequeuesWithoutACharge(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.tasks.answerWith(func(taskPublish) (string, error) { return "", errBoom })

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})

			first := h.wantPrompts(base + 1)[base]
			h.wantBudgets(Budgets{})
			if !h.pending().DeliveredAt.IsZero() {
				t.Error("a lost delivery reads as delivered")
			}
			h.advance(10 * testRPC)
			h.wantPrompts(base + 1)

			h.tasks.answerWith(nil)
			h.connect()

			if second := h.wantPrompts(base + 2)[base+1]; second.DeliveryID != first.DeliveryID {
				t.Errorf("published again under %s, want the same delivery id %s", second.DeliveryID, first.DeliveryID)
			}
			if published := h.tasks.all(); published[base+1].DedupeKey != published[base].DedupeKey {
				t.Errorf("published again under the key %q, want the same key %q", published[base+1].DedupeKey, published[base].DedupeKey)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

// A publish stored for another session can produce no take from this claim. Wait before
// retrying under the same delivery id, without charging the agent.
func TestAPublishStoredForAnotherSessionIsChargedNothingAndRetriedAfterABackoff(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.tasks.answerWith(func(taskPublish) (string, error) { return "other-session", nil })

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})

			first := h.wantPrompts(base + 1)[base]
			h.wantBudgets(Budgets{})
			if p := h.pending(); p.ID != first.DeliveryID || !p.DeliveredAt.IsZero() {
				t.Errorf("pending %+v, want the refused delivery queued unread under its own id", p)
			}
			h.advance(time.Second - time.Nanosecond)
			h.wantPrompts(base + 1)
			h.wantState(state)

			h.tasks.answerWith(nil)
			h.advance(time.Nanosecond)

			if second := h.wantPrompts(base + 2)[base+1]; second.DeliveryID != first.DeliveryID {
				t.Errorf("published again under %s, want %s", second.DeliveryID, first.DeliveryID)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

// The agent's own turns — an Envoy notice's, which a tree publishes while its workers boot — are
// not its take of the task the daemon published: they charge nothing and publish nothing again
// while the publication stands. The first published task supplies the run for answers, but
// only its card takes it.
func TestTurnsOfTheAgentsOwnChargeNothingAndLeaveTheTaskUntaken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	task := h.pending().ID

	for turn := 1; turn <= 4; turn++ {
		h.must(StreamTurnStart{Claim: testToken}) // the notice's turn
		if run := h.claim().ServingRun(); run != 7 {
			t.Fatalf("during notice turn %d the claim serves run %d, want the published first task's run 7", turn, run)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantBudgets(Budgets{})
		h.wantCalls("Suspend", 0)
		if p := h.pending(); p.ID != task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after the notice's turn %d the task is %+v, want it waiting untaken", turn, p)
		}
	}
	if published := h.wantPrompts(base + 1); published[base].DeliveryID != task {
		t.Fatalf("published %+v, want the task once: its publication stands through the notices' turns", published)
	}

	h.must(StreamTurnStart{Claim: testToken}) // the task's own turn
	h.take()
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", run)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the task's turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantBudgets(Budgets{})
	h.wantCalls("Suspend", 0)
	h.wantState(StateIdle)
}

// A claim registered while the agent's own turn was already running never sees that turn start:
// the daemon's only stream event of it is its end, and a turn end on a ready claim is decided by a
// row of its own (blindTurnEnded). A task the claim holds that no publish has reached the agent
// with — one lost on the way — is published at that end, which is the first word that the agent
// can take it, and a completion from the turn that takes it is the task's run's.
func TestATurnEndTheDaemonNeverSawBeginSendsTheTaskItHolds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())

	h.tasks.answerWith(func(taskPublish) (string, error) { return "", errors.New("the frame was lost on the way") })
	h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Generation: 7})
	h.tasks.answerWith(nil)
	if p := h.pending(); p.Task != "the phase task" || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("after the publish that reached no agent the task is %+v, want it waiting unread", p)
	}
	h.wantPrompts(base + 1)
	h.wantState(StateReady)

	// The blind turn ends. This is the only stream event of it the daemon ever gets.
	h.must(StreamTurnEnd{Claim: testToken})

	if published := h.wantPrompts(base + 2)[base+1]; published.DeliveryID != h.pending().ID {
		t.Fatalf("the publish after the blind turn went under %s, want the task's %s", published.DeliveryID, h.pending().ID)
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the task's own turn the claim serves run %d, want the task's 7: a completion from it would be refused HANDOFF_NO_RUN", run)
	}
	h.wantBudgets(Budgets{})
}

// The sweep that finds a ready or idle claim's process alive is what retries a delivery waiting
// for its connection when nothing else will: no hello, no turn end, no request.
func TestAnAliveSweepSendsAWaitingDelivery(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.conns.Remove(testToken)
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			h.observe(runtime.Alive)
			h.wantPrompts(base)

			h.conns.Register(testToken, h.conn)
			h.observe(runtime.Alive)

			if sent := h.wantPrompts(base + 1)[base]; sent.DeliveryID != h.pending().ID {
				t.Errorf("sent %+v, want the waiting delivery", sent)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

// A published task the agent takes no card of within the bound is charged once and published
// again at once under the key it went under, which the listener answers from the message it holds
// for the same session: the delivery keeps its id through the charge.
func TestAPublishWithNoTakeChargesOneFailureAndKeepsTheDeliveryID(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			first := h.wantPrompts(base + 1)[base]

			h.advance(testRPC)

			h.wantBudgets(Budgets{PromptFailures: 1})
			if kept := h.pending(); kept.ID != first.DeliveryID {
				t.Fatalf("pending %s after the bound for its take ran out, want the task's own id %s", kept.ID, first.DeliveryID)
			}
			if stored, _ := h.store.delivery(testToken); stored.ID != first.DeliveryID {
				t.Errorf("stored delivery id %s, want the task's own %s", stored.ID, first.DeliveryID)
			}
			if second := h.wantPrompts(base + 2)[base+1]; second.DeliveryID != first.DeliveryID || second.Message != "the task" {
				t.Errorf("published again %+v once the bound ran out, want the task under its own id %s", second, first.DeliveryID)
			}
			if published := h.tasks.all(); published[base+1].DedupeKey != published[base].DedupeKey {
				t.Errorf("published again under the key %q, want the same key %q", published[base+1].DedupeKey, published[base].DedupeKey)
			}
			h.wantState(state)
		})
	}
}

// A task whose bound runs out with no take is charged and published again under its key, once the
// send has asked again whether the issue still stands in the phase the task was queued for: a task
// of a phase the issue has left is dropped rather than handed to the worker. The card of the first
// message stays the task's take after the bound: a late take serves the task's run, and the end of
// its turn retires it with nothing published after it. A late turn of the agent's own takes
// nothing, and its end publishes nothing again while the publication stands.
func TestATaskTheBoundRanOutOnGoesAgainUnlessTheIssueLeftThePhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// holds is whether the issue still stands in the task's phase when the bound runs out.
		holds bool
		// takes is whether the late turn reads the task's card.
		takes bool
	}{
		{name: "the agent takes the task late, after the bound", holds: true, takes: true},
		{name: "a late turn of the agent's own, and the issue still in the phase the task names", holds: true},
		{name: "the issue left the phase the task names before the bound ran out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			holds := true
			h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return holds, nil }
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			first := h.wantPrompts(1)[0]

			holds = tc.holds
			h.advance(testRPC) // the bound passes with no take: charged, and the task goes again
			if !tc.holds {
				h.wantPrompts(1)
				if p := h.claim().Pending; p != nil {
					t.Errorf("the claim still holds %+v after the issue left its phase", p)
				}
				if _, ok := h.store.delivery(testToken); ok {
					t.Error("the store still holds the delivery after the issue left its phase")
				}
				return
			}
			if again := h.wantPrompts(2)[1]; again.DeliveryID != first.DeliveryID || h.pending().ID != first.DeliveryID {
				t.Fatalf("published %+v with %s pending once the bound passed, want the task again under its own id %s",
					again, h.pending().ID, first.DeliveryID)
			}
			h.wantBudgets(Budgets{PromptFailures: 1})

			h.must(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
			if !tc.takes {
				if p, run := h.pending(), h.claim().ServingRun(); !p.ConfirmedAt.IsZero() || run != 7 {
					t.Fatalf("pending in the late turn of the agent's own = %+v serving run %d, want the published task untaken and run 7 served", p, run)
				}
				h.must(StreamTurnEnd{Claim: testToken})
				h.wantPrompts(2)
				if p := h.pending(); p.ID != first.DeliveryID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after the late turn = %+v, want the task still owed under %s", p, first.DeliveryID)
				}
				return
			}
			h.take()
			if run := h.claim().ServingRun(); run != 7 {
				t.Fatalf("during the late turn the claim serves run %d, want the task's 7", run)
			}
			h.must(StreamTurnEnd{Claim: testToken})
			h.wantPrompts(2)
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
				t.Fatalf("after the late turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
			}
		})
	}
}

// The card of the task's first message can be taken while the publish the bound's run-out made of
// the task again is still in flight. The take decides the task: the end of its turn retires it, and
// the answer of the publish in flight, a repeat of the message the agent took, neither takes the
// confirmation back nor publishes the task again. A turn that took the task and ended in a provider
// error keeps it owed instead, and the answer in flight, of a key the take-back replaced, stands for
// nothing: the ladder's publish goes under the key named by the message the turn took, charged
// nothing, since the agent did take the task.
func TestATakeWhileTheTasksPublishAgainIsInFlightDecidesTheTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		errored bool
	}{
		{name: "the turn ends cleanly"},
		{name: "the turn ends in a provider error", errored: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			first := h.pending().ID
			event := h.tasks.eventOf(first)

			gate := h.tasks.holdPublishes()
			// Handle, not must: must waits for the publish, which the gate is holding.
			handle := func(ev Event) {
				t.Helper()
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatalf("handle %T: %v", ev, err)
				}
			}
			h.clock.Advance(testRPC) // the bound passes with no take: the task goes again
			if again := waitFor(t, "the publish again", gate.entered); again != first {
				t.Fatalf("published again %s, want the task's own id %s", again, first)
			}
			handle(StreamTurnStart{Claim: testToken})
			handle(StreamCardTaken{Claim: testToken, EventID: event})
			if p := h.pending(); p.ID != first || p.ConfirmedAt.IsZero() {
				t.Fatalf("pending after the card of the first message = %+v, want %s taken", p, first)
			}
			if tc.errored {
				handle(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
			} else {
				handle(StreamAnswered{Claim: testToken, Model: "anthropic/claude", Generation: h.generation()})
			}
			handle(StreamTurnEnd{Claim: testToken})
			gate.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			if !tc.errored {
				if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
					t.Fatalf("after the take and the publish's answer: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
				}
				if _, ok := h.store.delivery(testToken); ok {
					t.Fatal("the store still holds the finished task")
				}
				h.observe(runtime.Alive)
				h.wantPrompts(2)
				h.wantBudgets(Budgets{})
				return
			}
			if p := h.pending(); p.ID != first || !p.ConfirmedAt.IsZero() || !h.armed(TimerPromptRetry) {
				t.Fatalf("pending after the provider error and the publish's answer = %+v, want the task waiting under its id on the retry ladder", p)
			}
			gate.release <- struct{}{} // the ladder's publish goes through the gate
			h.advance(promptRetryDelay(1))
			published := h.tasks.all()
			if len(published) != 3 || published[2].DedupeKey != first+"."+event || published[2].Payload["delivery_id"] != first {
				t.Fatalf("published %+v after the ladder's wait, want the task again under the key %s.%s named by the message the turn took", published, first, event)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

// A task whose bound ran out with no take can still be taken late, by the card of its message, and
// a newer task of the claim delivered while that late turn runs takes its place (queue,
// retirePending): it is queued, not refused ErrDeliveryPending, and published at once into the
// running turn, naming the late task as the one it replaces. The late turn's end publishes nothing
// again and leaves the newer task waiting for its own card.
func TestANewerTaskTakesTheLateTurnsTaskPlace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0].DeliveryID
	h.advance(testRPC) // the bound passes with no take: charged, and the task goes again
	h.wantPrompts(2)
	h.must(StreamTurnStart{Claim: testToken}) // the task's turn, late
	h.take()

	if err := h.handle(RequestDeliver{Claim: testToken, Task: "the next task", ID: "outbox:2", Generation: 8}); err != nil {
		t.Fatalf("the newer task delivered in the late turn = %v, want it queued (ErrDeliveryPending is %v)", err, errors.Is(err, ErrDeliveryPending))
	}
	if p := h.pending(); p.ID != "outbox:2" || p.Task != "the next task" || !p.ConfirmedAt.IsZero() || p.Replaces != first {
		t.Fatalf("pending after the newer task = %+v, want the newer task untaken in the late task's place, naming %s", p, first)
	}
	if c := h.claim(); c.ServingGeneration != 7 {
		t.Fatalf("the claim serves run %d after the late task was replaced, want its 7: the late turn took it", c.ServingGeneration)
	}
	if sent := h.wantPrompts(3)[2]; sent.DeliveryID != "outbox:2" || !strings.HasSuffix(sent.Message, "the next task") {
		t.Fatalf("published %+v in the late turn, want the newer task", sent)
	}

	h.must(StreamTurnEnd{Claim: testToken})
	h.wantPrompts(3)
	if p := h.pending(); p.ID != "outbox:2" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the late turn's end = %+v, want the newer task waiting for its own card", p)
	}
}

// A published task the agent never takes walks the claim's prompt budget to the relaunch: each
// bound that runs out with no take is charged once and publishes the task again, and the charge
// that spends the budget relaunches the process. The publication goes with the process the
// relaunch lets go, so the relaunched process is published the task, and a take of it after its
// own bound ran out still settles it.
func TestAnAgentThatTakesNoTaskWalksItsBudgetToTheRelaunch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	retiring := h.locator()
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	task := h.pending().ID
	for charged := 1; charged <= 2; charged++ {
		h.advance(testRPC)
		h.wantBudgets(Budgets{PromptFailures: charged})
	}
	for _, sent := range h.wantPrompts(3) {
		if sent.DeliveryID != task {
			t.Fatalf("published %+v, want the task %s each time", sent, task)
		}
	}

	h.advance(testRPC)

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != retiring {
		t.Errorf("suspended %+v, want the process the task was published to", suspend.Locator)
	}
	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{PromptRetires: 1})
	if pendingPublicationStands(h) {
		t.Fatalf("the task's publication stands after the relaunch let its process go (pending %+v)", h.pending())
	}

	h.relaunched()
	if sent := h.wantPrompts(4)[3]; sent.DeliveryID != task {
		t.Fatalf("published %+v to the relaunched process, want the task %s", sent, task)
	}
	h.advance(testRPC)
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the late take = %+v, want it confirmed", p)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the late turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
}

func TestAForeignTurnDoesNotConfirmADeliveryNeverSent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.conns.Remove(testToken)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})

	h.must(StreamTurnStart{Claim: testToken})

	h.wantState(StateWorking)
	if !h.pending().ConfirmedAt.IsZero() {
		t.Fatal("a turn confirmed a delivery that was never sent")
	}
	h.conns.Register(testToken, h.conn)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != h.pending().ID {
		t.Errorf("sent %+v at the turn's end, want the queued delivery", sent)
	}
}

// A task delivered while the agent is in a turn of its own is published at once: the agent reads
// its card at its next step, so nothing holds the task for the turn's end, and that end publishes
// nothing again.
func TestADeliveryDuringAForeignTurnIsPublishedAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)

	h.must(RequestDeliver{Claim: testToken, Task: "during this turn"})
	if sent := h.wantPrompts(1)[0]; sent.Message != "during this turn" {
		t.Errorf("published %+v, want the task delivered during the turn", sent)
	}

	h.must(StreamTurnEnd{Claim: testToken})
	h.wantPrompts(1)
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Errorf("pending %+v after the foreign turn's end, want it untaken: the turn read no card of it", p)
	}
}

// A publish that does not reach the agent while it is in a turn of its own — one stored for another
// session, or one lost to the transport — is charged nothing, leaves the task unread and untaken
// under its id, and goes again at that turn's end.
func TestAFailedPublishDuringATurnGoesAgainAtTheTurnsEnd(t *testing.T) {
	t.Parallel()
	for _, failure := range []struct {
		name   string
		answer func(taskPublish) (string, error)
	}{
		{"stored for another session", func(taskPublish) (string, error) { return "other-session", nil }},
		{"transport", func(taskPublish) (string, error) { return "", errBoom }},
	} {
		t.Run(failure.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
			h.tasks.answerWith(failure.answer)

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			id := h.wantPrompts(1)[0].DeliveryID

			h.wantState(StateWorking)
			h.wantBudgets(Budgets{})
			if p := h.pending(); p.ID != id || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending %+v, want %s unread and untaken", p, id)
			}
			h.tasks.answerWith(nil)
			h.must(StreamTurnEnd{Claim: testToken})
			if published := h.wantPrompts(2); published[1].DeliveryID != id {
				t.Errorf("published %+v, want the delivery published again under its own id after the turn", published)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

// A turn of the agent's own can start and end while the task's publish is in flight. The turn
// takes nothing, so its end retires nothing, and a publish that then fails leaves the task
// untaken and owed: the task goes again rather than being retired unsent.
func TestAForeignTurnThatEndsBeforeItsSendFailsRetiresNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gate := h.tasks.holdPublishes()
	h.tasks.answerWith(func(taskPublish) (string, error) { return "", errBoom })
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the publish", gate.entered)
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if p := h.claim().Pending; p == nil || p.ID != id || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after the foreign turn's end, want %s kept, untaken, while its publish is in flight", p, id)
	}

	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if p := h.pending(); p.ID != id || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after the publish failed, want %s untaken and owed", p, id)
	}
}

// The same race, and the operator suspends the idle claim before the publish's outcome comes. The
// suspension lets the process go and forgets the send: the operator's suspension keeps the task,
// and it is still owed, untaken, for the resume to publish.
func TestASuspensionWhileTheSendIsInFlightKeepsTheTaskOwed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gate := h.tasks.holdPublishes()
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the publish", gate.entered)
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}

	if err := h.m.Handle(h.ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	h.wantState(StateSuspended)
	if p := h.claim().Pending; p == nil || p.ID != id || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the suspension the claim holds %+v, want %s owed and untaken", p, id)
	}
	if stored := h.store.load(h.token).Pending; stored == nil || stored.ID != id || !stored.ConfirmedAt.IsZero() {
		t.Fatalf("the store holds %+v after the suspension, want %s owed and untaken", stored, id)
	}
	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
}

// A rebuild can forget a send and start another of the same task before the old outcome arrives.
// That outcome must not clear or decide the newer send.
func TestAForgottenSendOutcomeDoesNotEndANewerSendOfTheSameTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	id, generation := h.pending().ID, h.generation()
	for _, tc := range []struct {
		name string
		make func(*sending) Event
	}{
		{name: "refusal", make: func(send *sending) Event {
			return TaskPublishFailed{Claim: testToken, Generation: generation, DeliveryID: id, Err: errBoom, send: send}
		}},
		{name: "publication", make: func(send *sending) Event {
			return TaskPublished{Claim: testToken, Generation: generation, DeliveryID: id, send: send}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := &sending{id: id, generation: generation}
			current := &sending{id: id, generation: generation}
			h.m.mu.Lock()
			h.m.send = current
			pass, err := h.m.fence(h.ctx, tc.make(old))
			kept := h.m.send == current
			h.m.send = nil
			h.m.mu.Unlock()
			if err != nil || pass || !kept {
				t.Fatalf("old outcome: pass %t, error %v, newer send kept %t; want it dropped and the newer send kept", pass, err, kept)
			}
		})
	}
}

// A provider error whose take-back write failed still leaves the task owed: the ladder's publish
// keeps the task's delivery id, under the key named by the message the turn took, since that
// message is written into the session already.
func TestARetryWhoseTakeBackWriteFailedKeepsItsID(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	first := h.pending().ID
	taken := h.tasks.eventOf(first)
	h.must(StreamAnswered{Claim: h.token, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(StreamTurnEnd{Claim: h.token}); !errors.Is(err, errBoom) {
		t.Fatalf("the failed take-back returned %v, want %v", err, errBoom)
	}
	h.store.fail("PutDelivery", nil)
	if p := h.pending(); p.ID != first || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the take-back's write failed the claim holds %+v, want %s owed and untaken", p, first)
	}
	h.wantPrompts(1)
	h.advance(promptRetryDelay(1) - time.Nanosecond)
	h.wantPrompts(1)

	h.advance(time.Nanosecond)

	published := h.tasks.all()
	if len(published) != 2 || published[1].Payload["delivery_id"] != first || published[1].DedupeKey != first+"."+taken {
		t.Fatalf("published %+v after the ladder's wait, want the task again under its id %s, with the key %s.%s", published, first, first, taken)
	}
	if p := h.pending(); p.ID != first || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want %s owed and untaken", p, first)
	}
}

func TestSendOutcomesAndTimersForAStaleDeliveryAreDropped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	held := h.pending()

	for _, ev := range []Event{
		TaskPublished{Claim: testToken, Generation: 1, DeliveryID: "delivery-elsewhere"},
		TaskPublishFailed{Claim: testToken, Generation: 1, DeliveryID: "delivery-elsewhere", Err: errBoom},
		TaskPublished{Claim: testToken, Generation: 0, DeliveryID: held.ID},
		Timer{Claim: testToken, Kind: TimerTurn, Generation: 1, Seq: 9999, DeliveryID: held.ID},
	} {
		h.must(ev)
	}

	h.wantBudgets(Budgets{})
	h.wantState(StateReady)
	if p := h.pending(); p.ID != held.ID || !p.DeliveredAt.Equal(held.DeliveredAt) || p.EventID != held.EventID {
		t.Errorf("pending %+v, want %+v untouched", p, held)
	}
	if lines := h.logs.lines("dropped a stale event"); len(lines) != 4 {
		t.Errorf("logged %d stale events, want 4: %v", len(lines), lines)
	}
}

// The turn ended and the claim was written idle, but the delivery's retirement never landed. The
// confirmed delivery a restart reads back is finished, and does not stand in the way of the next.
func TestAConfirmedDeliveryLeftBehindByACrashIsRetiredBeforeTheNextTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("turn end over a failing retirement returned %v, want the store's error", err)
	}
	if stored := h.store.load(testToken); stored.State != StateIdle || stored.Pending == nil || stored.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("stored %+v, want an idle claim still holding its confirmed delivery", stored)
	}
	h.store.fail("RetireDelivery", nil)
	h.restart()

	h.must(RequestDeliver{Claim: testToken, Task: "the next task"})

	if sent := h.wantPrompts(2)[1]; sent.Message != "the next task" {
		t.Errorf("sent %+v, want the next task", sent)
	}
}

// A connection drops under a publish and the shim reconnects before the publish's failure is
// handled: the hello that triggers a publish again came while the publish was still out, and
// still triggers it.
func TestAHelloDuringAFailingSendTriggersTheResend(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gate := h.tasks.holdPublishes()
	h.tasks.answerWith(func(taskPublish) (string, error) { return "", errBoom })
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the publish", gate.entered)
	if err := h.m.Handle(h.ctx, StreamHello{Claim: testToken, Generation: h.generation()}); err != nil {
		t.Fatal(err)
	}

	gate.release <- struct{}{} // the first publish fails
	resent := waitFor(t, "the publish again", gate.entered)
	h.tasks.answerWith(nil)
	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if published := h.tasks.all(); resent != id || len(published) != 2 || published[1].EventID == "" {
		t.Fatalf("published %s again, after %+v; want the delivery published again under its own id %s, and stored", resent, published, id)
	}
	h.wantBudgets(Budgets{})
}

// The daemon saw a turn start and went down before it saw the turn end. After the restart the
// claim reads as working; the shim's reconnect is when the machine asks, and a turn that is over is
// ended — the claim does not wait in working for an agent_end it already missed. The task the agent
// took in that turn is settled at that end, as at the turn's own end: its card was its take, and
// nothing of it is published again.
func TestAfterARestartATurnThatEndedMeanwhileIsEnded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	task := h.pending().ID
	if stored, ok := h.store.delivery(testToken); !ok || stored.ID != task || stored.ConfirmedAt.IsZero() {
		t.Fatalf("the store holds %+v (held %t) before the restart, want %s confirmed by the take", stored, ok, task)
	}
	h.restart()

	h.connect()

	h.wantState(StateIdle)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v after the hello ended the turn, want %s settled at that end", p, task)
	}
	if _, ok := h.store.delivery(testToken); ok {
		t.Fatalf("the store still holds %s after the end of the turn that took it", task)
	}
	h.advance(10 * testRPC)
	h.wantPrompts(1)
}

func TestAfterARestartATurnStillRunningStaysWorking(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.restart()
	h.conn.SetStreaming(true)

	h.connect()

	h.wantState(StateWorking)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
}

func TestRepeatOutboxDeliveryDoesNotQueueTheTaskTwice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:42"})
	first := h.pending()
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:42"})

	if pending := h.pending(); pending.ID != "outbox:42" || pending.ID != first.ID {
		t.Fatalf("pending delivery = %#v, want the original outbox delivery", pending)
	}
	if prompts := h.wantPrompts(1); prompts[0].DeliveryID != "outbox:42" {
		t.Fatalf("prompt = %#v, want outbox delivery id", prompts[0])
	}
}

// A restored working claim asks its agent whether the turn an earlier daemon saw start is still
// running. An ask that fails (a get_state the agent did not answer in time) says nothing about the
// turn: the claim stays working and its task stays the turn's, and the next sweep asks again. Taken
// as "not streaming", it would end a turn still running and set the claim idle. Once the agent
// answers that the turn is over, it ends, and the task the agent took in it is settled at that end,
// as at the turn's own end.
func TestAFailedGetStateLeavesARestoredTurnRunning(t *testing.T) {
	t.Parallel()
	restored := fixture(StateWorking)
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.conn.FailGetState(context.DeadlineExceeded)
	h.start(restored)

	h.must(StreamHello{Claim: testToken, Generation: restored.Generation})
	h.wantState(StateWorking)
	if p := h.claim().Pending; p == nil || p.ID != restored.Pending.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the failed ask pending = %+v, want the turn's confirmed task kept", p)
	}
	h.observe(runtime.Alive)
	h.wantState(StateWorking)
	// The hello's ask and this sweep's went unanswered: still under the limit, so no warning yet.
	if warned := h.logs.lines("level=WARN", "unanswered"); len(warned) != 0 {
		t.Fatalf("warned after two unanswered asks: %q", warned)
	}
	// The third unanswered ask warns, naming the claim, so an operator sees a turn the daemon
	// cannot read.
	h.observe(runtime.Alive)
	h.wantState(StateWorking)
	if warned := h.logs.lines("level=WARN", "unanswered", string(testToken)); len(warned) != 1 {
		t.Fatalf("after three unanswered asks warned %q, want one warning naming the claim", warned)
	}
	h.wantPrompts(0)

	// The agent answers on a later sweep: the turn is over, and it ends now, settling the task the
	// agent took in it.
	h.conn.FailGetState(nil)
	h.conn.SetStreaming(false)
	h.observe(runtime.Alive)
	h.wantState(StateIdle)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the answered ask pending = %+v, want the turn's taken task retired at its end", p)
	}
	if _, ok := h.store.delivery(testToken); ok {
		t.Fatal("the store still holds the task the ended turn took")
	}
	h.wantPrompts(0)
}

// A sweep can reach a restored working claim before its shim dials back. With no connection it
// asks nothing and leaves the question for the hello, which then ends a turn that is over.
func TestASweepBeforeTheHelloLeavesTheRestartsQuestionForIt(t *testing.T) {
	t.Parallel()
	restored := fixture(StateWorking)
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.start(restored)

	h.observe(runtime.Alive)
	h.wantState(StateWorking)

	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(false)
	h.must(StreamHello{Claim: testToken, Generation: restored.Generation})
	h.wantState(StateIdle)
}

// A suspension ends the claim's phase, so the workflow task it leaves is the finished phase's and
// goes with it. An operator's task belongs to no phase: the operator asked for it, was answered
// 200, and a phase change they had no part in must not take it. It waits out the suspension and
// is delivered when the claim resumes.
func TestAnOperatorsTaskSurvivesASuspensionAndGoesOnResume(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered) // registered, not ready: the task is queued rather than sent
	h.must(RequestDeliver{Claim: testToken, Task: "look at the tree"})
	h.wantPrompts(0)

	h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
	h.wantState(StateSuspended)

	if pending := h.pending(); pending.Task != "look at the tree" {
		t.Fatalf("pending across the suspension = %+v, want the operator's task kept", pending)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.Task != "look at the tree" {
		t.Fatalf("stored delivery across the suspension = %+v (%v), want the operator's task kept", stored, ok)
	}

	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	h.reach(StateReady)

	if sent := h.wantPrompts(1)[0]; sent.Message != "look at the tree" {
		t.Errorf("prompt after the resume = %+v, want the operator's task", sent)
	}
}

// The agent's take writes the claim and the delivery, and a daemon can die between them. A claim
// recorded working beside its delivery unconfirmed is a task a restart reads as untaken while the
// turn that took it runs: its publication stands, so nothing publishes it again, and that turn's end
// settles nothing, so the phase waits. The two writes go together.
func TestAConfirmationDoesNotSurviveHalfWritten(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	sent := h.wantPrompts(base + 1)[base]

	h.store.fail("PutDelivery", errBoom)
	err := h.m.Handle(context.Background(), StreamCardTaken{Claim: testToken, EventID: h.tasks.eventOf(sent.DeliveryID)})
	if err == nil {
		t.Fatal("the take reported success with the delivery write failing")
	}

	stored := h.store.load(testToken)
	if stored.State == StateWorking && (stored.Pending == nil || stored.Pending.ConfirmedAt.IsZero()) {
		t.Fatalf("the store holds a working claim whose delivery is unconfirmed: %+v, pending %+v",
			stored.State, stored.Pending)
	}
}

// A root architect's task of a run is held, never dropped, while its root has nobody to hear it
// (Deps.RootHears): such a task names no phase, so nothing else would keep it from being prompted
// to an architect whose tree is parked, lingering or waiting for its slot, and the decisions it
// names are told when the agent takes it. It stays pending, uncharged, and the next deliver
// request — the start of the root's next run, which the pending task refuses — is what sends it.
// A task of no run is nobody's to hold: an operator's own is prompted whatever the root is doing.
func TestARootArchitectsTaskIsHeldUntilItsRootHasAnArchitectToHearIt(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.token = rootToken
	hears := false
	asked := 0
	h.deps.RootHears = func(_ context.Context, c Claim, d Delivery) (bool, error) {
		asked++
		if c.Token != rootToken || d.Generation == 0 || d.Phase != "" {
			t.Errorf("RootHears asked about claim %s and delivery %+v, want only the root architect's task of a run", c.Token, d)
		}
		return hears, nil
	}
	c := rootClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: rootToken, Task: "a person decided on the tree", Generation: 2, Row: 7})
	h.wantPrompts(0)
	if p := h.pending(); p.Task != "a person decided on the tree" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery = %+v, want the held task, unsent and unconfirmed", p)
	}
	h.wantBudgets(Budgets{})
	if asked == 0 {
		t.Fatal("the held task was never put to RootHears")
	}

	// The root runs again: its start row is refused by the held task, and that refusal is what
	// sends the held task on.
	hears = true
	err := h.handle(RequestDeliver{Claim: rootToken, Task: "the next run's task", Generation: 3, Row: 11})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the next run's deliver = %v, want it refused by the pending task", err)
	}
	sent := h.wantPrompts(1)[0]
	if sent.Message != "a person decided on the tree" {
		t.Fatalf("prompt = %q, want the task held through the park", sent.Message)
	}
}

// An operator's own task names no run, so the hold never applies to it: it is prompted while the
// root has no architect to hear a task of a run.
func TestAnOperatorsTaskIsPromptedWhileTheRootHasNoArchitectToHearOne(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.token = rootToken
	h.deps.RootHears = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
	c := rootClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: rootToken, Task: "the operator's own task"})
	if sent := h.wantPrompts(1)[0]; sent.Message != "the operator's own task" {
		t.Fatalf("prompt = %q, want the operator's task sent", sent.Message)
	}
}
