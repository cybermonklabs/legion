package supervise

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The release stops no turn before its deadline. At the deadline it takes back the interrupted
// task, and the same session gets the task when boot starts it again.
func TestAProjectReleaseKeepsThePendingPhaseTaskForTheBootsStart(t *testing.T) {
	for _, working := range []bool{false, true} {
		t.Run(map[bool]string{false: "turn not started", true: "turn still running at deadline"}[working], func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			const task = "Continue testing."
			h.must(RequestDeliver{Claim: testToken, Task: task, ID: "outbox:7", Phase: phase.Testing, Generation: 1})
			kept := h.claim().Session
			stop := RequestEnd{Claim: testToken, ProjectRelease: true}
			if working {
				h.must(StreamTurnStart{Claim: testToken})
				if err := h.handle(stop); !errors.Is(err, ErrInTurn) {
					t.Fatalf("release end before the deadline = %v, want ErrInTurn", err)
				}
				h.wantState(StateWorking)
				h.wantCalls("Stop", 0)
				if h.claim().ReleaseStopped {
					t.Fatal("a retryable release end marked the claim stopped")
				}
				stop.CutsTurn = true
			}
			h.must(stop)
			h.wantCalls("Stop", 1)
			for _, c := range []Claim{h.claim(), h.store.load(testToken)} {
				if !c.ProjectReleased() || c.Session != kept || c.Locator != nil ||
					c.Pending == nil || c.Pending.Task != task || c.Pending.Phase != phase.Testing ||
					c.Pending.Interrupted != working {
					t.Fatalf("after the release: state %s, release mark %t, session %q, locator %+v, pending %+v",
						c.State, c.ReleaseStopped, c.Session, c.Locator, c.Pending)
				}
			}
			h.restart()
			h.must(RequestSpawn{Claim: testToken})
			h.wantCalls("Resume", 1)
			h.reach(StateReady)
			if c := h.store.load(testToken); c.ReleaseStopped || c.Session != kept {
				t.Fatalf("after the boot start: release mark %t, session %q; want no mark and session %q",
					c.ReleaseStopped, c.Session, kept)
			}
			prompts := h.wantPrompts(2)
			if !working && prompts[1].Message != prompts[0].Message {
				t.Fatalf("the boot sent %q, want exactly the original prompt %q", prompts[1].Message, prompts[0].Message)
			}
			if working && !strings.Contains(prompts[1].Message, task) {
				t.Fatalf("the boot sent %q, want the interrupted task %q", prompts[1].Message, task)
			}
		})
	}
}

func TestAProjectReleaseEndDoesNotMarkAnAlreadyEndedClaim(t *testing.T) {
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: testToken})
	h.must(RequestEnd{Claim: testToken, ProjectRelease: true})
	h.wantCalls("Stop", 1)
	c := h.store.load(testToken)
	if c.State != StateQueued || c.ReleaseStopped {
		t.Fatalf("release over already ended claim: state %s, release mark %t; want queued without a mark",
			c.State, c.ReleaseStopped)
	}
}

func TestAProjectReleaseStopLeavesItsPodUpdateRound(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.wantRound(testRound)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if !c.ProjectReleased() || c.UpdateRound != "" {
			t.Fatalf("after the release: state %s, release mark %t, update round %q; want queued with a mark and no round",
				c.State, c.ReleaseStopped, c.UpdateRound)
		}
	}
}
