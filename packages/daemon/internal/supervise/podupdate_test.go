package supervise

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	testRoundPod = "9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22"
	testOtherPod = "4b8e1d60-3c92-4f7a-ae15-8d0c2b5f6a34"
	testRound    = PodRoundPrefix + testRoundPod
	testReasons  = "image"
)

func updateHarness(t *testing.T, contract int) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.PluginContract = contract
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func (h *harness) openUpdate(round, reasons string) {
	h.t.Helper()
	h.must(PodUpdateOpen{Claim: h.token, Round: round, Reasons: reasons})
}

// asked round with a task and sent it as a prompt on the worker stream: a delivery under an id of
// the round's own (updateTaskID), UpdateTaskedAt stamped as that daemon stamped it when it queued
// the task (markAsked), and the delivery marked read and put to the agent. This daemon queues no
// such task and sends none (sendPending drops it). The deploy then replaces the daemon (restart),
// so the claim comes back holding the ask pending and unconfirmed, with no publication of it
// standing: no Envoy message carried it, so no card the agent takes names it, and no turn takes
// it. The claim is in round already, ready or idle.
func (h *harness) leftAsk(round string) Delivery {
	h.t.Helper()
	return h.olderDaemonsAsk(round, true)
}

// takenAsk is leftAsk for an ask whose turn the older daemon saw start: the agent's turn runs,
// and that daemon recorded the ask confirmed by it before the deploy replaced it, so the claim
// comes back working that turn, holding the ask taken, and the end of the turn retires it.
func (h *harness) takenAsk(round string) Delivery {
	h.t.Helper()
	if h.state() != StateWorking {
		h.must(StreamTurnStart{Claim: h.token})
	}
	return h.olderDaemonsAsk(round, true, func(ask *Delivery) { ask.ConfirmedAt = h.clock.Now() })
}

func (h *harness) unsentAsk(round string) Delivery {
	h.t.Helper()
	return h.olderDaemonsAsk(round, false)
}

// the confirmation of the turn it saw start (takenAsk).
func (h *harness) olderDaemonsAsk(round string, sent bool, set ...func(*Delivery)) Delivery {
	h.t.Helper()
	h.markAsked(round)
	ask := Delivery{ID: updateTaskID(round), Task: UpdateTask(round, testReasons, epoch.Add(time.Hour)),
		QueuedAt: h.clock.Now()}
	if sent {
		ask.DeliveredAt, ask.Prompted = h.clock.Now(), true
	}
	for _, change := range set {
		change(&ask)
	}
	if err := h.store.PutDelivery(h.ctx, h.token, ask); err != nil {
		h.t.Fatalf("store the older daemon's ask of %s: %v", round, err)
	}
	h.deps = h.m.deps
	h.restart()
	if p := h.claim().Pending; p == nil || p.ID != ask.ID {
		h.t.Fatalf("the restored claim holds %+v, want the older daemon's ask %s", p, ask.ID)
	}
	return ask
}

// carriesAsk is whether a publish carries ask or any other ask of an update round: an update
func carriesAsk(p handedTask, ask Delivery) bool {
	_, asks := updateRoundOf(p.DeliveryID)
	return asks || strings.Contains(p.Message, ask.Task)
}

func asksRound(id, round string) bool { return updatesRound(&Delivery{ID: id}, round) }

func updateTaskID(round string) string { return updateTaskPrefix + round + ":" + rand.Text() }

func (h *harness) signalUpdate(head string) {
	h.t.Helper()
	h.signalUpdateFor(h.claim().UpdateRound, head)
}

func (h *harness) signalUpdateFor(round, head string) {
	h.t.Helper()
	h.must(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: round, Head: head})
}

func (h *harness) wantRound(want string) Claim {
	h.t.Helper()
	c := h.claim()
	if c.UpdateRound != want {
		h.t.Fatalf("UpdateRound = %q, want %q", c.UpdateRound, want)
	}
	return c
}

func podProcess(pod string, generation uint64) runtime.Locator {
	return runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: testToken, Incarnation: runtime.SandboxIncarnation(pod, generation),
		Sandbox: &runtime.SandboxLocator{
			Namespace: "legion", Name: "legion-legion-209", PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: generation,
		},
	}
}

func (h *harness) inPod(pod string) {
	h.t.Helper()
	h.rt.ScriptSpawn(fake.SpawnResult{Locator: podProcess(pod, 1)})
	h.reach(StateReady)
}

func (h *harness) diesIntoPod(pod string) {
	h.t.Helper()
	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(pod, 1)})
	h.observe(runtime.Gone)
	h.relaunched()
	if got := h.locator().Sandbox.PodUID; got != pod {
		h.t.Fatalf("the relaunched claim runs in pod %q, want %q", got, pod)
	}
}

func TestPodUpdateOpensARoundAndSendsTheWorkerNothing(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)

	h.openUpdate(testRound, testReasons)

	h.wantState(StateReady)
	c := h.wantRound(testRound)
	if c.UpdateReasons != testReasons {
		t.Errorf("UpdateReasons = %q, want %q", c.UpdateReasons, testReasons)
	}
	if c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(epoch) {
		t.Errorf("UpdateOpenedAt = %v, want the round's own clock at %v", c.UpdateOpenedAt, epoch)
	}
	if c.UpdateTaskedAt != nil {
		t.Errorf("UpdateTaskedAt = %v, want nil: the sweep has published no ask yet", c.UpdateTaskedAt)
	}
	if c.Pending != nil {
		t.Errorf("pending = %+v, want no task: the round's ask is a message on the role's topic", c.Pending)
	}
	h.wantPrompts(0)
	if stored := h.store.load(h.token); stored.UpdateRound != testRound || stored.UpdateReasons != testReasons {
		t.Errorf("the round was not persisted: stored claim %+v", stored)
	}
}

// The round's terms are fixed when it opens. The sweep posts the same
func TestPodUpdateALaterOpenOfTheSameRoundKeepsTheTermsItOpenedWith(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	settled := len(h.store.history())

	h.advance(time.Minute)
	h.openUpdate(testRound, testReasons+", resources")
	h.openUpdate(testRound, testReasons)

	c := h.wantRound(testRound)
	if c.UpdateReasons != testReasons {
		t.Errorf("UpdateReasons = %q, want the %q the round opened with", c.UpdateReasons, testReasons)
	}
	if c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(epoch) {
		t.Errorf("UpdateOpenedAt = %v, want the first post's %v", c.UpdateOpenedAt, epoch)
	}
	if got := len(h.store.history()); got != settled {
		t.Errorf("two later posts of the open round wrote the claim %d times, want none", got-settled)
	}
	if stored := h.store.load(h.token); stored.UpdateReasons != testReasons {
		t.Errorf("stored reasons = %q, want the %q the round opened with", stored.UpdateReasons, testReasons)
	}
	h.wantPrompts(0)
}

// again (PodUpdateOpen.Restate), so they carry the marker of a drift that
func TestPodUpdateARestateWritesTheOpenRoundsReasonsAgain(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	settled := len(h.store.history())
	marked := runtime.BreakingDrift + testReasons

	h.advance(time.Minute)
	h.must(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: marked, Restate: true})
	h.must(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: marked, Restate: true})

	c := h.wantRound(testRound)
	if c.UpdateReasons != marked {
		t.Errorf("UpdateReasons = %q, want them written again as %q", c.UpdateReasons, marked)
	}
	if c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(epoch) {
		t.Errorf("UpdateOpenedAt = %v, want the first post's %v: a restate keeps the round's clock", c.UpdateOpenedAt, epoch)
	}
	if got := len(h.store.history()); got != settled+1 {
		t.Errorf("two restates of the open round wrote the claim %d times, want once", got-settled)
	}
	if stored := h.store.load(h.token); stored.UpdateReasons != marked {
		t.Errorf("stored reasons = %q, want %q", stored.UpdateReasons, marked)
	}
	h.wantPrompts(0)

	h.must(PodUpdateOpen{Claim: h.token, Round: "pod:another", Reasons: marked, Restate: true})
	if c := h.wantRound(testRound); c.UpdateReasons != marked {
		t.Errorf("a restate of another round moved this claim to round %q for %q, want it left in %q", c.UpdateRound, c.UpdateReasons, testRound)
	}
}

func TestPodUpdateKeepsTheRepositoryItsRoundOpenedWithUntilTheRoundEnds(t *testing.T) {
	t.Parallel()
	const second = "pod:1f0b4c8d-7e21-4a55-8c3b-9d2e6f0a4b13"
	const third = "pod:6a2d9e14-0b57-4c83-b1f6-3e8a5c7d2f90"
	built := ghrepo.MustParse("acme/widgets")
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)

	h.must(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: testReasons, Repository: built})
	settled := len(h.store.history())
	h.must(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: testReasons, Repository: ghrepo.MustParse("zeta/tools")})
	h.openUpdate(testRound, testReasons)

	if c := h.wantRound(testRound); c.UpdateRepository != built {
		t.Errorf("UpdateRepository = %q, want %q, the repository the round opened with", c.UpdateRepository, built)
	}
	if stored := h.store.load(h.token); stored.UpdateRepository != built {
		t.Errorf("stored repository = %q, want %q", stored.UpdateRepository, built)
	}
	if got := len(h.store.history()); got != settled {
		t.Errorf("two later posts of the open round wrote the claim %d times, want none", got-settled)
	}

	h.openUpdate(second, testReasons)
	if c := h.wantRound(second); !c.UpdateRepository.IsZero() {
		t.Errorf("the round that replaced it records the repository %q, want none: its post carried none", c.UpdateRepository)
	}

	h.must(PodUpdateOpen{Claim: h.token, Round: third, Reasons: testReasons, Repository: built})
	h.must(PodUpdateEnded{Claim: h.token, Round: third})
	if c := h.wantRound(""); !c.UpdateRepository.IsZero() {
		t.Errorf("the claim after the round's end records the repository %q, want none", c.UpdateRepository)
	}
	if stored := h.store.load(h.token); !stored.UpdateRepository.IsZero() {
		t.Errorf("the stored claim after the round's end records the repository %q, want none", stored.UpdateRepository)
	}
}

func TestPodUpdateLeavesTheTaskAWorkingClaimHolds(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	own := h.wantPrompts(1)[0]

	h.openUpdate(testRound, testReasons)
	h.must(StreamTurnEnd{Claim: h.token})
	h.openUpdate(testRound, testReasons)

	h.wantRound(testRound)
	h.wantPrompts(1)
	if p := h.claim().Pending; p != nil && p.ID != own.DeliveryID {
		t.Fatalf("pending = %+v, want nothing but the worker's own task %q", p, own.DeliveryID)
	}
}

// round ends at its bound whether or not the role answers.
func TestPodUpdateRecordsTheRoundOnASuspendedClaimAndRevivesNothing(t *testing.T) {
	t.Parallel()
	for _, by := range []SuspendSource{SuspendedByDaemon, SuspendedByOperator} {
		t.Run(string(by), func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateIdle)
			h.must(RequestSuspend{Claim: h.token, By: by})
			h.wantState(StateSuspended)
			sent := len(h.prompts())

			h.openUpdate(testRound, testReasons)

			h.wantState(StateSuspended)
			h.wantCalls("Resume", 0)
			h.wantPrompts(sent)
			if c := h.wantRound(testRound); c.Pending != nil || c.UpdateTaskedAt != nil {
				t.Errorf("the suspended claim = %+v, want the round recorded and no task queued for it", c)
			}
		})
	}
}

type askPublisher struct {
	delivered bool
	err       error
	calls     int
}

func (p *askPublisher) publish(context.Context) (bool, error) {
	p.calls++
	return p.delivered, p.err
}

func (h *harness) markAsked(round string) {
	h.t.Helper()
	reached := &askPublisher{delivered: true}
	if outcome, err := h.m.PublishUpdateAsk(h.ctx, round, reached.publish); err != nil || outcome != UpdateAskDelivered {
		h.t.Fatalf("the ask of %s reaching the claim's session = %v, %v; want it delivered and marked", round, outcome, err)
	}
}

// A claim is asked its round once an ask reached a session, and the mark is written where the
// publish is (PublishUpdateAsk).
func TestPodUpdatePublishUpdateAskMarksOnlyAnAskThatReachedASession(t *testing.T) {
	t.Parallel()
	t.Run("a delivered ask marks the claim once, and a later ask of the round publishes nothing", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		h.advance(time.Minute)
		reached := &askPublisher{delivered: true}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskDelivered {
			t.Fatalf("the ask = %v, %v; want it delivered", outcome, err)
		}
		at := h.clock.Now()
		if c := h.claim(); c.UpdateTaskedAt == nil || !c.UpdateTaskedAt.Equal(at) {
			t.Fatalf("UpdateTaskedAt = %v, want the delivery's clock at %v", c.UpdateTaskedAt, at)
		}
		if stored := h.store.load(h.token); stored.UpdateTaskedAt == nil || !stored.UpdateTaskedAt.Equal(at) {
			t.Fatalf("stored UpdateTaskedAt = %v, want the mark at %v: the sweep reads the claims the store holds", stored.UpdateTaskedAt, at)
		}

		h.advance(time.Minute)
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskAlreadyDelivered {
			t.Fatalf("a second ask of the round = %v, %v; want it refused as already delivered", outcome, err)
		}
		if reached.calls != 1 {
			t.Fatalf("the ask was published %d times, want once", reached.calls)
		}
		if c := h.claim(); !c.UpdateTaskedAt.Equal(at) {
			t.Errorf("UpdateTaskedAt = %v after the second ask, want the first delivery's %v", c.UpdateTaskedAt, at)
		}
		h.wantPrompts(0)
	})

	t.Run("an ask no session took marks nothing, and the next ask publishes again", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		unheld := &askPublisher{}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, unheld.publish); err != nil || outcome != UpdateAskUndelivered {
			t.Fatalf("the ask no session took = %v, %v; want it undelivered", outcome, err)
		}
		if c, stored := h.claim(), h.store.load(h.token); c.UpdateTaskedAt != nil || stored.UpdateTaskedAt != nil {
			t.Fatalf("UpdateTaskedAt = %v, stored %v; want no mark: the ask reached nobody", c.UpdateTaskedAt, stored.UpdateTaskedAt)
		}
		h.markAsked(testRound)
	})

	t.Run("a round the claim is not in is published nothing", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		reached := &askPublisher{delivered: true}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, PodRound(testOtherPod), reached.publish); err != nil || outcome != UpdateAskOutOfRound {
			t.Fatalf("the ask of another round = %v, %v; want it refused as out of the claim's round", outcome, err)
		}
		if reached.calls != 0 || h.claim().UpdateTaskedAt != nil {
			t.Fatalf("the ask of another round published %d times and marked %v, want neither", reached.calls, h.claim().UpdateTaskedAt)
		}
	})

	t.Run("a claim that has answered its round is published nothing and marked nothing", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		h.signalUpdate("c0ffee")
		reached := &askPublisher{delivered: true}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskAnswered {
			t.Fatalf("the ask to a claim that answered = %v, %v; want UpdateAskAnswered", outcome, err)
		}
		if c, stored := h.claim(), h.store.load(h.token); reached.calls != 0 || c.UpdateTaskedAt != nil || stored.UpdateTaskedAt != nil {
			t.Fatalf("the ask to a claim that answered published %d times and marked %v, stored %v; want neither", reached.calls, c.UpdateTaskedAt, stored.UpdateTaskedAt)
		}
	})

	t.Run("a publish that fails marks nothing and answers the publisher's error", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		failing := &askPublisher{err: errBoom}
		if _, err := h.m.PublishUpdateAsk(h.ctx, testRound, failing.publish); !errors.Is(err, errBoom) {
			t.Fatalf("the failed publish = %v, want the publisher's error", err)
		}
		if c := h.claim(); c.UpdateTaskedAt != nil {
			t.Fatalf("UpdateTaskedAt = %v after a failed publish, want no mark", c.UpdateTaskedAt)
		}
	})

	t.Run("a mark the store does not take is written by the next ask, which publishes nothing", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		reached := &askPublisher{delivered: true}
		h.store.fail("PutClaim", errBoom)
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); !errors.Is(err, errBoom) || outcome != UpdateAskDelivered {
			t.Fatalf("the delivered ask over a failing write = %v, %v; want it delivered, with the store's error", outcome, err)
		}
		if c, stored := h.claim(), h.store.load(h.token); c.UpdateTaskedAt == nil || stored.UpdateTaskedAt != nil {
			t.Fatalf("UpdateTaskedAt = %v, stored %v; want the mark in memory and the write owed", c.UpdateTaskedAt, stored.UpdateTaskedAt)
		}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err == nil || outcome != UpdateAskAlreadyDelivered {
			t.Fatalf("the next ask while the write stays owed = %v, %v; want it refused as already delivered, with an error that keeps the row", outcome, err)
		}

		h.store.fail("PutClaim", nil)
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskAlreadyDelivered {
			t.Fatalf("the next ask once the store answers = %v, %v; want it refused as already delivered", outcome, err)
		}
		if stored := h.store.load(h.token); stored.UpdateTaskedAt == nil {
			t.Fatalf("stored UpdateTaskedAt = nil, want the owed mark written")
		}
		if reached.calls != 1 {
			t.Fatalf("the ask was published %d times, want once: the owed mark is no reason to publish again", reached.calls)
		}
	})
}

// waiting would hold that lane behind a relaunch for minutes.
func TestPodUpdatePublishUpdateAskWaitsForNoLock(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	reached := &askPublisher{delivered: true}

	h.m.mu.Lock()
	if h.m.Deciding() != nil {
		h.m.mu.Unlock()
		t.Fatal("the machine decides something; want the lock held by no decision")
	}
	done := make(chan error, 1)
	go func() {
		_, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish)
		done <- err
	}()
	select {
	case err := <-done:
		h.m.mu.Unlock()
		if !errors.Is(err, ErrMachineBusy) {
			t.Fatalf("the ask over a held lock = %v, want ErrMachineBusy", err)
		}
	case <-time.After(10 * time.Second):
		h.m.mu.Unlock()
		testwait.Receive(t, "the ask, which waited for the held lock, to return once the lock is free", done)
		t.Fatal("the ask over a held lock did not return: it waited for the lock")
	}
	if reached.calls != 0 || h.claim().UpdateTaskedAt != nil {
		t.Fatalf("the ask over a held lock published %d times and marked %v, want neither", reached.calls, h.claim().UpdateTaskedAt)
	}

	h.markAsked(testRound)
}

// An ask of the round to a claim the daemon suspended publishes nothing and marks nothing: the
// outbox's row ends at UpdateAskSuspended before the publish.
// The control is the operator's suspension, which the round still asks: its ask is published as
// before, and the claim is marked asked.
func TestPublishUpdateAskPublishesNothingToAClaimTheDaemonSuspended(t *testing.T) {
	t.Parallel()
	suspend := func(h *harness, by SuspendSource) {
		h.t.Helper()
		switch by {
		case SuspendedByOperator, SuspendedByDaemon, SuspendedByReleased, SuspendedByProjectRelease:
			h.must(RequestSuspend{Claim: h.token, By: by})
		default:
			h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon})
			c := h.claim()
			c.SuspendedBy = by
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				h.t.Fatal(err)
			}
			h.restart()
		}
		if c := h.claim(); c.State != StateSuspended || c.SuspendedBy != by {
			h.t.Fatalf("the claim is %s, suspended by %q, want it suspended by %q", c.State, c.SuspendedBy, by)
		}
	}
	for _, by := range []SuspendSource{SuspendedByDaemon, SuspendedByExit, SuspendedByReleased, SuspendedByUnknown, SuspendedByProjectRelease} {
		t.Run(string(by), func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateIdle)
			suspend(h, by)
			h.openUpdate(testRound, testReasons)
			h.wantRound(testRound)

			reached := &askPublisher{delivered: true}
			if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskSuspended {
				t.Fatalf("the ask to a claim suspended by %s = %v, %v; want UpdateAskSuspended", by, outcome, err)
			}
			if reached.calls != 0 {
				t.Fatalf("the ask to a claim suspended by %s was published %d times, want none", by, reached.calls)
			}
			if c, stored := h.claim(), h.store.load(h.token); c.UpdateTaskedAt != nil || stored.UpdateTaskedAt != nil {
				t.Fatalf("UpdateTaskedAt = %v, stored %v; want no mark: no ask reached the claim", c.UpdateTaskedAt, stored.UpdateTaskedAt)
			}
			h.wantState(StateSuspended)
		})
	}

	t.Run(string(SuspendedByOperator), func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateIdle)
		suspend(h, SuspendedByOperator)
		h.openUpdate(testRound, testReasons)
		h.wantRound(testRound)

		reached := &askPublisher{delivered: true}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskDelivered {
			t.Fatalf("the ask to a claim the operator suspended = %v, %v; want it delivered", outcome, err)
		}
		if reached.calls != 1 {
			t.Fatalf("the ask to a claim the operator suspended was published %d times, want once", reached.calls)
		}
		if stored := h.store.load(h.token); stored.UpdateTaskedAt == nil {
			t.Fatal("stored UpdateTaskedAt = nil, want the ask marked")
		}
	})
}

// never sent: no update task is sent for a round. That daemon queued
// m.claim.LeftPodRound(round))`): the end of the turn then sends the ask, and a publish carries it.
func TestPodUpdateTheEndOfTheTurnOfAnOlderDaemonsAskIsNoAnswer(t *testing.T) {
	t.Parallel()
	const next = "review the pull request"
	for _, contract := range []int{PodUpdateContract - 1, PodUpdateContract} {
		t.Run("at contract "+strconv.Itoa(contract), func(t *testing.T) {
			h := updateHarness(t, contract)
			h.reach(StateReady)
			h.m.deps.PluginContract = PodUpdateContract
			h.openUpdate(testRound, testReasons)
			h.must(StreamTurnStart{Claim: h.token})
			ask := h.unsentAsk(testRound)
			if daemon, plugin := h.m.deps.PluginContract, h.claim().PluginContract; daemon != PodUpdateContract || plugin != contract {
				t.Fatalf("the daemon speaks contract %d and the claim's plugin %d, want %d and %d",
					daemon, plugin, PodUpdateContract, contract)
			}
			h.wantState(StateWorking)
			h.wantPrompts(0)

			h.must(StreamTurnEnd{Claim: h.token})

			for _, p := range h.prompts() {
				if carriesAsk(p, ask) {
					t.Fatalf("prompt %+v carries the older daemon's ask %s, want it dropped and never sent", p, ask.ID)
				}
			}
			c := h.wantRound(testRound)
			if c.Pending != nil {
				t.Fatalf("pending = %+v, want the older daemon's ask dropped at the end of the turn", c.Pending)
			}
			if d, held := h.store.delivery(h.token); held {
				t.Errorf("the store still holds %+v, want the older daemon's ask deleted", d)
			}
			if c.UpdateSignalledAt != nil {
				t.Fatalf("UpdateSignalledAt = %v after the turn ended with no call, want nil: the end of a turn is no answer", c.UpdateSignalledAt)
			}
			if stored := h.store.load(h.token); stored.UpdateSignalledAt != nil {
				t.Errorf("stored claim = %+v, want no answer written for the end of a turn", stored)
			}

			h.must(RequestDeliver{Claim: h.token, Task: next})
			if sent := h.wantPrompts(1)[0]; sent.Message != next {
				t.Errorf("the prompt after the turn = %q, want the next task", sent.Message)
			}
		})
	}
}

// claim is still in. The role gets the round's Envoy ask instead, which
// the sweep publishes and this machine does not. The one task the resume publishes is the daemon's
// own delivery of what the operator's suspension ended: the drop leaves
// m.claim.LeftPodRound(round))`): the resume then sends the ask, and a publish carries it.
func TestPodUpdateAnOperatorsSuspendedClaimDropsTheOlderDaemonsAskAtItsResume(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	sent := len(h.prompts())
	h.openUpdate(testRound, testReasons)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.wantState(StateSuspended)
	ask := h.unsentAsk(testRound)
	if c := h.claim(); c.State != StateSuspended || c.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the restored claim is %s, suspended by %q, want it suspended by the operator", c.State, c.SuspendedBy)
	}

	h.openUpdate(testRound, testReasons)
	h.wantState(StateSuspended)
	h.wantCalls("Resume", 0)
	h.wantPrompts(sent)
	if p := h.claim().Pending; p == nil || p.ID != ask.ID {
		t.Fatalf("pending = %+v while the operator's suspension stands, want the older daemon's ask %s held unsent", p, ask.ID)
	}

	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.relaunched()

	prompts := h.wantPrompts(sent + 1)
	for _, p := range prompts {
		if carriesAsk(p, ask) {
			t.Fatalf("prompt %+v carries the older daemon's ask %s, want it dropped at the resume and never sent", p, ask.ID)
		}
	}
	if told := prompts[sent]; !relaunchTask(told.DeliveryID) {
		t.Fatalf("the prompt at the resume is %+v, want the daemon's own delivery of what the suspension ended", told)
	}
	c := h.wantRound(testRound)
	if HoldsTask(c.Pending) {
		t.Fatalf("pending = %+v after the resume, want the older daemon's ask dropped", c.Pending)
	}
	if d, held := h.store.delivery(h.token); held && HoldsTask(&d) {
		t.Errorf("the store still holds %+v, want the older daemon's ask deleted", d)
	}
}

// process (answeredOpenRound). The round's end releases it.
func TestPodUpdateHoldsTheNextTaskUntilTheRoundEnds(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")

	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})

	h.wantPrompts(0)
	h.wantState(StateReady)
	if got := h.pending().Task; got != "review the pull request" {
		t.Fatalf("pending task = %q, want the held next task", got)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	released := h.wantPrompts(1)[0]
	if released.Message != "review the pull request" {
		t.Errorf("the task after the round = %q, want the held one", released.Message)
	}
	c := h.wantRound("")
	if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil ||
		c.UpdateSignalledAt != nil || c.UpdateHead != "" || c.UpdateToldAt != nil {
		t.Errorf("claim after the round ended = %+v, want every update field cleared", c)
	}
	h.wantCalls("Resume", 0)
}

func TestPodUpdateANewRoundSendsTheTaskTheAnsweredRoundHeld(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.wantPrompts(0)

	h.openUpdate(PodRound(testOtherPod), testReasons)

	c := h.wantRound(PodRound(testOtherPod))
	if c.UpdateSignalledAt != nil {
		t.Fatalf("UpdateSignalledAt = %v in the new round, want the old round's answer gone with it", c.UpdateSignalledAt)
	}
	if sent := h.wantPrompts(1)[0]; sent.Message != task {
		t.Errorf("the prompt after the switch = %q, want the task the old round's answer held, %q", sent.Message, task)
	}
}

// A task the open round holds is no turn's task, after a daemon restart too. A turn takes no
// task: only the agent's card of a publication of it does, and nobody published a task the round
// holds. So a turn of any kind after the restart leaves it pending and unconfirmed, its run
// unserved, where a turn taken as that task's would confirm it and its end retire it, and the
// worker would never read it at all.
// The notice's turn leaves the worker's answer standing, so the round
func TestPodUpdateARestartLeavesTheHeldTaskToNoTurnButItsOwn(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: h.token, Task: task, Generation: 7})
	h.wantPrompts(0)

	h.restart()

	h.must(StreamTurnStart{Claim: h.token})

	p := h.claim().Pending
	if p == nil || p.Task != task {
		t.Fatalf("pending during the notice's turn = %+v, want the held task %q", p, task)
	}
	if !p.ConfirmedAt.IsZero() {
		t.Fatalf("the notice's turn was taken as the held task's: %+v; no daemon ever sent that task", p)
	}
	if c := h.claim(); c.UpdateSignalledAt == nil || !c.openRoundHoldsTask() {
		t.Fatalf("during the notice's turn the claim = %+v, want its answer standing and the task held", c)
	}
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("during the notice's turn the claim serves run %d, want none: the round holds the task that carries run 7", run)
	}

	h.must(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(0)

	p = h.claim().Pending
	if p == nil || p.Task != task {
		t.Fatalf("pending after the notice's turn = %+v, want the held task %q, which that turn never had", p, task)
	}
	if !p.ConfirmedAt.IsZero() {
		t.Fatalf("the held task is confirmed after a turn that was not its own: %+v", p)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantRound("")
	sent := h.prompts()
	if len(sent) != 1 || sent[0].Message != task {
		t.Fatalf("prompts = %+v, want the held task, once", sent)
	}
}

func TestUpdateTaskComposesRoundReasonsAndUTCDeadline(t *testing.T) {
	t.Parallel()
	const round = "round-marker"
	const reason = `reason-marker "quoted"`
	endsAt := time.Date(2026, 11, 13, 14, 30, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	breakingReason := runtime.BreakingDrift + reason
	ordinary := UpdateTask(round, reason, endsAt)
	breaking := UpdateTask(round, breakingReason, endsAt)
	for _, tc := range []struct {
		name, reasons, text string
	}{
		{name: "ordinary", reasons: reason, text: ordinary},
		{name: "breaking", reasons: breakingReason, text: breaking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, marker := range []string{round, tc.reasons, endsAt.UTC().Format(time.RFC3339)} {
				if !strings.Contains(tc.text, marker) {
					t.Errorf("the composed %s task lacks input %q:\n%s", tc.name, marker, tc.text)
				}
			}
			if strings.Contains(tc.text, "%!") {
				t.Errorf("the composed %s task contains a formatting error:\n%s", tc.name, tc.text)
			}
		})
	}
	if strings.ReplaceAll(ordinary, reason, "<reasons>") == strings.ReplaceAll(breaking, breakingReason, "<reasons>") {
		t.Fatal("ordinary and breaking drifts compose the same task after normalizing their reasons")
	}
}

func TestPodUpdateRelaunchesAStalePluginAtOnce(t *testing.T) {
	t.Parallel()
	for _, contract := range []int{PodUpdateContract - 1, PodUpdateContract} {
		t.Run("at contract "+strconv.Itoa(contract), func(t *testing.T) {
			h := updateHarness(t, contract)
			h.reach(StateReady)
			h.m.deps.PluginContract = PodUpdateContract + 1

			h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

			h.wantState(StateLaunching)
			h.wantCalls("Resume", 1)
			h.wantPrompts(0)
			c := h.wantRound("")
			if c.PluginRelaunchFor != PodUpdateContract+1 {
				t.Errorf("PluginRelaunchFor = %d, want %d", c.PluginRelaunchFor, PodUpdateContract+1)
			}
		})
	}
}

func TestPodUpdateRelaunchesAStaleRegistrationAtOnce(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.m.deps.PluginContract = PodUpdateContract + 1
	h.m.deps.PluginRelaunchable = true

	err := h.handle(RequestRegister{
		Claim:          h.token,
		Generation:     h.generation(),
		Session:        session,
		SessionFile:    sessionFile,
		CapabilityHash: []byte("capability"),
		PluginContract: PodUpdateContract,
	})

	if err == nil {
		t.Fatal("the stale registration was accepted, want the refusal that names both contracts")
	}
	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	h.wantPrompts(0)
	c := h.wantRound("")
	if c.PluginRelaunchFor != PodUpdateContract+1 {
		t.Errorf("PluginRelaunchFor = %d, want %d", c.PluginRelaunchFor, PodUpdateContract+1)
	}
}

func TestPodUpdateRecordsTheRoundOnAClaimWithNoAgent(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateQueued, StateLaunching, StateShimConnected} {
		t.Run(string(state), func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(state)

			h.openUpdate(testRound, testReasons)

			h.wantState(state)
			h.wantPrompts(0)
			if c := h.wantRound(testRound); c.UpdateTaskedAt != nil {
				t.Errorf("UpdateTaskedAt = %v, want nil: no agent has registered", c.UpdateTaskedAt)
			}
		})
	}
}

func TestPodUpdateSignalIsFenced(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)

	err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: "ses_intruder", Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, claim.SameAgentRefusal) {
		t.Errorf("ready_for_update as another session returned %v, want the same-agent refusal", err)
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the refused signal = %+v, want the round still waiting for its answer", c)
	}

	h.observe(runtime.Gone)
	h.wantState(StateLaunching)

	err = h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation() - 1, Session: session, Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, claim.StaleGeneration) {
		t.Errorf("ready_for_update at the superseded generation returned %v, want the stale-generation refusal", err)
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the stale signal = %+v, want the round still waiting for its answer", c)
	}
}

func TestPodUpdateARetiredClaimLeavesNoRoundBehind(t *testing.T) {
	t.Parallel()
	for name, retire := range map[string]func(*harness){
		"the agent reports its exit": func(h *harness) { h.exit() },
		"the workflow stops it":      func(h *harness) { h.must(RequestStop{Claim: h.token, By: SuspendedByOperator}) },
	} {
		t.Run(name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateIdle)
			h.openUpdate(testRound, testReasons)
			h.signalUpdate("c0ffee")
			h.wantRound(testRound)

			retire(h)

			h.wantState(StateRetired)
			c := h.wantRound("")
			if c.UpdateSignalledAt != nil || c.UpdateHead != "" || c.UpdateOpenedAt != nil ||
				c.UpdateTaskedAt != nil || c.UpdateReasons != "" {
				t.Errorf("retired claim = %+v, want every update field cleared with the round", c)
			}
			stored := h.store.load(h.token)
			if stored.UpdateRound != "" || stored.UpdateSignalledAt != nil || stored.UpdateHead != "" {
				t.Errorf("stored claim = %+v, want the round cleared in the store too", stored)
			}
		})
	}
}

func TestPodUpdateEndedOnAFailedClaimClearsTheRoundAndSendsNothing(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	for death := 1; death < testLimits().LaunchFailures; death++ {
		h.observe(runtime.Gone)
		h.relaunched()
	}
	h.observe(runtime.Gone)
	h.wantState(StateFailed)
	h.wantRound(testRound)
	sent := len(h.prompts())

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantState(StateFailed)
	h.wantPrompts(sent)
	c := h.wantRound("")
	if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil {
		t.Errorf("failed claim after the round ended = %+v, want every update field cleared", c)
	}
	if stored := h.store.load(h.token); stored.UpdateRound != "" || stored.State != StateFailed {
		t.Errorf("stored claim = %+v, want the round cleared and the claim still failed", stored)
	}
}

// An answer stands for its round through every turn after it. An
func TestPodUpdateAnAnswerStandsThroughATurnTheDaemonDidNotPrompt(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.markAsked(testRound)
	h.signalUpdate("c0ffee")
	answered := h.claim().UpdateSignalledAt
	if answered == nil {
		t.Fatalf("claim after the answer = %+v, want the answer recorded", h.claim())
	}
	stands := func(when string, c Claim) {
		t.Helper()
		if c.UpdateSignalledAt == nil || !c.UpdateSignalledAt.Equal(*answered) || c.UpdateHead != "c0ffee" || c.UpdateTaskedAt == nil {
			t.Fatalf("claim %s = %+v, want the answer of %v, its head and the publish mark standing", when, c, *answered)
		}
	}

	h.must(StreamTurnStart{Claim: h.token})

	h.wantState(StateWorking)
	stands("in a turn of the agent's own", h.wantRound(testRound))
	stands("in the store, in that turn", h.store.load(h.token))

	h.openUpdate(testRound, testReasons)
	h.must(StreamTurnEnd{Claim: h.token})

	stands("after that turn ended", h.wantRound(testRound))
	h.wantPrompts(0)
}

// changes nothing of that: the answer stands through the turn, so
func TestPodUpdateATurnTheDaemonDidNotPromptLeavesTheAnsweredClaimsNextTaskHeld(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.wantPrompts(0)

	h.must(StreamTurnStart{Claim: h.token})

	if c := h.claim(); c.UpdateSignalledAt == nil {
		t.Fatal("the turn the daemon did not prompt took the answer back")
	}
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending = %+v, want the next task held and unconfirmed", p)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(0)
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after that turn ended = %+v, want the next task still held", p)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	if released := h.wantPrompts(1)[0]; released.Message != task {
		t.Errorf("the task after the round = %q, want the held one", released.Message)
	}
}

func TestPodUpdateAnEndedRoundLeavesNoTaskPending(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	if got := h.pending().ID; !asksRound(got, testRound) {
		t.Fatalf("pending delivery = %q, want the older daemon's ask of the round %q", got, testRound)
	}
	h.conns.Remove(h.token)

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantRound("")
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the ask nobody read taken back with the round", p)
	}
	if d, held := h.store.delivery(h.token); held {
		t.Errorf("the store still holds %+v, want the ended round's ask deleted", d)
	}

	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})
	if got := h.pending().Task; got != "review the pull request" {
		t.Errorf("pending task = %q, want the next phase's", got)
	}
}

func TestPodUpdateANewRoundReplacesTheEarlierRoundsUnreadAsk(t *testing.T) {
	t.Parallel()
	const second = "pod:1f0b4c8d-7e21-4a55-8c3b-9d2e6f0a4b13"
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	sent := len(h.prompts())
	h.conns.Remove(h.token)

	h.openUpdate(second, "image, resources")

	c := h.wantRound(second)
	if c.UpdateOpenedAt == nil || c.UpdateReasons != "image, resources" {
		t.Fatalf("claim in the second round = %+v, want it opened with its own reasons", c)
	}
	if c.UpdateTaskedAt != nil {
		t.Errorf("UpdateTaskedAt = %v, want nil: the sweep has not asked the second round yet", c.UpdateTaskedAt)
	}
	if c.Pending != nil {
		t.Fatalf("pending = %+v, want the first round's unread ask taken back", c.Pending)
	}
	h.wantPrompts(sent)
}

func TestPodUpdateRelaunchesTheControllersStalePluginAtOnce(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.deps.PluginContract = PodUpdateContract
	c := queuedClaim()
	c.Token, c.Role, c.Issue, c.Tree = claim.ControllerToken("legion"), claim.RoleController, "", ""
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.m.deps.PluginContract = PodUpdateContract + 1

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	h.wantPrompts(0)
	got := h.wantRound("")
	if got.PluginRelaunchFor != PodUpdateContract+1 {
		t.Errorf("PluginRelaunchFor = %d, want the contract the relaunch was made for %d",
			got.PluginRelaunchFor, PodUpdateContract+1)
	}
}

func TestPodUpdateACurrentRegistrationEndsThePluginRound(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	sent := len(h.prompts())
	round := PluginRoundPrefix + strconv.Itoa(PodUpdateContract+1)
	h.openUpdate(round, testReasons)
	// The worker reads the ask in a turn the older daemon saw take it, answers it and ends that
	// turn, which retires the round's own task. The next phase task then arrives while the round
	// holds it back.
	h.takenAsk(round)
	h.wantPrompts(sent)
	h.signalUpdate("c0ffee")
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})
	h.wantPrompts(sent)
	h.m.deps.PluginContract = PodUpdateContract + 1
	h.m.deps.PluginRelaunchable = true

	h.must(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: PodUpdateContract + 1,
	})

	c := h.wantRound("")
	if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil || c.UpdateSignalledAt != nil {
		t.Errorf("claim after the current registration = %+v, want every update field cleared", c)
	}
	if stored := h.store.load(h.token); stored.UpdateRound != "" {
		t.Errorf("stored claim = %+v, want the round cleared in the store too", stored)
	}
	released := h.wantPrompts(sent + 1)[sent]
	if released.Message != "review the pull request" {
		t.Errorf("the task after the registration = %q, want the one the round held back", released.Message)
	}
	h.wantCalls("Resume", 0)
}

// is released (internal/daemon's endPluginRounds). Nothing of this
func TestAPluginRoundAnEarlierDaemonLeftEndsAndReleasesTheTaskItHeld(t *testing.T) {
	t.Parallel()
	const next = "review the pull request"
	round := PluginRoundPrefix + strconv.Itoa(PodUpdateContract+1)
	for _, tc := range []struct {
		name    string
		suspend bool
	}{
		{name: "live"},
		{name: "suspended", suspend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateIdle)
			sent := len(h.prompts())
			h.m.deps.PluginContract = PodUpdateContract + 1
			// The round an earlier daemon opened, answered by the worker in the turn that daemon
			// saw take its ask, and holding the task the claim was handed next: the state this
			// boot finds the claim in.
			h.openUpdate(round, testReasons)
			h.takenAsk(round)
			if daemon, plugin := h.m.deps.PluginContract, h.claim().PluginContract; daemon != PodUpdateContract+1 || plugin != PodUpdateContract {
				t.Fatalf("the daemon speaks contract %d and the claim's plugin %d, want %d and %d",
					daemon, plugin, PodUpdateContract+1, PodUpdateContract)
			}
			h.wantPrompts(sent)
			h.signalUpdate("c0ffee")
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})
			h.wantPrompts(sent)
			if tc.suspend {
				h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
				h.wantState(StateSuspended)
			}

			h.must(PodUpdateEnded{Claim: h.token, Round: round})

			c := h.wantRound("")
			if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil ||
				c.UpdateSignalledAt != nil || c.UpdateHead != "" {
				t.Errorf("the claim after the end = %+v, want every field the round wrote cleared", c)
			}
			if stored := h.store.load(h.token); stored.UpdateRound != "" {
				t.Errorf("the stored claim = %+v, want the round cleared in the store too: a restart must not read it back",
					stored)
			}
			h.wantCalls("Resume", 0)
			if p := h.claim().Pending; p == nil || p.Task != next {
				t.Fatalf("the claim after the end holds %+v, want the task %q the round was holding back", p, next)
			}

			if tc.suspend {
				h.wantPrompts(sent)
				h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
				h.relaunched()
			}

			// of what it may have ended; the live claim's process was
			want := next
			if tc.suspend {
				want = relaunchSentence(h.claim().EndedWork, true) + "\n\n" + next
			}
			if got := h.wantPrompts(sent + 1)[sent]; got.Message != want {
				t.Fatalf("the publish after the end is %+v, want the task %q the round held back", got, want)
			}
		})
	}
}

func TestPodUpdateEndedOnAClaimInNoRoundDecidesNothing(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})
	h.wantRound("")
	writes := len(h.store.history())

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	h.wantCalls("Resume", 0)
	if got := len(h.store.history()); got != writes {
		t.Errorf("the second end wrote the claim %d times, want none: it decides nothing", got-writes)
	}
}

func TestPodUpdateAnAnswerForARoundTheClaimIsNotInIsRefused(t *testing.T) {
	t.Parallel()
	other := PodRound(testOtherPod)
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	writes := len(h.store.history())

	err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: other, Head: "c0ffee"})

	if !errors.Is(err, ErrForeignUpdateRound) {
		t.Fatalf("the answer for another round returned %v, want the foreign-round refusal", err)
	}
	for _, name := range []string{other, testRound} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal %q names neither the round answered nor the round the claim is in; want both, missing %q", err, name)
		}
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the refused answer = %+v, want the round still waiting for an answer of its own", c)
	}
	if got := len(h.store.history()); got != writes {
		t.Errorf("the refused answer wrote the claim %d times, want none", got-writes)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})
	h.wantRound("")

	err = h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, ErrForeignUpdateRound) || !strings.Contains(err.Error(), testRound) {
		t.Fatalf("the answer to a claim in no round returned %v, want the foreign-round refusal naming %q", err, testRound)
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the answer it was asked nothing for = %+v, want nothing of the answer recorded", c)
	}
}

func TestPodUpdateAnAnswerForTheClaimsOwnRoundIsRecorded(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)

	h.signalUpdateFor(testRound, "c0ffee")

	c := h.wantRound(testRound)
	if c.UpdateSignalledAt == nil || !c.UpdateSignalledAt.Equal(epoch) {
		t.Errorf("UpdateSignalledAt = %v, want the answer's own clock at %v", c.UpdateSignalledAt, epoch)
	}
	if c.UpdateHead != "c0ffee" {
		t.Errorf("UpdateHead = %q, want the head the worker reported", c.UpdateHead)
	}
	if stored := h.store.load(h.token); stored.UpdateSignalledAt == nil {
		t.Errorf("the answer was not persisted: stored claim %+v", stored)
	}
}

// restored holding an older daemon's ask: the turn that daemon's prompt started, which that daemon
// recorded as taking the ask (takenAsk); and a turn the daemon sent nothing for, an Envoy notice
// or a person's steer. With the id carried, the daemon has to know nothing about either.
func TestPodUpdateARoundDoesNotTakeTheAnswerOfTheRoundItReplaced(t *testing.T) {
	t.Parallel()
	first := PodRound(testOtherPod)
	for name, turn := range map[string]func(*harness){
		"the turn the older daemon's prompt started": func(h *harness) {
			h.takenAsk(first)
		},
		"a turn the daemon sent nothing for": func(h *harness) {
			h.leftAsk(first)
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(StreamTurnStart{Claim: h.token})
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateReady)
			h.openUpdate(first, testReasons)
			turn(h)
			h.wantPrompts(0)
			h.wantState(StateWorking)

			h.openUpdate(testRound, testReasons)

			c := h.wantRound(testRound)
			if c.UpdateSignalledAt != nil || c.UpdateHead != "" {
				t.Fatalf("claim in the second round = %+v, want the first round's fields left behind with it", c)
			}

			err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: first, Head: "c0ffee"})

			if !errors.Is(err, ErrForeignUpdateRound) || !strings.Contains(err.Error(), first) ||
				!strings.Contains(err.Error(), testRound) {
				t.Fatalf("the answer under the first round's words returned %v, want the refusal naming %q and %q", err, first, testRound)
			}
			if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
				t.Fatalf("claim after the refused answer = %+v, want the second round still waiting for an answer of its own", c)
			}

			h.must(StreamTurnEnd{Claim: h.token})
			h.openUpdate(testRound, testReasons)

			for _, p := range h.prompts() {
				if asksRound(p.DeliveryID, testRound) {
					t.Errorf("prompt %+v asks the second round; want the machine to queue no ask of it", p)
				}
			}
			if c := h.claim(); c.UpdateTaskedAt != nil {
				t.Errorf("UpdateTaskedAt = %v, want nil: the sweep has not published the second round's ask yet", c.UpdateTaskedAt)
			}
			h.signalUpdateFor(testRound, "c0ffee")
			if c := h.claim(); c.UpdateSignalledAt == nil || c.UpdateHead != "c0ffee" {
				t.Errorf("claim after the second round's own answer = %+v, want that answer recorded", c)
			}
		})
	}
}

// prompt started the turn, that daemon recorded the ask taken by it (takenAsk), and the claim's
// process dies in that turn. The relaunch comes up in the round's own pod, so the claim is still
// in the round, and its ready drops the ask rather than send it. The one task the ready publishes
// is the daemon's own delivery of what the death ended: the drop leaves the claim holding nothing
// while that record tells (relaunchAfterDrop).
func TestPodUpdateAnAskKeepsItsRoundWhenADeathTakesItBack(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	ask := h.takenAsk(testRound)
	if p := h.pending(); p.ID != ask.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending = %+v, want the older daemon's ask confirmed by the turn its prompt started", p)
	}
	sent := len(h.prompts())

	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testRoundPod, 1)})
	h.observe(runtime.Gone)

	if taken := h.pending(); taken.ID != ask.ID || !taken.ConfirmedAt.IsZero() || !asksRound(taken.ID, testRound) {
		t.Fatalf("pending = %+v, want the ask %s taken back, still an ask of the round %q", taken, ask.ID, testRound)
	}

	h.relaunched()

	h.wantRound(testRound)
	if c := h.claim(); c.UpdateLeftRound != "" {
		t.Fatalf("the claim left %q, want it still in the round: its process came up in the round's own pod", c.UpdateLeftRound)
	}
	prompts := h.wantPrompts(sent + 1)
	for _, p := range prompts[sent:] {
		if p.DeliveryID == ask.ID {
			t.Fatalf("publish %+v carries the ask again, want it dropped and never sent", p)
		}
	}
	if told := prompts[sent]; !relaunchTask(told.DeliveryID) {
		t.Fatalf("the publish at the relaunch's ready is %+v, want the daemon's own delivery of what the death ended", told)
	}
	if p := h.claim().Pending; HoldsTask(p) {
		t.Fatalf("pending after the relaunch's ready = %+v, want the older daemon's ask dropped", p)
	}
	if d, held := h.store.delivery(h.token); held && HoldsTask(&d) {
		t.Errorf("the store still holds %+v, want the older daemon's ask deleted", d)
	}
}

// holds none of its work. The older daemon's ask here was taken by no card of this daemon's, so
// the turn the worker answers in leaves it pending, and the round's end drops it, as it drops
// every older daemon's ask of the round (dropUpdateTask), so nothing is queued and nothing is
// sent.
func TestPodUpdateARoundThatReplacedThePodTellsItsWorkerNothing(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(0)
	h.must(StreamTurnStart{Claim: h.token})
	h.signalUpdate("c0ffee")
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantRound("")
	h.wantPrompts(0)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending after the round that replaced the pod = %+v, want nothing queued for a worker the launch starts", p)
	}
}

func TestPodUpdateAnUnansweredClaimRelaunchedIntoAnotherPodIsAskedNothingMore(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(0)

	h.diesIntoPod(testOtherPod)

	h.wantPrompts(0)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the older daemon's ask dropped rather than sent in the new pod", p)
	}
	if d, held := h.store.delivery(h.token); held {
		t.Errorf("the store holds %+v, want the older daemon's ask deleted", d)
	}
	if c := h.wantRound(testRound); c.UpdateSignalledAt != nil {
		t.Errorf("claim = %+v, want its part in the round still unanswered", c)
	}

	h.advance(2 * time.Hour)
	h.openUpdate(testRound, testReasons)

	h.wantPrompts(0)
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending = %+v, want no ask of the round in the new pod", p)
	}

	err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, ErrLeftPodRound) {
		t.Fatalf("the answer from the new pod returned %v, want the refusal of a process in another pod", err)
	}
	if !strings.Contains(err.Error(), testRound) {
		t.Errorf("refusal = %q, want it to name the round the claim left, %q", err, testRound)
	}
	if of := PodRound(testOtherPod); strings.Contains(err.Error(), of) {
		t.Errorf("refusal = %q, want it to name no round of the pod the claim came up in, %q", err, of)
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the refused answer = %+v, want nothing of it recorded", c)
	}
}

// The older daemon's ask goes, and the next task the claim is handed goes to its worker. That ask
// ask, pending and unconfirmed, and its next send drops it. The next task is published, and a
// turn of another cause takes nothing of it: only the agent's card of its message does.
func TestPodUpdateTheNextTaskAfterADroppedAskGoesToTheWorker(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(0)

	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 1)})
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); !errors.Is(err, errBoom) {
		t.Fatalf("ready over a failing retirement returned %v, want the store's error", err)
	}
	h.store.fail("RetireDelivery", nil)

	h.restart()
	h.observe(runtime.Alive)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the dead pod's ask dropped in the new pod", p)
	}

	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.must(StreamTurnEnd{Claim: h.token})

	if sent := h.wantPrompts(1)[0]; sent.Message != task {
		t.Errorf("the publish carried %q, want the next task %q", sent.Message, task)
	}
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		t.Errorf("pending = %+v after the turn of another cause ended, want the next task untaken", p)
	}
}

func TestPodUpdateRecordsTheRoundAClaimLeavesAndWhetherItHadAnswered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answers bool
	}{
		{name: "a claim that had not answered the round", answers: false},
		{name: "a claim that had answered the round", answers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			h.leftAsk(testRound)
			h.wantPrompts(0)
			if tc.answers {
				h.must(StreamTurnStart{Claim: h.token})
				h.signalUpdate("c0ffee")
				h.must(StreamTurnEnd{Claim: h.token})
			}

			h.diesIntoPod(testOtherPod)

			c := h.wantRound(testRound)
			if c.UpdateLeftRound != testRound || (c.UpdateSignalledAt != nil) != tc.answers {
				t.Fatalf("the claim in the new pod left %q with answered=%t, want the round %q left with answered=%t",
					c.UpdateLeftRound, c.UpdateSignalledAt != nil, testRound, tc.answers)
			}
			if s := h.store.load(h.token); s.UpdateLeftRound != testRound || (s.UpdateSignalledAt != nil) != tc.answers {
				t.Errorf("the stored claim left %q with answered=%t, want the record durable: a restart reads it from the store alone",
					s.UpdateLeftRound, s.UpdateSignalledAt != nil)
			}
		})
	}
}

func TestPodUpdateRecordsNoLeftRoundWhereNoRoundWasLeft(t *testing.T) {
	t.Parallel()
	t.Run("the claim comes up in its round's own pod", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.inPod(testRoundPod)
		h.openUpdate(testRound, testReasons)
		h.leftAsk(testRound)
		h.wantPrompts(0)

		h.diesIntoPod(testRoundPod)

		if c := h.wantRound(testRound); c.UpdateLeftRound != "" {
			t.Fatalf("the claim back in the round's own pod left %q, want no round left", c.UpdateLeftRound)
		}
	})
	t.Run("the claim is in no round", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.inPod(testRoundPod)

		h.diesIntoPod(testOtherPod)

		if c := h.wantRound(""); c.UpdateLeftRound != "" {
			t.Fatalf("the claim in another pod left %q, want no round left: it was in none", c.UpdateLeftRound)
		}
	})
}

func TestPodUpdateASuspensionKeepsAClaimOutOfTheRoundItLeft(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(0)
	h.diesIntoPod(testOtherPod)

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})

	h.wantState(StateSuspended)
	c := h.claim()
	if c.Locator != nil {
		t.Fatalf("the suspended claim records the process %+v; this test is about the claim whose locator the suspension took", c.Locator)
	}
	if c.UpdateLeftRound != testRound || c.UpdateSignalledAt != nil {
		t.Fatalf("the suspended claim left %q with answered=%t, want the round it left standing unanswered",
			c.UpdateLeftRound, c.UpdateSignalledAt != nil)
	}

	err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, ErrLeftPodRound) {
		t.Fatalf("the late answer after the suspension returned %v, want the refusal of a claim that left the round", err)
	}
	if !strings.Contains(err.Error(), testRound) {
		t.Errorf("refusal = %q, want it to name the round %q the answer carried", err, testRound)
	}
	if c := h.wantRound(testRound); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("the claim after the refused answer = %+v, want nothing of that answer recorded", c)
	}
}

func TestPodUpdateTheRoundsEndClearsTheRoundTheClaimLeft(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(0)
	h.diesIntoPod(testOtherPod)
	if c := h.claim(); c.UpdateLeftRound != testRound {
		t.Fatalf("the claim in the new pod left %q, want the round %q", c.UpdateLeftRound, testRound)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	if c := h.wantRound(""); c.UpdateLeftRound != "" {
		t.Fatalf("the claim after the round ended left %q, want the record cleared with the round", c.UpdateLeftRound)
	}

	h.openUpdate(PodRound(testOtherPod), testReasons)
	h.signalUpdate("c0ffee")

	if c := h.wantRound(PodRound(testOtherPod)); c.UpdateSignalledAt == nil || c.UpdateHead != "c0ffee" {
		t.Fatalf("the claim in the round of its own pod = %+v, want its answer counted", c)
	}
}

// The round's end drops the ask the worker never read, and the next task the claim is handed goes
// to its worker. A daemon that comes back with the ask pending and unconfirmed holds it until a
// send or the round's end drops it, and the round's end lands before any sweep can send, so the
// end is what drops the ask (leaveRound). The next task is published, and a turn of another cause
// takes nothing of it: only the agent's card of its message does.
func TestPodUpdateTheNextTaskAfterTheRoundsEndGoesToTheWorker(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(0)

	h.restart()

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	h.wantRound("")
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the ask nothing read dropped with the round", p)
	}

	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.must(StreamTurnEnd{Claim: h.token})

	if sent := h.wantPrompts(1)[0]; sent.Message != task {
		t.Errorf("the publish carried %q, want the next task %q", sent.Message, task)
	}
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		t.Errorf("pending = %+v after the turn of another cause ended, want the next task untaken", p)
	}
}

// The same drop, made again by a restart after the drop itself: the round's end dropped the ask
// exactly as a daemon that died between the two writes does. The restart restores both, and the
// end the next sweep posts drops the ask for real.
func TestPodUpdateTheNextTaskAfterARestartOverAFailedDropGoesToTheWorker(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(0)

	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(PodUpdateEnded{Claim: h.token, Round: testRound}); !errors.Is(err, errBoom) {
		t.Fatalf("the round's end over a failing retirement returned %v, want the store's error", err)
	}
	h.store.fail("RetireDelivery", nil)

	h.restart()

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the ask nothing read dropped with the round", p)
	}

	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.must(StreamTurnEnd{Claim: h.token})

	if sent := h.wantPrompts(1)[0]; sent.Message != task {
		t.Errorf("the publish carried %q, want the next task %q", sent.Message, task)
	}
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		t.Errorf("pending = %+v after the turn of another cause ended, want the next task untaken", p)
	}
}

// — in the same step, and the next task the claim is handed goes to its worker: a turn of another
// cause takes nothing of it. The new round's own ask is the sweep's, on the role's topic, so the
// switch leaves the publish mark clear.
func TestPodUpdateTheNextTaskAfterARoundReplacesAnotherGoesToTheWorker(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(0)

	h.restart()

	second := PodRound(testOtherPod)
	h.openUpdate(second, testReasons)

	if c := h.wantRound(second); c.Pending != nil || c.UpdateTaskedAt != nil {
		t.Fatalf("claim in the round that replaced the other = %+v, want the old ask dropped and the publish mark clear", c)
	}

	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.must(StreamTurnEnd{Claim: h.token})

	if sent := h.wantPrompts(1)[0]; sent.Message != task {
		t.Errorf("the publish carried %q, want the next task %q", sent.Message, task)
	}
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		t.Errorf("pending = %+v after the turn of another cause ended, want the next task untaken", p)
	}
}

// no answer — is a claim the daemon hands its task to. Refusing its completion is a tester whose
// first turn an Envoy message started running its whole phase and being answered that it
// belonged to no run.
func TestPodUpdateAnOpenRoundHoldsATaskOnlyFromAWorkerThatAnsweredIt(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	for _, tc := range []struct {
		name     string
		answers  bool
		wantRun  uint64
		wantHeld bool
	}{
		{name: "a round whose ask's turn ended with no call", wantRun: 7},
		{name: "a round the worker answered", answers: true, wantRun: 0, wantHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateReady)
			h.openUpdate(testRound, testReasons)
			// The worker reads the round's ask in the turn the older daemon saw take it, and
			// answers in it or not; the end of that turn retires the ask, so the phase's task is
			// delivered behind it.
			h.takenAsk(testRound)
			h.wantPrompts(0)
			if tc.answers {
				h.signalUpdate("c0ffee")
			}
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(RequestDeliver{Claim: h.token, Task: task, Generation: 7})

			claim := h.claim()
			if claim.openRoundHoldsTask() != tc.wantHeld {
				t.Fatalf("openRoundHoldsTask = %v, want %v: the hold is the worker's answer, not the round's being open",
					claim.openRoundHoldsTask(), tc.wantHeld)
			}
			if run := claim.ServingRun(); run != tc.wantRun {
				t.Fatalf("the claim serves run %d, want %d: a completion of this turn is judged by it", run, tc.wantRun)
			}
			if p := claim.Pending; p == nil || p.Task != task {
				t.Fatalf("pending = %+v, want the task %q, which no case here consumes", p, task)
			}
		})
	}
}
