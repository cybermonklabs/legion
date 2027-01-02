package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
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

func updateHarness(t *testing.T) *harness {
	t.Helper()
	h := newBareHarness(t)
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func (h *harness) openUpdate(round, reasons string) {
	h.t.Helper()
	h.must(PodUpdateOpen{Claim: h.token, Round: round, Reasons: reasons})
}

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
	h := updateHarness(t)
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
	if stored := h.store.load(h.token); stored.UpdateRound != testRound || stored.UpdateReasons != testReasons {
		t.Errorf("the round was not persisted: stored claim %+v", stored)
	}
}

func TestAPodRoundWakeComesAfterTheDecisionThatAsksForIt(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	open := PodUpdateOpen{Claim: c.Token, Round: testRound, Reasons: testReasons}
	wakes := watchPodRoundAsks(h)
	wakes.landed = func() bool {
		return h.m.View().Claim.UpdateRound == testRound && h.store.load(c.Token).UpdateRound == testRound
	}
	wakes.then = func() {
		if err := h.m.Handle(h.ctx, open); err != nil {
			t.Errorf("opening the same round from the wake: %v", err)
		}
	}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)

	for range 2 {
		if err := h.m.Handle(h.ctx, open); err != nil {
			t.Fatalf("opening the round: %v", err)
		}
	}
	wakes.wantWakes(t, 1, "after the round opened, again from its wake and again after it,")
}

func TestARefusedTaskStartWakesItsPodRoundAfterItsWaitIsWritten(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	wakes := watchPodRoundAsks(h)
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == c.Token, nil }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	writeError := brokenConnection()
	h.rt.OnSpawn = func(context.Context) error {
		h.store.fail("PutClaim", writeError)
		return roundRefusal(testRoundPod)
	}
	if err := h.m.StartTaskProcess(h.ctx, "", "", false, EndsWithIssue, nil); !errors.Is(err, writeError) {
		t.Fatalf("the refused start answered %v, want its claim write's error", err)
	}
	wakes.wantWakes(t, 0, "after the store failed to write the wait,")
	written := len(h.store.history())
	wakes.landed = func() bool { return h.m.View().AwaitsPod != nil && len(h.store.history()) > written }
	h.handle(Timer{Claim: h.token, Kind: TimerWindowEnd})
	if writes := len(h.store.history()) - written; writes != 0 {
		t.Fatalf("the store took %d claim writes while it failed them, want none", writes)
	}
	wakes.wantWakes(t, 0, "after a later decision whose claim write the store did not take either,")

	h.store.fail("PutClaim", nil)
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: podProcess(testRoundPod, 1), Kind: runtime.Alive, At: h.clock.Now()}})
	wakes.wantWakes(t, 1, "after the store took the repaired wait write,")
	h.rt.OnSpawn = func(context.Context) error { return roundRefusal(testRoundPod) }
	for range 2 {
		if err := h.m.StartTaskProcess(h.ctx, "", "", false, EndsWithIssue, nil); !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("the retried start answered %v, want the runtime's wait for the pod's round", err)
		}
		wakes.wantWakes(t, 1, "after the store wrote the wait,")
	}
}

func TestARoundWriteTheStoreDidNotTakeWakesItsWalkWhenItsRepairLands(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	wakes := watchPodRoundAsks(h)
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)
	writeError := brokenConnection()
	for n, step := range []struct {
		ev     Event
		landed func() bool
	}{
		{PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: testReasons},
			func() bool { return h.store.load(h.token).UpdateRound == testRound }},
		{PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: testRound, Head: "c0ffee"},
			func() bool { return h.store.load(h.token).UpdateHead == "c0ffee" }},
	} {
		wakes.landed = step.landed
		h.store.fail("PutClaim", writeError)
		if err := h.handle(step.ev); !errors.Is(err, writeError) {
			t.Fatalf("%T answered %v, want its claim write's error", step.ev, err)
		}
		wakes.wantWakes(t, n, fmt.Sprintf("after the store failed to write %T,", step.ev))
		h.store.fail("PutClaim", nil)
		h.must(Timer{Claim: h.token, Kind: TimerWindowEnd})
		wakes.wantWakes(t, n+1, fmt.Sprintf("after the repair of the write of %T landed,", step.ev))
		h.must(Timer{Claim: h.token, Kind: TimerWindowEnd})
		wakes.wantWakes(t, n+1, fmt.Sprintf("after a later decision that wrote nothing for %T,", step.ev))
	}
}

func TestARoundWriteTheStoreDidNotTakeWakesItsWalkWhenARetirementLandsIt(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	h := newHarnessOf(t, restored)
	wakes := watchPodRoundAsks(h)
	wakes.landed = func() bool { return h.store.load(h.token).UpdateRound == testRound }
	h.start(restored)

	writeError := brokenConnection()
	h.store.fail("PutClaim", writeError)
	h.store.fail("PutClaimAndDelivery", writeError)
	if err := h.handle(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: testReasons}); !errors.Is(err, writeError) {
		t.Fatalf("the round's opening answered %v, want its claim write's error", err)
	}
	wakes.wantWakes(t, 0, "after the store failed to write the round,")
	h.store.fail("PutClaim", nil)
	h.store.fail("PutClaimAndDelivery", nil)
	wakes.wantWakes(t, 1, "after the retirement wrote the claim that holds the round,")
}

func TestPodUpdateALaterOpenOfTheSameRoundKeepsTheTermsItOpenedWith(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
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
}

func TestPodUpdateARestateWritesTheOpenRoundsReasonsAgain(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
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
	h := updateHarness(t)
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
	h := updateHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: h.token})

	h.openUpdate(testRound, testReasons)
	h.must(StreamTurnEnd{Claim: h.token})
	h.openUpdate(testRound, testReasons)

	h.wantRound(testRound)
}

func TestPodUpdateRecordsTheRoundOnAnEndedClaimAndRevivesNothing(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)

	h.openUpdate(testRound, testReasons)

	h.wantState(StateQueued)
	h.wantCalls("Resume", 0)
	if c := h.wantRound(testRound); c.UpdateTaskedAt != nil {
		t.Errorf("the ended claim = %+v, want the round recorded and no task queued for it", c)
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

func TestPodUpdatePublishUpdateAskMarksOnlyAnAskThatReachedASession(t *testing.T) {
	t.Parallel()
	t.Run("a delivered ask marks the claim once, and a later ask of the round publishes nothing", func(t *testing.T) {
		h := updateHarness(t)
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
	})

	t.Run("an ask no session took marks nothing, and the next ask publishes again", func(t *testing.T) {
		h := updateHarness(t)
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
		h := updateHarness(t)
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
		h := updateHarness(t)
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
		h := updateHarness(t)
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
		h := updateHarness(t)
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

func TestPodUpdatePublishUpdateAskWaitsForNoLock(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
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

func TestPublishUpdateAskPublishesNothingToAnEndedClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		restart, release bool
	}{
		{name: "ended here"},
		{name: "restored ended", restart: true},
		{name: "ended by the project release", release: true},
	} {
		restart, release := tc.restart, tc.release
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t)
			h.reach(StateIdle)
			h.must(RequestEnd{Claim: h.token, ProjectRelease: release})
			if restart {
				h.restart()
			}
			h.wantState(StateQueued)
			if got := h.claim().ProjectReleased(); got != release {
				t.Fatalf("ProjectReleased() = %t after the end, want %t", got, release)
			}
			h.openUpdate(testRound, testReasons)
			h.wantRound(testRound)

			reached := &askPublisher{delivered: true}
			if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskSessionEnded {
				t.Fatalf("the ask to an ended claim = %v, %v; want UpdateAskSessionEnded", outcome, err)
			}
			if reached.calls != 0 {
				t.Fatalf("the ask to an ended claim was published %d times, want none", reached.calls)
			}
			if c, stored := h.claim(), h.store.load(h.token); c.UpdateTaskedAt != nil || stored.UpdateTaskedAt != nil {
				t.Fatalf("UpdateTaskedAt = %v, stored %v; want no mark: no ask reached the claim", c.UpdateTaskedAt, stored.UpdateTaskedAt)
			}
			h.wantState(StateQueued)
		})
	}
}

func TestPodUpdateHoldsTheNextTaskUntilTheRoundEnds(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")

	h.wantState(StateReady)

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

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
	h := updateHarness(t)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")

	h.openUpdate(PodRound(testOtherPod), testReasons)

	c := h.wantRound(PodRound(testOtherPod))
	if c.UpdateSignalledAt != nil {
		t.Fatalf("UpdateSignalledAt = %v in the new round, want the old round's answer gone with it", c.UpdateSignalledAt)
	}
}

func TestPodUpdateARestartLeavesTheHeldTaskToNoTurnButItsOwn(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")

	h.restart()

	h.must(StreamTurnStart{Claim: h.token})

	if c := h.claim(); c.UpdateSignalledAt == nil {
		t.Fatalf("during the notice's turn the claim = %+v, want its answer standing and the task held", c)
	}
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("during the notice's turn the claim serves run %d, want none: the round holds the task that carries run 7", run)
	}

	h.must(StreamTurnEnd{Claim: h.token})

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantRound("")
}

func TestPodUpdateRecordsTheRoundOnAClaimWithNoAgent(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateQueued, StateLaunching, StateShimConnected} {
		t.Run(string(state), func(t *testing.T) {
			h := updateHarness(t)
			h.reach(state)

			h.openUpdate(testRound, testReasons)

			h.wantState(state)
			if c := h.wantRound(testRound); c.UpdateTaskedAt != nil {
				t.Errorf("UpdateTaskedAt = %v, want nil: no agent has registered", c.UpdateTaskedAt)
			}
		})
	}
}

func TestPodUpdateSignalIsFenced(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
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

func TestPodUpdateAClaimWhoseSessionEndsKeepsItsRoundUntilTheRoundEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*harness){
		"the agent reports its exit": func(h *harness) { h.exit() },
		"the workflow stops it":      func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) },
		"the daemon ends it":         func(h *harness) { h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"}) },
	} {
		t.Run(name, func(t *testing.T) {
			h := updateHarness(t)
			h.reach(StateIdle)
			h.openUpdate(testRound, testReasons)
			h.signalUpdate("c0ffee")
			h.wantRound(testRound)

			end(h)

			h.wantState(StateQueued)
			if c := h.wantRound(testRound); c.UpdateSignalledAt == nil || c.UpdateHead != "c0ffee" {
				t.Errorf("the ended claim = %+v, want the round kept with its answer", c)
			}
			if stored := h.store.load(h.token); stored.UpdateRound != testRound || stored.UpdateSignalledAt == nil {
				t.Errorf("stored claim = %+v, want the round kept with its answer in the store too", stored)
			}

			h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

			h.wantState(StateQueued)
			if c := h.wantRound(""); c.UpdateSignalledAt != nil || c.UpdateHead != "" || c.UpdateOpenedAt != nil ||
				c.UpdateTaskedAt != nil || c.UpdateReasons != "" {
				t.Errorf("the claim after the round's end = %+v, want every update field cleared with the round", c)
			}
			if stored := h.store.load(h.token); stored.UpdateRound != "" || stored.UpdateSignalledAt != nil || stored.UpdateHead != "" {
				t.Errorf("stored claim = %+v, want the round cleared in the store too", stored)
			}
		})
	}
}

func TestPodUpdateEndedOnAnExhaustedClaimClearsTheRoundAndSendsNothing(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	for death := 1; death < testLimits().LaunchFailures; death++ {
		h.observe(runtime.Gone)
		h.relaunched()
	}
	h.observe(runtime.Gone)
	h.wantState(StateExhausted)
	h.wantRound(testRound)

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantState(StateExhausted)
	c := h.wantRound("")
	if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil {
		t.Errorf("exhausted claim after the round ended = %+v, want every update field cleared", c)
	}
	if stored := h.store.load(h.token); stored.UpdateRound != "" || stored.State != StateExhausted {
		t.Errorf("stored claim = %+v, want the round cleared and the claim still exhausted", stored)
	}
}

func TestPodUpdateAnAnswerStandsThroughATurnTheDaemonDidNotPrompt(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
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
}

func TestPodUpdateATurnTheDaemonDidNotPromptLeavesTheAnsweredClaimsNextTaskHeld(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")

	h.must(StreamTurnStart{Claim: h.token})

	if c := h.claim(); c.UpdateSignalledAt == nil {
		t.Fatal("the turn the daemon did not prompt took the answer back")
	}
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

}

func TestPodUpdateAnEndedRoundLeavesNoTaskPending(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.conns.Remove(h.token)

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantRound("")

}

func TestPodUpdateANewRoundReplacesTheEarlierRoundsUnreadAsk(t *testing.T) {
	t.Parallel()
	const second = "pod:1f0b4c8d-7e21-4a55-8c3b-9d2e6f0a4b13"
	h := updateHarness(t)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.conns.Remove(h.token)

	h.openUpdate(second, "image, resources")

	c := h.wantRound(second)
	if c.UpdateOpenedAt == nil || c.UpdateReasons != "image, resources" {
		t.Fatalf("claim in the second round = %+v, want it opened with its own reasons", c)
	}
	if c.UpdateTaskedAt != nil {
		t.Errorf("UpdateTaskedAt = %v, want nil: the sweep has not asked the second round yet", c.UpdateTaskedAt)
	}
}

func TestPodUpdateEndedOnAClaimInNoRoundDecidesNothing(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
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
	h := updateHarness(t)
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
	h := updateHarness(t)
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

func TestPodUpdateARoundDoesNotTakeTheAnswerOfTheRoundItReplaced(t *testing.T) {
	t.Parallel()
	first := PodRound(testOtherPod)
	for name, turn := range map[string]func(*harness){
		"the turn the older daemon's prompt started": func(h *harness) {
			h.must(StreamTurnStart{Claim: h.token})
		},
		"a turn the daemon sent nothing for": func(h *harness) {
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(StreamTurnStart{Claim: h.token})
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := updateHarness(t)
			h.reach(StateReady)
			h.openUpdate(first, testReasons)
			h.leftAsk(first)
			turn(h)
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

func TestPodUpdateAnAskKeepsItsRoundWhenADeathTakesItBack(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	_ = h.leftAsk(testRound)
	h.must(StreamTurnStart{Claim: h.token})

	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testRoundPod, 1)})
	h.observe(runtime.Gone)

	h.relaunched()

	h.wantRound(testRound)
	if c := h.claim(); c.UpdateLeftRound != "" {
		t.Fatalf("the claim left %q, want it still in the round: its process came up in the round's own pod", c.UpdateLeftRound)
	}
}

func TestPodUpdateARoundThatReplacedThePodTellsItsWorkerNothing(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.must(StreamTurnStart{Claim: h.token})
	h.signalUpdate("c0ffee")
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantRound("")
}

func TestPodUpdateAnUnansweredClaimRelaunchedIntoAnotherPodIsAskedNothingMore(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)

	h.diesIntoPod(testOtherPod)

	if c := h.wantRound(testRound); c.UpdateSignalledAt != nil {
		t.Errorf("claim = %+v, want its part in the round still unanswered", c)
	}

	h.advance(2 * time.Hour)
	h.openUpdate(testRound, testReasons)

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

func TestPodUpdateADroppedAskLeavesNoQuestionArmedForTheNextTask(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)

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

	h.conn.SetStreaming(true)
	h.must(StreamTurnEnd{Claim: h.token})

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
			h := updateHarness(t)
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			h.leftAsk(testRound)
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
		h := updateHarness(t)
		h.inPod(testRoundPod)
		h.openUpdate(testRound, testReasons)
		h.leftAsk(testRound)

		h.diesIntoPod(testRoundPod)

		if c := h.wantRound(testRound); c.UpdateLeftRound != "" {
			t.Fatalf("the claim back in the round's own pod left %q, want no round left", c.UpdateLeftRound)
		}
	})
	t.Run("the claim is in no round", func(t *testing.T) {
		h := updateHarness(t)
		h.inPod(testRoundPod)

		h.diesIntoPod(testOtherPod)

		if c := h.wantRound(""); c.UpdateLeftRound != "" {
			t.Fatalf("the claim in another pod left %q, want no round left: it was in none", c.UpdateLeftRound)
		}
	})
}

func TestPodUpdateASuspensionKeepsAClaimOutOfTheRoundItLeft(t *testing.T) {
	t.Parallel()
	h := updateHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.diesIntoPod(testOtherPod)

	h.must(RequestEnd{Claim: h.token})

	h.wantState(StateQueued)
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
	h := updateHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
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

func TestPodUpdateTheRoundsEndLeavesNoQuestionArmedForTheNextTask(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)

	h.restart()

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	h.wantRound("")

	h.conn.SetStreaming(true)
	h.must(StreamTurnEnd{Claim: h.token})

}

func TestPodUpdateARestartAfterAFailedDropLeavesNoQuestionArmedForTheNextTask(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)

	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(PodUpdateEnded{Claim: h.token, Round: testRound}); !errors.Is(err, errBoom) {
		t.Fatalf("the round's end over a failing retirement returned %v, want the store's error", err)
	}
	h.store.fail("RetireDelivery", nil)

	h.restart()

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	h.conn.SetStreaming(true)
	h.must(StreamTurnEnd{Claim: h.token})

}

func TestPodUpdateARoundThatReplacesAnotherLeavesNoQuestionArmedForTheNextTask(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	h := updateHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)

	h.restart()

	second := PodRound(testOtherPod)
	h.conn.SetStreaming(true)
	h.openUpdate(second, testReasons)

	h.wantState(StateWorking)
	if c := h.wantRound(second); c.UpdateTaskedAt != nil {
		t.Fatalf("claim in the round that replaced the other = %+v, want the old ask dropped and the publish mark clear", c)
	}

	h.must(StreamTurnEnd{Claim: h.token})

}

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
			h := updateHarness(t)
			h.reach(StateReady)
			h.openUpdate(testRound, testReasons)
			h.leftAsk(testRound)
			h.must(StreamTurnStart{Claim: h.token})
			if tc.answers {
				h.signalUpdate("c0ffee")
			}
			h.must(StreamTurnEnd{Claim: h.token})

			claim := h.claim()
			if run := claim.ServingRun(); run != tc.wantRun {
				t.Fatalf("the claim serves run %d, want %d: a completion of this turn is judged by it", run, tc.wantRun)
			}
		})
	}
}

func TestPodUpdateAnOpenRoundKeepsANewTaskForTheNewPod(t *testing.T) {
	t.Parallel()
	const delivery, task = "binding-1", "build it"

	t.Run("a task its agent has not begun waits for the round to end", func(t *testing.T) {
		h := updateHarness(t)
		h.inPod(testRoundPod)
		h.openUpdate(testRound, testReasons)

		if run := h.claim().ServingRun(); run != 0 {
			t.Errorf("the claim serves run %d, want none: the held task has not reached its agent", run)
		}

		h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
	})

	t.Run("a task its agent has not begun starts once another agent waits in a begun task", func(t *testing.T) {
		c := queuedClaim()
		var waits atomic.Bool
		h := newBareHarness(t)
		h.deps.PodRoundYields = func(issue string) bool { return issue == c.Issue && waits.Load() }
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(c)
		h.inPod(testRoundPod)
		h.openUpdate(testRound, testReasons)

		waits.Store(true)
	})

	t.Run("a task its agent has begun goes on", func(t *testing.T) {
		h := updateHarness(t)
		h.inPod(testRoundPod)
		h.must(StreamTurnStart{Claim: h.token})

		h.openUpdate(testRound, testReasons)
		c := h.claim()
		if c.State != StateWorking {
			t.Errorf("the claim is %s, want its turn going on", c.State)
		}
	})
}

func TestPodUpdateARoundThatEndsWithNoReplacementWakesTheTaskLaunchItHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		endFirst bool
		wantWake bool
	}{
		{name: "a live process out of its round is reported free", wantWake: true},
		{name: "a process that ended wakes its launch by its own end", endFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t)
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			if tc.endFirst {
				h.observe(runtime.Gone)
			}
			var mu sync.Mutex
			var woken []Claim
			h.m.OnDurableState(func(c Claim, state ClaimState) {
				if state != StateIdle {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				woken = append(woken, c)
			})

			h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

			mu.Lock()
			defer mu.Unlock()
			if !tc.wantWake {
				if len(woken) != 0 {
					t.Fatalf("the round's end reported %+v, want nothing: no live process waits for a task", woken)
				}
				return
			}
			if len(woken) != 1 || woken[0].UpdateRound != "" || woken[0].InOpenPodRound() {
				t.Fatalf("the round's end reported %+v, want one report of the claim out of its round, which wakes the task launch the round held", woken)
			}
		})
	}
}
