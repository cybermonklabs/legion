package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestTheCopyOfACatchUpWaitsForAPassBeforeItsFirstRow(t *testing.T) {
	t.Parallel()
	c := publishCatchUp(t, record.DecisionDesignApproved)
	c.losesTheAnswer()
	report := laneReport{"evt-late", "delivery_failed", c.sent.topic, c.sent.message, c.sent.payload, c.sent.key, "ses_infra_architect"}.envelope(t)
	copied := make(chan error, 1)
	if err := store.TransactScoped(t.Context(), c.pool, "a long pass", treelock.Exclusive(), func(context.Context, pgx.Tx) error {
		go func() { copied <- c.runner.rehold(t.Context(), report) }()
		testwait.Eventually(t, "the copy to wait for the pass, or to end", func() bool { return c.pool.FactGateWaiting() == 1 || len(copied) == 1 })
		if len(copied) == 1 {
			t.Error("the copy took over what the catch-up claims during the pass")
		}
		return nil
	}); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	if err := testwait.Receive(t, "the copy to end", copied); err != nil {
		t.Fatalf("apply the listener's report: %v", err)
	}
	if copies := c.copiesOf(c.row.ID); copies != 1 {
		t.Fatalf("the report queued %d copies, want one", copies)
	}
}
