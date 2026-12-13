package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestUnchargedEndWithoutWorkRelaunchesAndKeepsEndedWork(t *testing.T) {
	for _, end := range []string{"displaced", "outside"} {
		t.Run(end, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			h.reportActivity("subagent")
			before := h.claim()
			observation := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}
			cause := endDisplaced
			if end == "displaced" {
				observation.Displaced = true
			} else {
				observation.EndReading = runtime.PodEndNotOurs
				cause = endFromOutside
			}

			h.must(RuntimeObservation{Observation: observation})

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			h.wantCalls("Spawn", 1)
			resumed := h.wantCalls("Resume", 1)[0]
			if resumed.Previous == nil || *resumed.Previous != observation.Locator || resumed.Spec.ResumeSessionFile != before.SessionFile {
				t.Fatalf("resumed %+v after %+v, want the claim's recorded session after its ended process", resumed, observation.Locator)
			}
			c := h.claim()
			if c.EndedWork.Cause != cause || c.EndedWork.Displaced != (end == "displaced") ||
				c.EndedWork.FromOutside != (end == "outside") || !c.EndedWork.Background {
				t.Fatalf("EndedWork = %+v, want the %s end and its background work kept", c.EndedWork, end)
			}
			h.relaunched()
			h.wantState(StateReady)
		})
	}
}

func TestUnchargedEndTakesBackTheInterruptedTask(t *testing.T) {
	for _, end := range []string{"displaced", "outside"} {
		t.Run(end, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateWorking)
			sent := h.pending().ID
			observation := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}
			if end == "displaced" {
				observation.Displaced = true
			} else {
				observation.EndReading = runtime.PodEndNotOurs
			}

			h.must(RuntimeObservation{Observation: observation})

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			h.wantCalls("Resume", 1)
			if p := h.pending(); !p.Interrupted || !p.ConfirmedAt.IsZero() || p.ID == sent {
				t.Fatalf("pending = %+v, want the task taken back unconfirmed and interrupted", p)
			}
		})
	}
}

func TestUnchargedEndPreservesAHeldSuspension(t *testing.T) {
	for _, end := range []string{"displaced", "outside"} {
		for _, by := range []SuspendSource{SuspendedByOperator, SuspendedByController} {
			t.Run(end+"/"+string(by), func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateWorking)
				if err := h.handle(RequestSuspend{Claim: h.token, By: by}); !errors.Is(err, ErrSuspendHeld) {
					t.Fatalf("hold suspension = %v, want ErrSuspendHeld", err)
				}
				observation := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}
				if end == "displaced" {
					observation.Displaced = true
				} else {
					observation.EndReading = runtime.PodEndNotOurs
				}

				h.must(RuntimeObservation{Observation: observation})

				h.wantState(StateSuspended)
				h.wantBudgets(Budgets{})
				h.wantCalls("Resume", 0)
				if c := h.claim(); c.SuspendedBy != by || c.SuspensionHeld || c.Locator != nil {
					t.Fatalf("claim = %+v, want the held %s suspension settled with no process", c, by)
				}
			})
		}
	}
}

func TestRecordedOutsideEndWithoutWorkRelaunchesNormally(t *testing.T) {
	h := newHarness(t)
	h.reach(StateIdle)
	c := h.claim()
	c.DeathCharged = true
	c.EndedWork = EndedWork{At: h.clock.Now(), Cause: endFromOutside, FromOutside: true, Generation: c.Generation, Told: true}
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.restart()

	h.must(RecordedDeath{Claim: h.token, Generation: c.Generation})

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	resumed := h.wantCalls("Resume", 1)[0]
	if resumed.Previous == nil || *resumed.Previous != *c.Locator || resumed.Spec.ResumeSessionFile != c.SessionFile {
		t.Fatalf("replayed launch = %+v, want the recorded session after the ended process", resumed)
	}
}

func TestAMessageMarkDoesNotStartAReleasedClaim(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased})
	at := h.clock.Now()

	h.must(MessageMarked{Claim: h.token, At: at})

	h.wantState(StateSuspended)
	h.wantCalls("Resume", 0)
	if c := h.claim(); !c.Released() || !c.MessageMarked() || !c.MessageMarkAt.Equal(at) {
		t.Fatalf("marked claim = %+v, want the released claim holding the message mark", c)
	}
}
