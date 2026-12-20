package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The copy lease's cases. A claim holds a lease on every working copy its agent may be in from the
// moment the daemon decides to send into a copy, or sees a turn it did not send begin, and only a
// fact that the agent can start no work there ends it: the end of a turn with every prompt of the
// lease ended, the agent's answer that it is in no prompt, the confirmed stop of the lease's
// process, or a send that wrote no frame and was all the lease covered. Each case below drives one
// way a hold can lapse before such a fact, and asserts that the copy stays held and that the issue
// is not woken (Deps.HoldReleased) until the fact comes. Each "control:" line checks the case's own
// walk first, so a failure names the hold, not a broken walk.

// leaseOwnCopy is the issue's own working copy, by its branch: where a process of the claim starts,
// and where a prompt of no phase runs.
const leaseOwnCopy = "legion/LEGION-209"

// leaseHarness is a refusing harness walked to ready whose machine counts in released each wake of
// the issue it asks for (Deps.HoldReleased).
func leaseHarness(t *testing.T, released *atomic.Int32, tune ...func(*harness)) (*harness, *refusingStore) {
	t.Helper()
	count := func(h *harness) { h.deps.HoldReleased = func(claim.Token) { released.Add(1) } }
	h, s := refusingHarness(t, queuedClaim(), append([]func(*harness){count}, tune...)...)
	h.reach(StateReady)
	return h, s
}

// pendingCopy is the working copy of the claim's pending task, by its branch.
func (h *harness) pendingCopy() string {
	h.t.Helper()
	p := h.pending()
	return p.BranchOf(h.claim().Issue)
}

// The control of every case: a phase task's lease holds its copy from the send through the
// acknowledgement and the turn, and the end of that turn, with nothing else outstanding, ends it
// and wakes the issue exactly once.
func TestALeaseEndsAtItsTurnsEndAndWakesTheIssueOnce(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, _ := leaseHarness(t, &released)
	at := h.takePrompt()
	h.must(StreamTurnStart{Claim: h.token})
	if view := h.m.View(); view.State != StateWorking || !view.TurnIn(at) || released.Load() != 0 {
		t.Fatalf("control: in its turn the claim is %s, holds %s = %v, and woke the issue %d times; want it working there with no wake",
			view.State, at, view.TurnIn(at), released.Load())
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.settle(h.m)
	if view := h.m.View(); view.TurnIn(at) {
		t.Fatalf("once its turn ended the claim is %s and holds %s, want it free", view.State, at)
	}
	if n := released.Load(); n != 1 {
		t.Fatalf("the end of the turn woke the issue %d times, want once", n)
	}
}

// M1. A prompt of no phase runs where the agent works, and its acknowledgement is no sign that its
// turn has begun: the pinned Oh My Pi acknowledges at admission, before its pre-turn work. So the
// lease its send took holds the agent's copy through the acknowledgement until the turn's end.
func TestALeaseHoldsAPromptOfNoPhaseFromItsAcknowledgementToItsTurnsEnd(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, _ := leaseHarness(t, &released)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "read the record and go on"}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	waitFor(t, "the send", gated.entered)
	if view := h.m.View(); !view.SendInFlight || !view.TurnIn(leaseOwnCopy) {
		t.Fatalf("control: the send of a prompt of no phase: in flight = %v, holds %s = %v", view.SendInFlight, leaseOwnCopy, view.TurnIn(leaseOwnCopy))
	}
	gated.release <- struct{}{}
	h.settle(h.m)
	h.m.Wait()
	if p := h.pending(); p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() || h.state() != StateReady {
		t.Fatalf("control: the claim is %s with %+v pending, want ready with the task read and unconfirmed", h.state(), p)
	}
	if view := h.m.View(); !view.TurnIn(leaseOwnCopy) || released.Load() != 0 {
		t.Fatalf("the agent acknowledged a prompt of no phase whose turn has not started; the claim holds %s = %v (agent copy %q) and woke the issue %d times, want it held with no wake",
			leaseOwnCopy, view.TurnIn(leaseOwnCopy), view.AgentCopy, released.Load())
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.settle(h.m)
	if view := h.m.View(); view.TurnIn(leaseOwnCopy) || released.Load() != 1 {
		t.Fatalf("once the prompt's turn ended the claim holds %s = %v and woke the issue %d times, want it free and woken once",
			leaseOwnCopy, view.TurnIn(leaseOwnCopy), released.Load())
	}
}

// M2. A prompt frame that was written and whose answer did not come in time may still run
// (runtime.ErrPromptUnanswered), compaction or not, so the lease holds the task's copy past that
// outcome.
func TestALeaseHoldsAnUnansweredPromptsCopyOutsideACompaction(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, _ := leaseHarness(t, &released)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	gated.FailPrompt(unansweredPrompt)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement task a", Phase: phase.Implementing, Generation: 5}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	waitFor(t, "the send", gated.entered)
	at := h.pendingCopy()
	if !h.m.View().TurnIn(at) {
		t.Fatalf("control: the send in flight holds %s = false", at)
	}
	gated.release <- struct{}{}
	h.settle(h.m)
	h.m.Wait()
	if n := len(gated.Prompts()); n != 1 {
		t.Fatalf("control: %d prompt frames written, want 1", n)
	}
	if p := h.pending(); p.SendFailures != 1 || h.state() != StateReady {
		t.Fatalf("control: the claim is %s with %d failed sends, want ready with 1", h.state(), p.SendFailures)
	}
	if view := h.m.View(); view.SendInFlight || !view.TurnIn(at) || released.Load() != 0 {
		t.Fatalf("the prompt frame was written and went unanswered outside a compaction; the claim's send in flight = %v, it holds %s = %v and woke the issue %d times, want it held with no wake",
			view.SendInFlight, at, view.TurnIn(at), released.Load())
	}
}

// M3. A refused claim write while a phase task's send is in flight rebuilds the machine from the
// row, which forgets the send, while the send's goroutine still adopts the copy and writes the
// prompt. The lease holds the copy through the rebuild.
func TestALeaseHoldsASendsCopyThroughARebuildAfterARefusedWrite(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, s := leaseHarness(t, &released)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement task a", Phase: phase.Implementing, Generation: 5}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	waitFor(t, "the send", gated.entered)
	at := h.pendingCopy()
	if !h.m.View().TurnIn(at) {
		t.Fatalf("control: the send in flight holds %s = false", at)
	}
	s.refuseWhere(func(method string, _ Claim) bool {
		return method == "PutClaim" || method == "PutClaimAndDelivery" || method == "PutDelivery"
	})
	err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
	s.refuseWhere(func(string, Claim) bool { return false })
	view := h.m.View()
	held, sending, told := view.TurnIn(at), view.SendInFlight, released.Load()
	for range 4 {
		gated.release <- struct{}{}
	}
	h.settle(h.m)
	h.m.Wait()
	if !errors.Is(err, s.err) {
		t.Fatalf("control: the turn start returned %v, want the store's refusal", err)
	}
	if !held || told != 0 {
		t.Fatalf("after the rebuild, with the send's prompt not yet written, the claim's send in flight = %v, it holds %s = %v and woke the issue %d times, want it held with no wake",
			sending, at, held, told)
	}
}

// M4. A launch that replaces a running process lets it go in its first write and stops it after.
// In the window after a refused claim write that write waits, and so does the stop, held on the
// owed mark; the process meanwhile can still start the turn of the prompt it took. The lease holds
// that prompt's copy until the stop has run.
func TestALeaseHoldsAProcessALaunchLetGoInTheWriteWindowUntilItsStopRuns(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, s := leaseHarness(t, &released, implementerIdentity)
	at := h.takePrompt()
	running := h.locator()
	s.refuseWhere(refuseMethod("PutClaimAndDelivery"))
	if err := h.handle(StreamTurnStart{Claim: h.token}); !errors.Is(err, s.err) {
		t.Fatalf("control: the turn start returned %v, want the store's refusal", err)
	}
	s.refuseWhere(func(string, Claim) bool { return false })
	if view := h.m.View(); view.State != StateReady || !view.TurnIn(at) {
		t.Fatalf("control: the rebuilt claim is %s and holds %s = %v, want it ready and held by the taken prompt", view.State, at, view.TurnIn(at))
	}
	before, stops := released.Load(), len(h.rt.CallsOf("Suspend"))
	held := make(chan bool, 1)
	h.rt.HoldSuspend(func(loc runtime.Locator) {
		if loc != running {
			return
		}
		select {
		case held <- h.m.View().TurnIn(at):
		default:
		}
	})

	wantWindowAnswer(t, "the stale address in the window",
		h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: running, Kind: runtime.StaleAddress, At: h.clock.Now()}}))
	view := h.m.View()
	if view.Locator != nil || len(h.rt.CallsOf("Suspend")) != stops {
		t.Fatalf("control: after the stale address in the window the claim runs %+v and the runtime was asked %d stops, want the process let go and its stop held for the window's end",
			view.Locator, len(h.rt.CallsOf("Suspend"))-stops)
	}
	if !view.TurnIn(at) || released.Load() != before {
		t.Fatalf("the launch let the running process go and holds its stop for the window's end; the claim holds %s = %v and woke the issue %d times, want it held with no wake",
			at, view.TurnIn(at), released.Load()-before)
	}

	h.advance(testProbe)
	h.settle(h.m)
	select {
	case during := <-held:
		if !during {
			t.Fatalf("while the window's end stopped the process the launch let go, the claim held %s = false, want it held until the stop returns", at)
		}
	default:
		t.Fatal("control: the window's end never stopped the process the launch let go")
	}
	if view := h.m.View(); view.TurnIn(at) {
		t.Fatalf("once the process the launch let go was stopped the claim holds %s, want it free", at)
	}
	if n := released.Load() - before; n != 1 {
		t.Fatalf("the stop of the process the launch let go woke the issue %d times, want once", n)
	}
}

// PR2, case 2. A worker's exit retires its claim in one write and releases its process after it
// (retire, releaseOwed): from that write the claim records no process, while the one it ran goes on
// in its turn, in its task's copy, until the runtime's release returns. The lease holds that copy
// until the release returns, and the release's return ends it and wakes the issue once.
func TestALeaseHoldsAWorkerThatExitsInItsTurnUntilItsProcessIsReleased(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, _ := leaseHarness(t, &released)
	at := h.takePrompt()
	h.must(StreamTurnStart{Claim: h.token})
	if view := h.m.View(); view.State != StateWorking || !view.TurnIn(at) {
		t.Fatalf("control: in its turn the claim is %s and holds %s = %v, want it working there", view.State, at, view.TurnIn(at))
	}
	type during struct {
		held bool
		told int32
	}
	seen := make(chan during, 1)
	h.rt.HoldRelease(func(runtime.Known) {
		select {
		case seen <- during{held: h.m.View().TurnIn(at), told: released.Load()}:
		default:
		}
	})

	h.must(RequestExit{Claim: h.token, Generation: h.generation(), Session: session, Reason: "done"})
	h.wantState(StateRetired)
	select {
	case d := <-seen:
		if !d.held || d.told != 0 {
			t.Fatalf("while the runtime released the process of the claim that exited, the claim held %s = %v and had woken the issue %d times, want it held with no wake: that process still runs its turn there",
				at, d.held, d.told)
		}
	default:
		t.Fatal("control: the exit never released the claim's process")
	}
	if view := h.m.View(); view.TurnIn(at) || released.Load() != 1 {
		t.Fatalf("once the process was released the retired claim holds %s = %v and woke the issue %d times, want it free and woken once",
			at, view.TurnIn(at), released.Load())
	}
}

// PR2, case 2, in the write window. An exit made in the window after a refused claim write writes
// nothing yet: its write, and the release that follows it, wait for the window's end
// (errWritesWait, holdAfterRecord). The claim the decision leaves is retired with no process while
// the process still runs, so the lease holds the copy until the window's end makes the release.
func TestALeaseHoldsAWorkerThatExitsInTheWriteWindowUntilItsReleaseIsMade(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, s := leaseHarness(t, &released)
	at := h.takePrompt()
	s.refuseWhere(refuseMethod("PutClaimAndDelivery"))
	if err := h.handle(StreamTurnStart{Claim: h.token}); !errors.Is(err, s.err) {
		t.Fatalf("control: the turn start returned %v, want the store's refusal", err)
	}
	s.refuseWhere(func(string, Claim) bool { return false })
	if view := h.m.View(); !view.TurnIn(at) {
		t.Fatalf("control: the rebuilt claim holds %s = false, want it held by the taken prompt", at)
	}

	wantWindowAnswer(t, "the exit in the window", h.handle(RequestExit{Claim: h.token, Generation: h.generation(), Session: session, Reason: "done"}))
	if made := len(h.rt.CallsOf("Release")); made != 0 {
		t.Fatalf("control: the exit in the window released the process %d times, want its release held for the window's end", made)
	}
	if view := h.m.View(); view.State != StateRetired || !view.TurnIn(at) || released.Load() != 0 {
		t.Fatalf("after the exit in the window the claim is %s, holds %s = %v and woke the issue %d times, want it retired and held with no wake: its process runs until the release",
			view.State, at, view.TurnIn(at), released.Load())
	}

	h.advance(testProbe)
	h.settle(h.m)
	if made := len(h.rt.CallsOf("Release")); made == 0 {
		t.Fatal("control: the window's end released nothing, want the exit's release made")
	}
	if view := h.m.View(); view.TurnIn(at) || released.Load() != 1 {
		t.Fatalf("once the window's end made the release the claim holds %s = %v and woke the issue %d times, want it free and woken once",
			at, view.TurnIn(at), released.Load())
	}
}

// Final review 5, its control. The wait for the turn of a prompt a compaction held runs out, and
// the agent says it is streaming: it is in that prompt's pre-turn work, and the lease holds.
func TestALeaseHoldsAHeldPromptsCopyWhenItsAgentSaysItIsStreaming(t *testing.T) {
	t.Parallel()
	h, gated, _, _ := heldPhasePrompt(t)
	at := h.pendingCopy()
	if view := h.m.View(); view.State != StateReady || !view.TurnIn(at) {
		t.Fatalf("control: after the compaction the claim is %s and holds %s = %v, want it ready and held", view.State, at, view.TurnIn(at))
	}
	gated.SetStreaming(true)
	h.advance(2 * testRPC)
	if view := h.m.View(); !view.TurnIn(at) {
		t.Fatalf("the agent said it is streaming at the wait's end, yet the claim is %s and holds %s = false", view.State, at)
	}
}

// Final review 5. The same wait runs out with no connection to ask the agent on. Nothing says the
// agent is in no prompt, so the lease holds the copy.
func TestALeaseHoldsAHeldPromptsCopyWhenItsAgentCannotBeAsked(t *testing.T) {
	t.Parallel()
	h, _, _, _ := heldPhasePrompt(t)
	at := h.pendingCopy()
	if view := h.m.View(); view.State != StateReady || !view.TurnIn(at) {
		t.Fatalf("control: after the compaction the claim is %s and holds %s = %v, want it ready and held", view.State, at, view.TurnIn(at))
	}
	h.conns.Remove(h.token)
	h.advance(2 * testRPC)
	if lines := h.logs.lines("the prompt the handoff held started no turn"); len(lines) != 1 {
		t.Fatalf("control: the held prompt's wait ran out %d times, want once", len(lines))
	}
	if view := h.m.View(); !view.TurnIn(at) {
		t.Fatalf("the held prompt's wait ran out with no connection to ask the agent on; the claim is %s with its send in flight = %v and holds %s = false, want it held",
			view.State, view.SendInFlight, at)
	}
}

// Final review 5, its end. The same wait runs out and the agent answers that it is in no prompt,
// while another claim's hold keeps the task from going again: that answer ends the lease, and the
// copy is free.
func TestALeaseEndsWhenAHeldPromptsAgentAnswersItIsInNoPrompt(t *testing.T) {
	t.Parallel()
	h, gated, _, otherInTurn := heldPhasePrompt(t)
	at := h.pendingCopy()
	if view := h.m.View(); view.State != StateReady || !view.TurnIn(at) {
		t.Fatalf("control: after the compaction the claim is %s and holds %s = %v, want it ready and held", view.State, at, view.TurnIn(at))
	}
	*otherInTurn = true
	h.advance(2 * testRPC)
	if lines := h.logs.lines("the prompt the handoff held started no turn"); len(lines) != 1 {
		t.Fatalf("control: the held prompt's wait ran out %d times, want once", len(lines))
	}
	if n := len(gated.Prompts()); n != 1 {
		t.Fatalf("control: the connection was given %d prompts, want the first alone while another claim holds the copy", n)
	}
	if view := h.m.View(); view.TurnIn(at) {
		t.Fatalf("the agent answered that it is in no prompt, yet the claim is %s and holds %s", view.State, at)
	}
}

// PR2, case 1, the machine's half. A phase task's last hold check reserves its copy at the daemon
// (Deps.ReserveCopy) and starts the claim's lease on it, and the reservation goes only once the
// decision has published that lease: another claim's last check after the release, from any
// trigger, reads the copy held. A task that waits instead lets the reservation go with no lease to
// show, which is the control that the reading can come out false.
func TestAReservedCopyIsReleasedOnlyOnceTheLeaseThatCoversItIsPublished(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		waits bool
		held  bool
	}{
		{"the send goes", false, true},
		{"the task waits instead", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			released := make(chan bool, 4)
			var h *harness
			h, _ = refusingHarness(t, queuedClaim(), func(hh *harness) {
				implementerIdentity(hh)
				hh.deps.ReserveCopy = func(AdoptionCopy) (claim.Token, bool) { return "", false }
				hh.deps.ReleaseCopy = func(claim.Token) { released <- h.m.View().TurnIn(leaseOwnCopy) }
				hh.deps.WaitHolds = func(context.Context, Claim, Delivery) (bool, error) { return tc.waits, nil }
			})
			h.reach(StateReady)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement task a", Phase: phase.Implementing, Generation: 5}); err != nil {
				t.Fatalf("deliver: %v", err)
			}
			select {
			case held := <-released:
				if held != tc.held {
					t.Fatalf("at the release of its reservation the claim's published lease holds %s = %v, want %v", leaseOwnCopy, held, tc.held)
				}
			default:
				t.Fatal("control: the decision reserved the copy and never released it")
			}
			h.settle(h.m)
			h.m.Wait()
		})
	}
}
