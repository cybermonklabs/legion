package supervise

import "testing"

func TestARebuildKeepsAFailedTakeOnlyForTheSameUntakenRevision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Claim)
		want   bool
	}{
		{"same unconfirmed delivery at the same revision", nil, true},
		{"same unconfirmed delivery without a persisted seen report", func(c *Claim) { c.TaskSeenRevision = TaskRevision{} }, true},
		{"replaced delivery", func(c *Claim) { c.Pending.ID = "outbox:another" }, false},
		{"new written revision", func(c *Claim) { c.TaskWrittenRevision.Revision++ }, false},
		{"newer reported revision", func(c *Claim) { c.TaskSeenRevision.Revision++ }, false},
		{"the take committed", func(c *Claim) { c.Pending.ConfirmedAt = epoch }, false},
		{"a push row", func(c *Claim) { c.Pending.Number = 0 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTakeHarness(t)
			h.manualTakes()
			h.reach(StateReady)
			h.mustQuiet(RequestDeliver{Claim: h.token, ID: "outbox:1", Task: "Read the plan."})
			value := h.seen()
			row := h.claim()
			if tc.mutate != nil {
				tc.mutate(&row)
			}
			// The failed acceptance recorded its refusal in memory, but the store did not take the write.
			m := h.m
			m.mu.Lock()
			m.claim.recordTake(RequestTake{Revision: value.revision()}, TakeRefused)
			m.rewrite = valueRewrite{number: value.Number, cause: TaskValueTakeFailed}
			m.giveBackHeld()
			m.rebuild(h.ctx, row)
			rewrite := m.rewrite
			m.mu.Unlock()
			got := m.Claim()
			if tc.want {
				if rewrite != (valueRewrite{number: value.Number, cause: TaskValueTakeFailed}) || got.TaskTakeState != TakeRefused || got.TaskSeenRevision != value.revision() {
					t.Fatalf("rebuild left rewrite %+v and take state %q at %+v, want the failed take at %+v", rewrite, got.TaskTakeState, got.TaskSeenRevision, value.revision())
				}
			} else if rewrite != (valueRewrite{}) || got.TaskTakeState != row.TaskTakeState || got.TaskSeenRevision != row.TaskSeenRevision {
				t.Fatalf("rebuild left rewrite %+v and take state %q at %+v, want the stored state %q at %+v with no rewrite", rewrite, got.TaskTakeState, got.TaskSeenRevision, row.TaskTakeState, row.TaskSeenRevision)
			}
		})
	}
}
