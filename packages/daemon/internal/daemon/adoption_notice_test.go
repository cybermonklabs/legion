package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Reopening the workflow over the same database must not enqueue the same adoption notice.
func TestAnAdoptionNoticeDoesNotRepeatAfterARestart(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	boot := func() plan {
		w := &workflowRuntime{pool: pool, records: record.NewStore(), dispatchProject: "LEGION"}
		return plan{enqueueOnce: w.enqueueOutboxOnce}
	}
	waiting := supervise.Claim{Token: "legion-legion-legion-209-tester", Issue: "LEGION-209", Role: "tester"}
	report := supervise.AdoptionBackgroundStall{
		AdoptionBackgroundHold: supervise.AdoptionBackgroundHold{
			Holder: "legion-legion-legion-209-implementer", HolderGeneration: 1,
			Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		},
		DeliveryID: "outbox:1", Phase: phase.Testing, Age: 4 * time.Hour,
	}
	ctx := context.Background()
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, report); err != nil || !written {
		t.Fatalf("first notice: written=%v, err=%v; want one queued notice", written, err)
	}
	// The prior daemon already delivered the notice and removed the outbox row.
	if _, err := pool.Exec(ctx, "delete from outbox where issue = $1", waiting.Issue); err != nil {
		t.Fatalf("remove delivered notice: %v", err)
	}
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, report); err != nil || written {
		t.Fatalf("same report after restart: written=%v, err=%v; want no second notice", written, err)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox holds %d rows after restart, want none", rows)
	}
	report.HolderGeneration++
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, report); err != nil || !written {
		t.Fatalf("new holder launch: written=%v, err=%v; want a new notice", written, err)
	}
}
