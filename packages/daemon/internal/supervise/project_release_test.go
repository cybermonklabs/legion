package supervise

import (
	"context"
	"errors"
	"testing"
)

func TestAProjectReleasesEndOfAClaimInATurnWaitsForItsBoundThenCutsTheTurn(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		t.Run(map[bool]string{true: "the project release's end", false: "control: a backlog's end"}[release], func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.must(StreamTurnStart{Claim: h.token})
			h.wantState(StateWorking)

			end := RequestEnd{Claim: h.token, Reason: "the issue's pods move", ProjectRelease: release}
			if err := h.handle(end); !errors.Is(err, ErrInTurn) {
				t.Fatalf("the end before the bound = %v, want ErrInTurn", err)
			}
			h.wantState(StateWorking)
			if h.claim().ProjectReleaseStopped {
				t.Fatal("an end that changed nothing marked the claim")
			}

			end.CutsTurn = true
			h.must(end)
			h.wantState(StateQueued)
			got := h.claim()
			if got.ProjectReleased() != release || h.store.load(h.token).ProjectReleaseStopped != release {
				t.Fatalf("after the cut the claim is marked %t, stored %t; want %t", got.ProjectReleaseStopped, h.store.load(h.token).ProjectReleaseStopped, release)
			}
			switch {
			}
		})
	}
}

func TestAProjectReleasesEndTakesTheClaimOutOfItsRound(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		t.Run(map[bool]string{true: "the project release's end", false: "control: the daemon's end"}[release], func(t *testing.T) {
			t.Parallel()
			h := updateHarness(t)
			h.reach(StateIdle)
			h.openUpdate(testRound, testReasons)
			h.wantRound(testRound)
			h.must(RequestEnd{Claim: h.token, Reason: "the issue's pods move", ProjectRelease: release})
			h.wantState(StateQueued)
			want := testRound
			if release {
				want = ""
			}
			if got, stored := h.claim().UpdateRound, h.store.load(h.token).UpdateRound; got != want || stored != want {
				t.Fatalf("after the end the claim's round is %q, stored %q; want %q", got, stored, want)
			}
		})
	}
}

func TestTheProjectReleasesMarkIsItsEndsAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		then   func(h *harness)
		marked bool
	}{
		{name: "the control: nothing after the release's end", then: func(*harness) {}, marked: true},
		{name: "an operator's stop after it", then: func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }},
		{name: "a close of the issue after it", then: func(h *harness) { h.must(RequestIssueClose{Claim: h.token}) }},
		{name: "the boot's start after it", then: func(h *harness) { h.must(RequestSpawn{Claim: h.token}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			h.must(RequestEnd{Claim: h.token, Reason: "the project release ends it", ProjectRelease: true})
			if c, stored := h.claim(), h.store.load(h.token); !c.ProjectReleased() || !stored.ProjectReleaseStopped {
				t.Fatalf("after the release's end the claim is %s, marked %t, stored marked %t; want queued and marked",
					c.State, c.ProjectReleaseStopped, stored.ProjectReleaseStopped)
			}
			tc.then(h)
			if got, stored := h.claim().ProjectReleaseStopped, h.store.load(h.token).ProjectReleaseStopped; got != tc.marked || stored != tc.marked {
				t.Fatalf("the mark is %t, stored %t; want %t", got, stored, tc.marked)
			}
		})
	}

	t.Run("a claim whose session had already ended is not marked", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.must(RequestEnd{Claim: h.token, Reason: "the daemon ends it"})
		h.must(RequestEnd{Claim: h.token, Reason: "the project release ends it", ProjectRelease: true})
		if c := h.claim(); c.ProjectReleased() || h.store.load(h.token).ProjectReleaseStopped {
			t.Fatal("the release marked a claim whose session had already ended")
		}
	})
}

func TestAProjectReleasesEndKeepsThePendingPhaseTaskForTheBootsStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestEnd{Claim: testToken, Reason: "the project release ends it", ProjectRelease: true})
	h.wantState(StateQueued)
	h.restart()
	h.must(RequestSpawn{Claim: testToken})
	h.reach(StateReady)
}

type releaseLaunchWriteFault struct {
	*memStore
	err error
}

func (s releaseLaunchWriteFault) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if c.State == StateLaunching {
		return false, s.err
	}
	return s.memStore.PutClaim(ctx, c)
}

func TestAReleasedClaimKeepsItsMarkWhenTheLaunchWriteFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()
	fault := brokenConnection()
	h.deps.Store = releaseLaunchWriteFault{memStore: h.store, err: fault}
	h.restart()

	if err := h.handle(RequestSpawn{Claim: h.token}); !errors.Is(err, fault) {
		t.Fatalf("start the released claim: %v, want the launch write error", err)
	}
	h.wantStarts(h.token, 1)
	if stored := h.store.load(h.token); !stored.ProjectReleased() || stored.Generation != released.Generation || stored.Locator != nil {
		t.Errorf("store after the failed launch write: state=%s generation=%d release stop=%t locator=%+v, want the original queued release",
			stored.State, stored.Generation, stored.ProjectReleaseStopped, stored.Locator)
	}
	if held := h.claim(); !held.ProjectReleaseStopped {
		t.Errorf("the machine lost the release stop while the launch write is owed")
	}

	h.deps.Store = h.store
	h.restart()
	h.must(RequestSpawn{Claim: h.token})
	h.wantStarts(h.token, 2)
	if stored := h.store.load(h.token); stored.State != StateLaunching || stored.Generation != released.Generation+1 ||
		stored.ProjectReleaseStopped || stored.Locator == nil {
		t.Fatalf("store after the restored start: state=%s generation=%d release stop=%t locator=%+v, want the replacement launch",
			stored.State, stored.Generation, stored.ProjectReleaseStopped, stored.Locator)
	}
}

func TestAReleasedClaimKeepsItsMarkThroughARebootWhilePaced(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	generation := h.generation()

	h.must(RequestSpawn{Claim: h.token})
	h.wantWaitingWake(WakeLaunch)
	h.wantStarts(h.token, 1)
	if stored := h.store.load(h.token); !stored.UnfinishedLaunch() || stored.Generation != generation || !stored.ProjectReleaseStopped {
		t.Errorf("store while pacing holds the launch: state=%s generation=%d release stop=%t, want the original generation and its release stop",
			stored.State, stored.Generation, stored.ProjectReleaseStopped)
	}

	h.restart()
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
		t.Fatalf("release the unfinished launch: %t, %v", released, err)
	}
	if stored := h.store.load(h.token); !stored.ProjectReleased() || stored.Generation != generation {
		t.Errorf("store after requeueing: state=%s generation=%d release stop=%t, want the original queued release",
			stored.State, stored.Generation, stored.ProjectReleaseStopped)
	}
	h.restart()
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
		t.Fatalf("the next boot could not take up the requeued release start: %t, %v", released, err)
	}
	h.must(RequestSpawn{Claim: h.token, Unfinished: true})
	h.wantStarts(h.token, 2)
	if stored := h.store.load(h.token); stored.State != StateLaunching || stored.Generation != generation+1 || stored.ProjectReleaseStopped {
		t.Fatalf("store after the unfinished launch starts: state=%s generation=%d release stop=%t, want the replacement launch",
			stored.State, stored.Generation, stored.ProjectReleaseStopped)
	}
}
