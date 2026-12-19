package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A lane can lease a start before its issue is handed over and hold the decoded
// old-generation payload while the hand-over carries the owe. Running that lane
// must leave the carried owe a start at the new generation, not close the owe
// as if the stale payload had been delivered.
func TestALeasedStartSurvivesItsIssuesHandover(t *testing.T) {
	t.Parallel()
	r := newChildArchitectRig(t)
	ctx := context.Background()
	child := r.member(doorChild, doorRoot, phase.Admitted, "todo", "B")
	r.put(child)
	engine := r.handlers[1].(*workflow.Engine)
	// Keep the orphan in the line until the leased lane has had its turn.
	r.handlers[2] = admit.New(r.records, engine, 1, "LEGION", quietLogger())
	r.runner.handlers = r.handlers
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, engine)
		issue, err := r.records.Issue(ctx, tx, doorChild)
		if err != nil {
			return err
		}
		if err := engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("start the child's first step: %v", err)
	}
	// The row is claimable when the lane takes it: the child holds its slot.
	holdSlot(t, r.pool, doorChild)
	var row record.OutboxRow
	row.Issue, row.Kind, row.LeaseToken = doorChild, record.OutboxKindSupervise, "handover-test"
	if err := r.pool.QueryRow(ctx, `update outbox set lease_token = $2, lease_until = now() + interval '1 hour'
		where id = (select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and coalesce((payload->>'owedEffect')::bigint, 0) > 0 order by id limit 1)
		returning id, payload, next_at, created_at, lease_until`, doorChild, row.LeaseToken).
		Scan(&row.ID, &row.Payload, &row.NextAt, &row.CreatedAt, &row.LeaseUntil); err != nil {
		t.Fatalf("lease the child's owed start: %v", err)
	}
	var payload record.SuperviseRequest
	if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.Generation != 1 || payload.OwedEffect == 0 {
		t.Fatalf("leased start = %+v, %v; want an owed start of generation 1", payload, err)
	}
	filler := record.Issue{Key: doorBlocker, Tree: doorBlocker, Project: "LEGION", Title: "filler", Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1}
	r.put(filler)
	openTree(t, r.pool, "LEGION", doorBlocker)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		root, err := r.records.Issue(ctx, tx, doorRoot)
		if err != nil {
			return err
		}
		until := time.Now().Add(time.Hour)
		root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, "done", "done", &until
		if err := recordtest.WriteIssue(ctx, tx, r.records, *root); err != nil {
			return err
		}
		if err := r.records.ReleaseSlot(ctx, tx, doorRoot); err != nil {
			return err
		}
		if err := r.records.ReleaseSlot(ctx, tx, doorChild); err != nil {
			return err
		}
		return r.records.PutHandover(ctx, tx, record.Handover{Issue: doorChild, Tree: doorRoot, Generation: 1})
	}); err != nil {
		t.Fatalf("finish the root and queue the hand-over: %v", err)
	}
	holdSlot(t, r.pool, doorBlocker)
	result, err := intake.ApplyFact(ctx, r.pool, "test", "carry-leased-start", intake.Handover{Issue: doorChild, Tree: doorRoot, Generation: 1}, r.handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the hand-over: %+v, %v", result.Refusal, err)
	}
	var generation int64
	if err := r.pool.QueryRow(ctx, `select generation from core_live_obligations where core='workflow' and issue=$1 and kind='step' and episode=$2`, doorChild, payload.OwedEffect).Scan(&generation); err != nil || generation != 2 {
		var issue, owes, starts string
		if readErr := r.pool.QueryRow(ctx, `select
			(select concat(tree, '/', generation, '/', phase) from issues where key=$1),
			coalesce((select string_agg(concat(episode, '@', generation), ',') from core_live_obligations where core='workflow' and kind='step' and issue=$1), ''),
			coalesce((select string_agg(payload::text, E'\\n') from outbox where issue=$1 and kind='supervise' and payload->>'op'='start'), '')`, doorChild).Scan(&issue, &owes, &starts); readErr != nil {
			t.Fatal(readErr)
		}
		t.Fatalf("carried owe generation = %d, %v; want 2 before the lane runs; issue %s, owes [%s], starts [%s]", generation, err, issue, owes, starts)
	}
	// A lane that passed its first fence before the hand-over can also report
	// an old-generation delivery after the carry. It must not close the owe.
	if err := r.runner.owedDelivered(ctx, doorChild, core.EffectID(payload.OwedEffect), 1, time.Now()); err != nil {
		t.Fatalf("report the old lane's delivery: %v", err)
	}
	if err := r.pool.QueryRow(ctx, `select generation from core_live_obligations where core='workflow' and issue=$1 and kind='step' and episode=$2`, doorChild, payload.OwedEffect).Scan(&generation); err != nil || generation != 2 {
		t.Fatalf("after the old lane's delivery the carried owe is generation %d, %v; want 2", generation, err)
	}
	// Run the payload already decoded by the lane and settle it under its lease.
	r.runner.settle(ctx, row, r.runner.run(ctx, row))
	var owes, starts int
	if err := r.pool.QueryRow(ctx, `select count(*) from core_live_obligations where core='workflow' and issue=$1 and kind='step' and episode=$2 and generation=2`, doorChild, payload.OwedEffect).Scan(&owes); err != nil {
		t.Fatal(err)
	}
	if err := r.pool.QueryRow(ctx, `select count(*) from outbox where issue=$1 and kind='supervise' and payload->>'op'='start' and (payload->>'owedEffect')::bigint=$2 and (payload->>'generation')::bigint=2`, doorChild, payload.OwedEffect).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if owes != 1 || starts != 1 {
		t.Fatalf("after the leased lane runs: carried owe=%d, generation-2 starts=%d; want one of each", owes, starts)
	}
	// Control: a delivery of the current generation must still close the
	// episode, so the old lane was fenced rather than all deliveries ignored.
	if err := r.runner.owedDelivered(ctx, doorChild, core.EffectID(payload.OwedEffect), 2, time.Now()); err != nil {
		t.Fatalf("deliver the current generation's start: %v", err)
	}
	if err := r.pool.QueryRow(ctx, `select count(*) from core_live_obligations where core='workflow' and issue=$1 and kind='step' and episode=$2`, doorChild, payload.OwedEffect).Scan(&owes); err != nil || owes != 0 {
		t.Fatalf("after current-generation delivery: owe=%d, %v; want it closed", owes, err)
	}
}
