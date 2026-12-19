package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	for _, want := range []string{stall.DeliveryID, string(waiting.Token), string(stall.Holder)} {
		if !strings.Contains(notice.Reason, want) {
			t.Fatalf("turn notice reason = %q, want it to contain %q", notice.Reason, want)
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

	bg := stall
	bg.Turn = false
	bg.HolderGeneration = 1
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, bg); err != nil || !written {
		t.Fatalf("background notice on same delivery: written=%v, err=%v; want one queued notice", written, err)
	}

	stall.DeliveryID = "outbox:2"
	if written, err := boot().adoptionBackgroundStalled(ctx, waiting, stall); err != nil || !written {
		t.Fatalf("new delivery turn notice: written=%v, err=%v; want one queued notice", written, err)
	}
	if rows := outboxRows(t, pool); rows != 2 {
		t.Fatalf("outbox holds %d rows after background and new-delivery turn notices, want 2", rows)
	}
}

// A send the adoption gate refused past worker_background_hours (supervise's refuseHeldSend) is
// told to the project's controller in a controller notice of kind adoption-refused, a wake, which
// names the waiting claim, its task, the holder and what holds. One hold is told once for each
// launch of the waiting claim and each bound period, across a restart, whoever holds: the same
// hold, launch and period told again writes nothing, and a new launch, a further period or a new
// hold of the same task in the same launch (another first hold) is told.
func TestAnAdoptionRefusalTellsTheControllerOncePerLaunchAndBound(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	boot := func() plan {
		w := &workflowRuntime{pool: pool, records: record.NewStore(), dispatchProject: "LEGION"}
		return plan{enqueueOnce: w.enqueueOutboxOnce}
	}
	waiting := supervise.Claim{Token: "legion-legion-legion-209-tester", Issue: "LEGION-209", Role: "tester", Generation: 3}
	refusal := supervise.AdoptionRefusal{
		DeliveryID: "outbox:1", Phase: phase.Testing, Holder: "legion-legion-legion-209-implementer",
		Hold:      "legion-legion-legion-209-implementer reported background work (subagent) running at 2026-01-01T00:00:00Z",
		FirstHeld: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Age: 4 * time.Hour, Bound: 4 * time.Hour, Period: 1,
	}
	ctx := context.Background()
	if written, err := boot().adoptionRefused(ctx, waiting, refusal); err != nil || !written {
		t.Fatalf("first refusal: written=%v, err=%v; want one queued controller notice", written, err)
	}
	rows, err := pool.Query(ctx, `select id, kind, issue, payload from outbox where kind = $1`, string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read the controller notice rows: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil || len(queued) != 1 {
		t.Fatalf("controller notice rows = %+v, %v; want one", queued, err)
	}
	payload, err := record.DecodeOutboxPayload(queued[0])
	if err != nil {
		t.Fatalf("decode the controller notice row: %v", err)
	}
	notice, ok := payload.(record.ControllerNotice)
	if !ok || notice.Kind != record.AdoptionRefusedNotice || notice.Role != waiting.Role || notice.Phase != phase.Testing || queued[0].Issue != waiting.Issue {
		t.Fatalf("controller notice = %T %+v on %s, want an adoption-refused notice of the tester's testing task on %s", payload, notice, queued[0].Issue, waiting.Issue)
	}
	if class, classed := record.ControllerNoticeClass(notice.Kind); !classed || class != record.ClassWake {
		t.Fatalf("the class of %s = %q, %t; want a wake", notice.Kind, class, classed)
	}
	for _, want := range []string{refusal.DeliveryID, string(waiting.Token), string(refusal.Holder), "subagent", "worker_background_hours"} {
		if !strings.Contains(notice.Reason, want) {
			t.Fatalf("the controller notice's reason %q names no %q", notice.Reason, want)
		}
	}

	// The controller took the notice, and the daemon restarted.
	if _, err := pool.Exec(ctx, "delete from outbox where issue = $1", waiting.Issue); err != nil {
		t.Fatalf("remove the delivered notice: %v", err)
	}
	refusal.Holder, refusal.Hold = "legion-legion-legion-209-architect", "legion-legion-legion-209-architect reported background work (async-job) running"
	if written, err := boot().adoptionRefused(ctx, waiting, refusal); err != nil || written {
		t.Fatalf("the same launch and period after a restart, another holder: written=%v, err=%v; want no second notice", written, err)
	}
	waiting.Generation++
	if written, err := boot().adoptionRefused(ctx, waiting, refusal); err != nil || !written {
		t.Fatalf("a new launch of the waiting claim: written=%v, err=%v; want a new notice", written, err)
	}
	refusal.Period++
	if written, err := boot().adoptionRefused(ctx, waiting, refusal); err != nil || !written {
		t.Fatalf("a further bound: written=%v, err=%v; want a new notice", written, err)
	}
	refusal.Period, refusal.FirstHeld = 1, refusal.FirstHeld.Add(9*time.Hour)
	if written, err := boot().adoptionRefused(ctx, waiting, refusal); err != nil || !written {
		t.Fatalf("a second hold of the task in the same launch, at its first bound: written=%v, err=%v; want a new notice", written, err)
	}
	if rows := outboxRowsOfKind(t, pool, waiting.Issue, record.OutboxKindControllerNotice); rows != 3 {
		t.Fatalf("outbox holds %d controller notices after the new launch, the further bound and the second hold, want 3", rows)
	}
}
