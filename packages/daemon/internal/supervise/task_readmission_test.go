package supervise

import (
	"maps"
	"testing"
	"time"
)

// A person's move of a task claim's issue, or of its tree's root, back to todo is a re-admission. The task
// launch that reaches the claim first takes it, as the outbox's start of a re-admitted issue did: the hour of
// the claim's failed launches starts over, and a claim that failed is queued again with its budgets whole.
// Only a re-admission the claim has not taken does this, so a later launch of the same run is no free retry.
func TestATaskReadmissionQueuesAFailedTaskClaimAgainOnce(t *testing.T) {
	t.Parallel()
	readmitted := Readmission{Issue: "LEGION-209", Seq: 12}
	took := Readmissions{readmitted.Issue: readmitted.Seq}

	t.Run("a re-admission the claim has not taken starts its hour over and queues it", func(t *testing.T) {
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), false)
		if err := h.m.TakeTaskReadmission(h.ctx, readmitted); err != nil {
			t.Fatalf("take the re-admission: %v", err)
		}
		h.wantState(StateQueued)
		h.wantBudgets(Budgets{})
		h.wantNoFailure()
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if c.State != StateQueued || len(c.LaunchFailureTimes) != 0 || !maps.Equal(c.Readmissions, took) {
				t.Fatalf("%s is %s counting the failed launches %v and took %v, want queued with none counted and %+v taken",
					whose, c.State, c.LaunchFailureTimes, c.Readmissions, readmitted)
			}
		}
		h.wantStarts(h.token, 0)

		if err := h.m.TakeTaskReadmission(h.ctx, readmitted); err != nil {
			t.Fatalf("take the re-admission again: %v", err)
		}
		h.wantState(StateQueued)
		h.wantStarts(h.token, 0)
	})

	for _, tc := range []struct {
		name  string
		taken Readmissions
		r     Readmission
	}{
		{name: "control: a re-admission the claim took already starts nothing over", taken: took, r: readmitted},
		{name: "control: an older re-admission of the issue starts nothing over", taken: took, r: Readmission{Issue: readmitted.Issue, Seq: readmitted.Seq - 1}},
		{name: "control: a launch with no re-admission starts nothing over", r: Readmission{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := failedWithinTheHour(failureLimit)
			held.Readmissions = tc.taken
			h := windowHarnessOf(t, held, false)
			if err := h.m.TakeTaskReadmission(h.ctx, tc.r); err != nil {
				t.Fatalf("take the re-admission %+v: %v", tc.r, err)
			}
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
				if c.State != StateFailed || len(c.LaunchFailureTimes) != failureLimit || c.Budgets.LaunchFailures != failureLimit ||
					!maps.Equal(c.Readmissions, tc.taken) {
					t.Fatalf("%s is %s counting the failed launches %v with budgets %+v and took %v, want failed with the %d failures of its hour counted",
						whose, c.State, c.LaunchFailureTimes, c.Budgets, c.Readmissions, failureLimit)
				}
			}
			h.wantStarts(h.token, 0)
		})
	}
}

// The first launch of a new attempt of a task takes a claim that an earlier attempt failed, as a re-admission
// does: the hour of its failed launches starts over and it is queued again with its budgets whole. A claim
// that has not failed keeps what it counted.
func TestANewTaskAttemptQueuesAFailedTaskClaimAgain(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateFailed, StateExhausted} {
		t.Run("a claim in "+string(state)+" is queued with its budgets whole", func(t *testing.T) {
			held := failedWithinTheHour(failureLimit)
			held.State = state
			h := windowHarnessOf(t, held, false)
			if err := h.m.TakeNewTaskAttempt(h.ctx, 0); err != nil {
				t.Fatalf("take the new attempt: %v", err)
			}
			h.wantState(StateQueued)
			h.wantBudgets(Budgets{})
			h.wantNoFailure()
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
				if c.State != StateQueued || len(c.LaunchFailureTimes) != 0 {
					t.Fatalf("%s is %s counting the failed launches %v, want queued with none counted", whose, c.State, c.LaunchFailureTimes)
				}
			}
			h.wantStarts(h.token, 0)
		})
	}
	t.Run("control: a claim that has not failed keeps its count", func(t *testing.T) {
		held := failedWithinTheHour(failureLimit - 1)
		held.State, held.Failure, held.FailureCause, held.FailedAt = StateQueued, "", "", time.Time{}
		held.Budgets.LaunchFailures = failureLimit - 1
		h := windowHarnessOf(t, held, false)
		if err := h.m.TakeNewTaskAttempt(h.ctx, 0); err != nil {
			t.Fatalf("take the new attempt: %v", err)
		}
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if c.State != StateQueued || len(c.LaunchFailureTimes) != failureLimit-1 || c.Budgets.LaunchFailures != failureLimit-1 {
				t.Fatalf("%s is %s counting the failed launches %v with budgets %+v, want queued with its %d failures counted",
					whose, c.State, c.LaunchFailureTimes, c.Budgets, failureLimit-1)
			}
		}
	})
}
