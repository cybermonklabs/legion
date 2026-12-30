package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
)

func newOlderRelease(t *testing.T) *publishedCatchUp {
	t.Helper()
	c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t)}
	c.gates(bothDesignSteps...)
	c.runner.gatedSteps = bothDesignSteps
	c.run(c.connect(), c.handler())
	return c
}

func (c *publishedCatchUp) sendsTheQueued() sentCatchUp {
	c.t.Helper()
	taken := &hookPublisher{}
	c.runner.notices, c.runner.owedDelivered, c.runner.corePoint, c.runner.coreNow = taken, tellCoreNothing, refuseCorePoint, c.runner.now
	row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
	if err := c.runner.notice(c.t.Context(), row, notice); err != nil {
		c.t.Fatalf("send the queued catch-up: %v", err)
	}
	published := taken.published()
	if len(published) != 1 {
		c.t.Fatalf("the catch-up was published %d times, want once", len(published))
	}
	if _, err := c.pool.Exec(c.t.Context(), "delete from outbox where id = $1", row.ID); err != nil {
		c.t.Fatalf("remove the finished row: %v", err)
	}
	payload, err := json.Marshal(published[0].payload)
	if err != nil {
		c.t.Fatal(err)
	}
	return sentCatchUp{Row: row.ID, Key: published[0].key, Topic: published[0].topic, Payload: payload}
}

func TestTheReleaseBeforeTheSharedRepairLosesWhatItsWayBackRefuses(t *testing.T) {
	const criteria, spec = "criteria artifact-criteria 7/8", "spec artifact-spec 7/8"
	for _, tc := range []struct{ state, first, second, kept, lost string }{
		{"two-owed-steps", "criteria", "spec", criteria, "spec"},
		{"recorded-sequence-with-the-storage-change", "spec", "criteria", spec, "criteria"},
		{"recorded-sequence-without-the-storage-change", "spec", "criteria", spec, "criteria"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			c := newOlderRelease(t)
			sent := loadApprovalState(t, c.pool, tc.state)
			c.approvalsAre("before the reports")
			c.refusedByTheRecipient(sent[tc.first], "late-of-the-"+tc.first)
			c.approvalsAre("once the "+tc.first+"'s catch-up was reported unread", tc.kept)
			c.refusedByTheRecipient(sent[tc.second], "late-of-the-"+tc.second)
			c.approvalsAre("once the "+tc.second+"'s catch-up was reported unread too: the "+tc.lost+"'s is lost", tc.kept)
		})
	}
}

func TestTheReleaseBeforeTheSharedRepairKeepsWhatItsWayBackLetsThrough(t *testing.T) {
	const spec = "spec artifact-spec 7/8"
	c := newOlderRelease(t)
	before := loadApprovalState(t, c.pool, "one-owed-step")
	c.approvalsAre("after both ways back", spec+" claimed")
	sent := c.sendsTheQueued()
	c.approvalsAre("once the spec's catch-up was told")
	c.refusedByTheRecipient(before["earlier criteria"], "late-of-the-earlier-criteria")
	c.refusedByTheRecipient(before["earlier spec"], "late-of-the-earlier-spec")
	c.approvalsAre("once the earlier run's catch-ups were reported unread")
	c.refusedByTheRecipient(sent, "first-of-the-spec")
	c.approvalsAre("once the spec's catch-up was reported unread", spec)
	c.refusedByTheRecipient(sent, "second-of-the-spec")
	c.approvalsAre("once it was reported again", spec)
	c.write("queue what the root is owed", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	c.sendsTheQueued()
	c.approvalsAre("once the architect read it")
}
