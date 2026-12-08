package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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

func TestATurnAdoptionNoticeNamesTheTurnCauseAndDeduplicatesByDelivery(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	boot := func() plan {
		w := &workflowRuntime{pool: pool, records: record.NewStore(), dispatchProject: "LEGION"}
		return plan{enqueueOnce: w.enqueueOutboxOnce}
	}
	waiting := supervise.Claim{Token: "legion-legion-legion-209-tester", Issue: "LEGION-209", Role: "tester"}
	stall := supervise.AdoptionBackgroundStall{
		AdoptionBackgroundHold: supervise.AdoptionBackgroundHold{
			Holder: "legion-legion-legion-209-implementer",
			Since:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		},
		DeliveryID: "outbox:1", Phase: phase.Testing, Age: 4 * time.Hour, Turn: true,
	}
	ctx := context.Background()
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, stall); err != nil || !written {
		t.Fatalf("first turn notice: written=%v, err=%v; want one queued notice", written, err)
	}

	notice := soleNoticeRow(t, pool, record.WorkerBackgroundStalledNotice).notice
	if notice.Kind != record.WorkerBackgroundStalledNotice || notice.Role != waiting.Role || notice.Phase != phase.Testing {
		t.Fatalf("turn notice header = %+v, want kind %q role %q phase %q", notice, record.WorkerBackgroundStalledNotice, waiting.Role, phase.Testing)
	}
	for _, want := range []string{stall.DeliveryID, string(waiting.Token), string(stall.Holder), "4h0m0s", "turn or send in flight", "still waits"} {
		if !strings.Contains(notice.Reason, want) {
			t.Fatalf("turn notice reason = %q, want it to contain %q", notice.Reason, want)
		}
	}
	lower := strings.ToLower(notice.Reason)
	for _, forbid := range []string{"background", "reported", "end the job"} {
		if strings.Contains(lower, forbid) {
			t.Fatalf("turn notice reason = %q, must not mention %q", notice.Reason, forbid)
		}
	}

	// The prior daemon delivered the first notice, then the holder changed and a restart reset the
	// in-memory wait clock for the same delivery.
	if _, err := pool.Exec(ctx, "delete from outbox where issue = $1", waiting.Issue); err != nil {
		t.Fatalf("remove delivered notice: %v", err)
	}
	stall.Holder = "legion-legion-legion-209-reviewer"
	stall.Since = stall.Since.Add(5 * time.Hour)
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, stall); err != nil || written {
		t.Fatalf("same delivery after holder change and restart: written=%v, err=%v; want no second notice", written, err)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox holds %d rows after duplicate turn notice, want none", rows)
	}

	// A background notice on the same delivery keeps its own event key.
	bg := stall
	bg.Turn = false
	bg.HolderGeneration = 1
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, bg); err != nil || !written {
		t.Fatalf("background notice on same delivery: written=%v, err=%v; want one queued notice", written, err)
	}

	// A new delivery starts a new turn-notice key.
	stall.DeliveryID = "outbox:2"
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, stall); err != nil || !written {
		t.Fatalf("new delivery turn notice: written=%v, err=%v; want one queued notice", written, err)
	}
	if rows := outboxRows(t, pool); rows != 2 {
		t.Fatalf("outbox holds %d rows after background and new-delivery turn notices, want 2", rows)
	}
}
