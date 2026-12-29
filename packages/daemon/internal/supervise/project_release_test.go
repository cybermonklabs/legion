package supervise

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAProjectReleasesEndOfAClaimInATurnWaitsForItsBoundThenCutsTheTurn(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		t.Run(map[bool]string{true: "the project release's end", false: "control: a backlog's end"}[release], func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "Continue testing.", ID: "outbox:9", Phase: phase.Testing, Generation: 1})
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
			p := got.Pending
			switch {
			case release && (p == nil || p.Task != "Continue testing." || !p.Interrupted || !p.ConfirmedAt.IsZero()):
				t.Fatalf("after the release's cut pending %+v, want the phase task kept, interrupted and unconfirmed", p)
			case !release && p != nil:
				t.Fatalf("after the backlog's cut pending %+v, want the phase task retired", p)
			}
		})
	}
}

func TestAProjectReleasesEndTakesTheClaimOutOfItsRound(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		t.Run(map[bool]string{true: "the project release's end", false: "control: the daemon's end"}[release], func(t *testing.T) {
			t.Parallel()
			h := updateHarness(t, podUpdateContract)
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
	h.must(RequestDeliver{Claim: testToken, Task: "Continue testing.", ID: "outbox:7", Phase: phase.Testing, Generation: 1})
	h.must(RequestEnd{Claim: testToken, Reason: "the project release ends it", ProjectRelease: true})
	h.wantState(StateQueued)
	if pending := h.claim().Pending; pending == nil || pending.Task != "Continue testing." || pending.Phase != phase.Testing {
		t.Fatalf("after the project release's end pending %+v, want the phase task kept", pending)
	}
	h.restart()
	h.must(RequestSpawn{Claim: testToken})
	h.reach(StateReady)
	if pending := h.claim().Pending; pending == nil || pending.Task != "Continue testing." {
		t.Fatalf("after the boot's start pending %+v, want the original phase task", pending)
	}
	if prompts := h.wantPrompts(2); prompts[1].Message != prompts[0].Message {
		t.Fatalf("the boot's start sent %q, want the task the ended session was given, %q", prompts[1].Message, prompts[0].Message)
	}
}
