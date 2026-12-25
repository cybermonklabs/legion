package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type cancelAtCheckLaunch struct {
	*memStore
	cancel context.CancelFunc
}

func (s cancelAtCheckLaunch) CheckLaunch(ctx context.Context, _ Claim) error {
	s.cancel()
	return ctx.Err()
}

func TestTaskLaunchBindsItsExactProcessBeforeSpawn(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{true, false} {
		h := newBareHarness(t)
		c := queuedClaim()
		c.Generation = 1
		launch := claim.TaskLaunch{Issue: c.Issue, Task: "work", Attempt: "attempt", Launch: 1}
		proof := claim.TaskLaunchProof{TeamRun: "executing-team", BindingID: "binding"}
		c.Pending = &Delivery{ID: "task", Task: "Do work", TaskLaunch: &launch, TaskLaunchProof: proof}
		errReleased := errors.New("the task launch ended before binding")
		h.deps.BindTaskProcess = func(_ context.Context, worker Claim) error {
			h.wantCalls("Spawn", 0)
			if worker.Generation != c.Generation || worker.Pending.TaskLaunch == nil || *worker.Pending.TaskLaunch != launch ||
				worker.Pending.TaskLaunchProof != proof {
				t.Fatalf("process binding changed the task launch: %+v", worker.Pending)
			}
			if refused {
				return errReleased
			}
			return nil
		}
		h.start(c)
		_, _, _, err := h.m.start(h.ctx, "boot-token")
		if refused {
			if !errors.Is(err, errReleased) {
				t.Fatalf("binding for an ended launch returned %v", err)
			}
			h.wantCalls("Spawn", 0)
		} else {
			if err != nil {
				t.Fatal(err)
			}
			h.wantCalls("Spawn", 1)
		}
	}
}

func TestTaskDeliveryBindsAReusedProcessBeforePublishingWork(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := fixture(StateReady)
	launch := claim.TaskLaunch{Issue: c.Issue, Task: "work", Attempt: "attempt", Launch: 1}
	proof := claim.TaskLaunchProof{TeamRun: "executing-team", BindingID: "binding"}
	refused := errors.New("the task launch was closed")
	h.deps.BindTaskProcess = func(_ context.Context, worker Claim) error {
		if worker.Generation != c.Generation || worker.Pending.TaskLaunch == nil || *worker.Pending.TaskLaunch != launch ||
			worker.Pending.TaskLaunchProof != proof {
			t.Fatalf("the existing worker was bound to another launch: %+v", worker.Pending)
		}
		return refused
	}
	h.start(c)
	request := RequestDeliver{Claim: c.Token, Task: "Do work", TaskLaunch: &launch, TaskLaunchProof: proof}
	if err := h.m.queue(h.ctx, request); !errors.Is(err, refused) {
		t.Fatalf("delivery for a closed launch returned %v", err)
	}
	if _, published := h.store.delivery(c.Token); published {
		t.Fatal("a delivery was published for a closed launch on a reused process")
	}
}

func TestAStopBetweenAReleasedLaunchsAdmissionAndItsLaunchLeavesItQueuedAtItsGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pending *Delivery
	}{
		{name: "a claim holding no task"},
		{name: "a claim holding a task whose turn is over", pending: &Delivery{ID: "the-task", Task: "the task", Generation: 3, ConfirmedAt: epoch}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			uncertain := queuedClaim()
			uncertain.State, uncertain.Generation = StateLaunchUncertain, 1
			if err := h.store.PutClaim(h.ctx, uncertain); err != nil {
				t.Fatal(err)
			}
			if tc.pending != nil {
				if err := h.store.PutDelivery(h.ctx, uncertain.Token, *tc.pending); err != nil {
					t.Fatal(err)
				}
				uncertain.Pending = tc.pending
			}
			ctx, cancel := context.WithCancel(h.ctx)
			h.deps.Store = cancelAtCheckLaunch{memStore: h.store, cancel: cancel}
			h.start(uncertain)
			if released, err := h.m.ReleaseUncertainLaunch(h.ctx); err != nil || !released {
				t.Fatalf("release = %t, %v; want the uncertain launch released", released, err)
			}

			if err := h.m.Handle(ctx, RequestSpawn{Claim: testToken}); !errors.Is(err, context.Canceled) {
				t.Fatalf("spawn = %v, want the stop's cancellation", err)
			}

			stored := h.store.load(testToken)
			if stored.State != StateQueued || stored.Generation != 1 || stored.Locator != nil {
				t.Fatalf("the store holds %s at generation %d with locator %+v, want queued at 1 with none",
					stored.State, stored.Generation, stored.Locator)
			}
			if !stored.ReleasedLaunch() {
				t.Errorf("ReleasedLaunch() is false for the row a release leaves, so the next boot would not finish it: %+v", stored)
			}
			if fresh := queuedClaim(); fresh.ReleasedLaunch() {
				t.Errorf("ReleasedLaunch() is true for a claim created queued and never launched: %+v", fresh)
			}
			if tc.pending != nil && stored.Pending != nil {
				t.Errorf("the store still holds the task whose turn is over: %+v", *stored.Pending)
			}
			h.wantCalls("Spawn", 0)
		})
	}
}

func TestARefusedRelaunchOfAReleasedLaunchLeavesTheStoreAndTheMachineAgreeing(t *testing.T) {
	t.Parallel()
	uncertain := queuedClaim()
	uncertain.State, uncertain.Generation, uncertain.TreeEpoch = StateLaunchUncertain, 1, 1
	store := &epochStore{epoch: 1, reserved: true}
	h := lifecycleHarness(t, store, uncertain)
	if released, err := h.m.ReleaseUncertainLaunch(h.ctx); err != nil || !released {
		t.Fatalf("release = %t, %v; want the uncertain launch released", released, err)
	}

	if err := h.handle(RequestSpawn{Claim: h.token}); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("relaunch during a reserved cleanup = %v, want the reservation's wait", err)
	}

	stored, held := h.store.load(h.token), h.m.Claim()
	if stored.State != held.State || stored.Generation != held.Generation {
		t.Fatalf("the store holds %s at generation %d and the machine %s at generation %d, want them to agree",
			stored.State, stored.Generation, held.State, held.Generation)
	}
	if !stored.ReleasedLaunch() {
		t.Errorf("the store holds %s at generation %d, want the released launch the next boot finishes (queued at 1)", stored.State, stored.Generation)
	}
	h.wantCalls("Spawn", 0)
}

func TestAReleaseTheStoreDoesNotTakeIsUndone(t *testing.T) {
	t.Parallel()
	for _, tc := range claimWriteFailures() {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			uncertain := queuedClaim()
			uncertain.State, uncertain.Generation = StateLaunchUncertain, 1
			if err := h.store.PutClaim(h.ctx, uncertain); err != nil {
				t.Fatal(err)
			}
			h.start(uncertain)
			h.store.fail("PutClaim", tc.err)

			released, err := h.m.ReleaseUncertainLaunch(h.ctx)
			want := StateLaunchUncertain
			if tc.owed {
				want = StateQueued
				if !released || err != nil {
					t.Fatalf("release = %t, %v; want it released, its write owed", released, err)
				}
			} else if released || !errors.Is(err, tc.err) {
				t.Fatalf("release = %t, %v; want it refused with the store's error", released, err)
			}
			if got := h.m.Claim().State; got != want {
				t.Fatalf("after the failed release write the machine holds %s, want %s", got, want)
			}
			if got := h.m.View().State; got != want {
				t.Fatalf("after the failed release write View reports %s, want %s", got, want)
			}
			if owed := h.m.owedWrite != nil; owed != tc.owed {
				t.Fatalf("the release write is owed = %t, want %t", owed, tc.owed)
			}
			if got := h.store.load(uncertain.Token).State; got != StateLaunchUncertain {
				t.Fatalf("the store holds %s, want the launch_uncertain the failed write left", got)
			}
		})
	}
}

func TestForgetSessionDropsAReleasedUncertainLaunchBeforeItStartsAgain(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	uncertain := queuedClaim()
	uncertain.State, uncertain.Generation, uncertain.Session, uncertain.SessionFile = StateLaunchUncertain, 1, session, sessionFile
	if err := h.store.PutClaim(h.ctx, uncertain); err != nil {
		t.Fatal(err)
	}
	h.start(uncertain)
	if released, err := h.m.ReleaseUncertainLaunch(h.ctx); err != nil || !released {
		t.Fatalf("release = %t, %v; want the uncertain launch released", released, err)
	}
	if got := h.m.Claim(); got.State != StateQueued || got.Session != session || got.SessionFile != sessionFile {
		t.Fatalf("released claim = %+v, want queued with its session kept", got)
	}

	h.must(RequestForgetSession{Claim: testToken, Session: session, By: SuspendedByOperator})
	h.must(RequestSpawn{Claim: testToken})

	spawns := h.rt.CallsOf("Spawn")
	if len(spawns) != 1 || spawns[0].Spec.ResumeSessionFile != "" {
		t.Fatalf("relaunch after forget = %+v, want one fresh spawn", spawns)
	}
}
