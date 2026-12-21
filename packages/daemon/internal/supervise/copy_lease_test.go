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

// holds is whether the claim's lease holds the working copy whose branch is branch, or may where
// its agent's placement is unknown (HeldIn).
func (v ClaimView) holds(branch string) bool {
	return v.HeldIn(branch) != NotInCopy
}

// sendInFlight is whether m's claim has a send whose outcome its machine has not yet decided.
func sendInFlight(m *Machine) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.send != nil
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
	if view := h.m.View(); view.State != StateWorking || !view.holds(at) || released.Load() != 0 {
		t.Fatalf("control: in its turn the claim is %s, holds %s = %v, and woke the issue %d times; want it working there with no wake",
			view.State, at, view.holds(at), released.Load())
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.settle(h.m)
	if view := h.m.View(); view.holds(at) {
		t.Fatalf("once its turn ended the claim is %s and holds %s, want it free", view.State, at)
	}
	if n := released.Load(); n != 1 {
		t.Fatalf("the end of the turn woke the issue %d times, want once", n)
	}
}

// A prompt of no phase runs where the agent works, and its acknowledgement is no sign that its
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
	if view := h.m.View(); !sendInFlight(h.m) || !view.holds(leaseOwnCopy) {
		t.Fatalf("control: the send of a prompt of no phase: in flight = %v, holds %s = %v", sendInFlight(h.m), leaseOwnCopy, view.holds(leaseOwnCopy))
	}
	gated.release <- struct{}{}
	h.settle(h.m)
	h.m.Wait()
	if p := h.pending(); p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() || h.state() != StateReady {
		t.Fatalf("control: the claim is %s with %+v pending, want ready with the task read and unconfirmed", h.state(), p)
	}
	if view := h.m.View(); !view.holds(leaseOwnCopy) || released.Load() != 0 {
		t.Fatalf("the agent acknowledged a prompt of no phase whose turn has not started; the claim holds %s = %v (agent copy %q) and woke the issue %d times, want it held with no wake",
			leaseOwnCopy, view.holds(leaseOwnCopy), view.AgentCopy, released.Load())
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.settle(h.m)
	if view := h.m.View(); view.holds(leaseOwnCopy) || released.Load() != 1 {
		t.Fatalf("once the prompt's turn ended the claim holds %s = %v and woke the issue %d times, want it free and woken once",
			leaseOwnCopy, view.holds(leaseOwnCopy), released.Load())
	}
}

// A prompt frame that was written and whose answer did not come in time may still run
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
	if !h.m.View().holds(at) {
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
	if view := h.m.View(); sendInFlight(h.m) || !view.holds(at) || released.Load() != 0 {
		t.Fatalf("the prompt frame was written and went unanswered outside a compaction; the claim's send in flight = %v, it holds %s = %v and woke the issue %d times, want it held with no wake",
			sendInFlight(h.m), at, view.holds(at), released.Load())
	}
}

// A refused claim write while a phase task's send is in flight rebuilds the machine from the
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
	if !h.m.View().holds(at) {
		t.Fatalf("control: the send in flight holds %s = false", at)
	}
	s.refuseWhere(func(method string, _ Claim) bool {
		return method == "PutClaim" || method == "PutClaimAndDelivery" || method == "PutDelivery"
	})
	err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
	s.refuseWhere(func(string, Claim) bool { return false })
	view := h.m.View()
	held, sending, told := view.holds(at), sendInFlight(h.m), released.Load()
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

// A launch that replaces a running process lets it go in its first write and stops it after.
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
	if view := h.m.View(); view.State != StateReady || !view.holds(at) {
		t.Fatalf("control: the rebuilt claim is %s and holds %s = %v, want it ready and held by the taken prompt", view.State, at, view.holds(at))
	}
	before, stops := released.Load(), len(h.rt.CallsOf("Suspend"))
	held := make(chan bool, 1)
	h.rt.HoldSuspend(func(loc runtime.Locator) {
		if loc != running {
			return
		}
		select {
		case held <- h.m.View().holds(at):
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
	if !view.holds(at) || released.Load() != before {
		t.Fatalf("the launch let the running process go and holds its stop for the window's end; the claim holds %s = %v and woke the issue %d times, want it held with no wake",
			at, view.holds(at), released.Load()-before)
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
	if view := h.m.View(); view.holds(at) {
		t.Fatalf("once the process the launch let go was stopped the claim holds %s, want it free", at)
	}
	if n := released.Load() - before; n != 1 {
		t.Fatalf("the stop of the process the launch let go woke the issue %d times, want once", n)
	}
}

// A worker's exit retires its claim in one write and releases its process after it
// (retire, releaseOwed): from that write the claim records no process, while the one it ran goes on
// in its turn, in its task's copy, until the runtime's release returns. The lease holds that copy
// until the release returns, and the release's return ends it and wakes the issue once.
func TestALeaseHoldsAWorkerThatExitsInItsTurnUntilItsProcessIsReleased(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, _ := leaseHarness(t, &released)
	at := h.takePrompt()
	h.must(StreamTurnStart{Claim: h.token})
	if view := h.m.View(); view.State != StateWorking || !view.holds(at) {
		t.Fatalf("control: in its turn the claim is %s and holds %s = %v, want it working there", view.State, at, view.holds(at))
	}
	type during struct {
		held bool
		told int32
	}
	seen := make(chan during, 1)
	h.rt.HoldRelease(func(runtime.Known) {
		select {
		case seen <- during{held: h.m.View().holds(at), told: released.Load()}:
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
	if view := h.m.View(); view.holds(at) || released.Load() != 1 {
		t.Fatalf("once the process was released the retired claim holds %s = %v and woke the issue %d times, want it free and woken once",
			at, view.holds(at), released.Load())
	}
}

// An exit made in the window after a refused claim write writes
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
	if view := h.m.View(); !view.holds(at) {
		t.Fatalf("control: the rebuilt claim holds %s = false, want it held by the taken prompt", at)
	}

	wantWindowAnswer(t, "the exit in the window", h.handle(RequestExit{Claim: h.token, Generation: h.generation(), Session: session, Reason: "done"}))
	if made := len(h.rt.CallsOf("Release")); made != 0 {
		t.Fatalf("control: the exit in the window released the process %d times, want its release held for the window's end", made)
	}
	if view := h.m.View(); view.State != StateRetired || !view.holds(at) || released.Load() != 0 {
		t.Fatalf("after the exit in the window the claim is %s, holds %s = %v and woke the issue %d times, want it retired and held with no wake: its process runs until the release",
			view.State, at, view.holds(at), released.Load())
	}

	h.advance(testProbe)
	h.settle(h.m)
	if made := len(h.rt.CallsOf("Release")); made == 0 {
		t.Fatal("control: the window's end released nothing, want the exit's release made")
	}
	if view := h.m.View(); view.holds(at) || released.Load() != 1 {
		t.Fatalf("once the window's end made the release the claim holds %s = %v and woke the issue %d times, want it free and woken once",
			at, view.holds(at), released.Load())
	}
}

// The wait for the turn of a prompt a compaction held runs out, and
// the agent says it is streaming: it is in that prompt's pre-turn work, and the lease holds.
func TestALeaseHoldsAHeldPromptsCopyWhenItsAgentSaysItIsStreaming(t *testing.T) {
	t.Parallel()
	h, gated, _, _ := heldPhasePrompt(t)
	at := h.pendingCopy()
	if view := h.m.View(); view.State != StateReady || !view.holds(at) {
		t.Fatalf("control: after the compaction the claim is %s and holds %s = %v, want it ready and held", view.State, at, view.holds(at))
	}
	gated.SetStreaming(true)
	h.advance(2 * testRPC)
	if view := h.m.View(); !view.holds(at) {
		t.Fatalf("the agent said it is streaming at the wait's end, yet the claim is %s and holds %s = false", view.State, at)
	}
}

// The same wait runs out with no connection to ask the agent on. Nothing says the
// agent is in no prompt, so the lease holds the copy.
func TestALeaseHoldsAHeldPromptsCopyWhenItsAgentCannotBeAsked(t *testing.T) {
	t.Parallel()
	h, _, _, _ := heldPhasePrompt(t)
	at := h.pendingCopy()
	if view := h.m.View(); view.State != StateReady || !view.holds(at) {
		t.Fatalf("control: after the compaction the claim is %s and holds %s = %v, want it ready and held", view.State, at, view.holds(at))
	}
	h.conns.Remove(h.token)
	h.advance(2 * testRPC)
	if got := h.outstanding(); len(got) != 0 {
		t.Fatalf("control: the held prompt's wait ran out and left %v outstanding, want its held entry dropped", got)
	}
	if view := h.m.View(); !view.holds(at) {
		t.Fatalf("the held prompt's wait ran out with no connection to ask the agent on; the claim is %s with its send in flight = %v and holds %s = false, want it held",
			view.State, sendInFlight(h.m), at)
	}
}

// The same wait runs out and the agent answers that it is in no prompt,
// while another claim's hold keeps the task from going again: that answer ends the lease, and the
// copy is free.
func TestALeaseEndsWhenAHeldPromptsAgentAnswersItIsInNoPrompt(t *testing.T) {
	t.Parallel()
	h, gated, _, otherInTurn := heldPhasePrompt(t)
	at := h.pendingCopy()
	if view := h.m.View(); view.State != StateReady || !view.holds(at) {
		t.Fatalf("control: after the compaction the claim is %s and holds %s = %v, want it ready and held", view.State, at, view.holds(at))
	}
	*otherInTurn = true
	h.advance(2 * testRPC)
	if got := h.outstanding(); len(got) != 0 {
		t.Fatalf("control: the held prompt's wait ran out and left %v outstanding, want its held entry dropped", got)
	}
	if n := len(gated.Prompts()); n != 1 {
		t.Fatalf("control: the connection was given %d prompts, want the first alone while another claim holds the copy", n)
	}
	if view := h.m.View(); view.holds(at) {
		t.Fatalf("the agent answered that it is in no prompt, yet the claim is %s and holds %s", view.State, at)
	}
}

// The last hold check reserves the copy at the daemon (Deps.ReserveCopy). When the task sends,
// the reservation goes only after the decision publishes the lease. When the task waits instead,
// the reservation goes without a lease.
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
				hh.deps.ReleaseCopy = func(claim.Token) { released <- h.m.View().holds(leaseOwnCopy) }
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

// A phase task that reserves its copy and then waits instead of sending (Deps.WaitHolds) adds no
// lease and wakes no one.
func TestAReservedCopyThatWaitsDoesNotWakeOtherClaims(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, _ := refusingHarness(t, queuedClaim(), func(hh *harness) {
		implementerIdentity(hh)
		hh.deps.ReserveCopy = func(AdoptionCopy) (claim.Token, bool) { return "", false }
		hh.deps.ReleaseCopy = func(claim.Token) {}
		hh.deps.WaitHolds = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
		hh.deps.HoldReleased = func(claim.Token) { released.Add(1) }
	})
	h.reach(StateReady)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement task a", Phase: phase.Implementing, Generation: 5}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	h.settle(h.m)
	if v := h.m.View(); sendInFlight(h.m) || v.CopyLease.Held() || h.claim().Pending == nil || h.claim().Pending.Prompted {
		t.Fatalf("control: want the task pending, unsent, and no lease published; send in flight %v, lease %+v, pending %+v",
			sendInFlight(h.m), v.CopyLease, h.claim().Pending)
	}
	atDelivery := released.Load()
	for i := range 3 {
		if err := h.m.Handle(h.ctx, IssueTurnEnded{Claim: h.token}); err != nil {
			t.Fatalf("wake %d: %v", i, err)
		}
	}
	h.settle(h.m)
	if n := released.Load(); n != 0 {
		t.Fatalf("the claim sent nothing and published no lease, yet it woke the issue's other claims %d times (%d at the delivery, %d for the 3 wakes it was given)",
			n, atDelivery, n-atDelivery)
	}
}

func TestALeaseNoPublishShowedWakesNoClaimAtItsEnd(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, s := leaseHarness(t, &released, implementerIdentity)
	var refusedUnpublishedLease atomic.Bool
	s.refuseWhere(func(method string, c Claim) bool {
		if method != "PutClaim" || !(ClaimView{Claim: c}).holds(leaseOwnCopy) {
			return false
		}
		refusedUnpublishedLease.Store(!h.m.View().CopyLease.Held())
		return true
	})

	err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement task a", Phase: phase.Implementing, Generation: 5})
	h.m.Wait()
	if !errors.Is(err, s.err) || !refusedUnpublishedLease.Load() {
		t.Fatalf("control: deliver returned %v, refused unpublished lease = %v; want the store's refusal of the first lease write",
			err, refusedUnpublishedLease.Load())
	}
	if v := h.m.View(); v.CopyLease.Held() || sendInFlight(h.m) || len(h.calls("AdoptWorkingCopy")) != 0 {
		t.Fatalf("control: after the refusal, lease = %+v, send in flight = %v, adoptions = %d; want no lease or send",
			v.CopyLease, sendInFlight(h.m), len(h.calls("AdoptWorkingCopy")))
	}
	if n := released.Load(); n != 0 {
		t.Fatalf("the lease ended before publication but woke the issue's other claims %d times", n)
	}
}

// A turn the daemon took for another prompt can run the pending one: its result then retires the
// task (promptResulted), and the prompt of the lease is settled with it, so the lease ends where
// nothing else of it is open. The control: the same walk with the turn named for the pending
// prompt.
func TestAResultOfATurnTakenForAnotherPromptEndsTheLease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		foreign bool
	}{
		{"control: the turn named for the pending prompt", false},
		{"a turn named for another prompt that ran the pending one", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var released atomic.Int32
			h, _ := leaseHarness(t, &released)
			h.must(RequestDeliver{Claim: h.token, Task: "read the record and go on"})
			h.settle(h.m)
			p := h.claim().Pending
			if p == nil || p.DeliveredAt.IsZero() || !h.m.View().holds(leaseOwnCopy) {
				t.Fatalf("control: want an acknowledged prompt holding %s; pending %+v", leaseOwnCopy, p)
			}
			id := p.ID
			if tc.foreign {
				id = "another-prompt"
			}
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: id})
			h.must(StreamTurnEnd{Claim: h.token})
			h.settle(h.m)
			v := h.m.View()
			if v.State == StateWorking || h.claim().Pending != nil {
				t.Fatalf("control: after the turn's end and its result the claim is %s, want out of its turn with the task retired (pending %+v)", v.State, h.claim().Pending)
			}
			if v.holds(leaseOwnCopy) {
				t.Fatalf("the turn ended and the prompt's result came, the claim is idle, yet it holds %s (lease %+v, wakes %d)",
					leaseOwnCopy, v.CopyLease, released.Load())
			}
		})
	}
}

// leaseArchitectClaim is an architect of the implementer's issue (queuedClaim), not its tree's root.
func leaseArchitectClaim() Claim {
	c := queuedClaim()
	c.Token, c.Role = "legion-LEGION-209-architect", claim.RoleArchitect
	return c
}

// An architect's turn holds no copy (turnHolds): its lease ends when its prompt's turn starts, also
// where the machine learns of that turn from the agent's answer to a rebuilt machine's question
// rather than from the turn's start (sendPending, askFirst). The control: the restored lease holds
// the issue's copy until the agent answers.
func TestAnArchitectsLeaseEndsWhenARestartsQuestionFindsItsPromptsTurn(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h := newHarnessOf(t, leaseArchitectClaim())
	h.deps.HoldReleased = func(claim.Token) { released.Add(1) }
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "check on the issue"})
	h.settle(h.m)
	if p := h.pending(); p.DeliveredAt.IsZero() || !h.m.View().holds(leaseOwnCopy) {
		t.Fatalf("control: the architect's prompt is %+v and its lease holds %s = %v, want it read and held", p, leaseOwnCopy, h.m.View().holds(leaseOwnCopy))
	}
	h.restart()
	if !h.m.View().holds(leaseOwnCopy) {
		t.Fatalf("control: the restored architect's lease holds %s = false, want it held until its prompt's turn", leaseOwnCopy)
	}
	h.conn.SetStreaming(true)
	h.observe(runtime.Alive)
	h.wantState(StateWorking)
	if v := h.m.View(); v.holds(leaseOwnCopy) {
		t.Fatalf("the agent's answer put the architect in its prompt's turn, yet its lease holds %s (lease %+v): an architect's turn holds no copy",
			leaseOwnCopy, v.CopyLease)
	}
}

// A turn the agent names (recordAgentTurn), here the turn of a prompt a compaction held, which the
// agent is streaming when the wait for it runs out, settles that prompt: the turn holds from there
// to its end, and its end ends the lease, also where the daemon never sees the turn's start. The
// control: the claim is recorded working, and held, after the answer.
func TestATurnTheAgentNamesEndsTheLeaseAtItsEndThoughItsStartWasNeverSeen(t *testing.T) {
	t.Parallel()
	h, gated, _, _ := heldPhasePrompt(t)
	var released atomic.Int32
	h.m.mu.Lock()
	h.m.deps.HoldReleased = func(claim.Token) { released.Add(1) }
	h.m.mu.Unlock()
	at := h.pendingCopy()
	gated.SetStreaming(true)
	h.advance(2 * testRPC)
	if v := h.m.View(); v.State != StateWorking || !v.holds(at) {
		t.Fatalf("control: after the streaming answer the claim is %s and holds %s = %v, want it working and held", v.State, at, v.holds(at))
	}
	gated.SetStreaming(false)
	h.must(StreamTurnEnd{Claim: h.token})
	h.settle(h.m)
	if v := h.m.View(); v.holds(at) || released.Load() != 1 {
		t.Fatalf("the turn the agent named ended, yet the claim is %s, holds %s = %v and woke the issue %d times, want it free and woken once",
			v.State, at, v.holds(at), released.Load())
	}
}

// A death that spends the claim's last death fails it (died, fail), and the failure stops the
// process after the claim write that records it (afterRecord.stops). That process is the one the
// runtime just reported gone, and the report is its confirmed end (reportedProcess,
// leaseProcessStopped): the lease ends at the report, so the stop still owed holds no copy. The
// controls: the turn held the copy before the report, and the failure made the stop.
func TestAFailureOverAProcessFoundGoneHoldsNoCopyWhileItsStopIsOwed(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	c := queuedClaim()
	c.Budgets = Budgets{Deaths: 2}
	h, _ := refusingHarness(t, c, func(hh *harness) { hh.deps.HoldReleased = func(claim.Token) { released.Add(1) } })
	h.reach(StateReady)
	at := h.takePrompt()
	h.must(StreamTurnStart{Claim: h.token})
	if v := h.m.View(); v.State != StateWorking || !v.holds(at) {
		t.Fatalf("control: in its turn the claim is %s and holds %s = %v, want it working there", v.State, at, v.holds(at))
	}
	dead := h.locator()
	during := make(chan bool, 1)
	h.rt.HoldSuspend(func(loc runtime.Locator) {
		if loc != dead {
			return
		}
		select {
		case during <- h.m.View().holds(at):
		default:
		}
	})
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}); err != nil {
		t.Fatalf("the report of the process gone: %v", err)
	}
	h.settle(h.m)
	if v := h.m.View(); v.State != StateFailed {
		t.Fatalf("control: the death that spends the last death left the claim %s, want failed", v.State)
	}
	select {
	case held := <-during:
		if held {
			t.Fatalf("while the failure's stop of the process the runtime had found gone ran, the claim held %s", at)
		}
	default:
		t.Fatal("control: the failure made no stop of the process found gone")
	}
	if v := h.m.View(); v.holds(at) || released.Load() != 1 {
		t.Fatalf("after the failure over the process found gone the claim holds %s = %v and woke the issue %d times, want it free and woken once",
			at, v.holds(at), released.Load())
	}
}
