package daemon

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestMigratedLegacyNoticeDoesNotDescribeALaterStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testdb.Database(t, "legacy_notice_deploy")
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	widened := false
	for _, migration := range all {
		if migration.Version >= 20261219212515 {
			break
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply earlier migration %s: %v", migration.Name, err)
		}
	}
	if err := st.BuildClaimIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	pool, records := st.Pool(), record.NewStore()
	noticeTree(t, pool, records, false)
	version := record.PlanVersion{Issue: "LEGION-1", Generation: 1, Version: 1, ArtifactID: "plan-1", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), GivenAt: time.Now()}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	tasks := []record.PlanTask{
		{Issue: "LEGION-1", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "a", State: record.TaskRunning, Place: place},
		{Issue: "LEGION-1", Generation: 1, Task: "b", PlanVersion: 1, BlockText: "b", State: record.TaskRunning, Place: place},
	}
	steps := []record.PlanStep{
		{Issue: "LEGION-1", Generation: 1, Task: "a", Position: 1, Role: "reviewer", Agent: "reviewer", Type: planmodel.TypeReview},
		{Issue: "LEGION-1", Generation: 1, Task: "b", Position: 1, Role: "reviewer", Agent: "reviewer-2", Type: planmodel.TypeReview},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state = 'held', hold_reason = case when task = 'a' then 'escalated' else '' end where issue = 'LEGION-1'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set phase = 'held', held_from = 'reviewing', hold_reason = 'escalated' where key = 'LEGION-1'`)
		return err
	}); err != nil {
		t.Fatalf("seed the earlier release: %v", err)
	}
	original := record.Notice{Kind: "held", Role: claim.RoleReviewer, Phase: phase.Reviewing, Reason: "escalated",
		Summary: "the original held notice", Escalation: "the original escalation's exact words"}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", original, time.Now()))
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("deploy the migration: %v", err)
	}
	var unchanged bool
	if err := pool.QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, row.ID, row.Payload).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("migration changed the queued payload: equal=%t error=%v", unchanged, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, "LEGION-1", 1)
		if err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			task, ok := stored.TaskOf(id)
			if !ok || task.State != record.TaskRunning {
				t.Fatalf("task %s after migration = %+v, want running", id, task)
			}
		}
		b, _ := stored.TaskOf("b")
		return records.StopTask(ctx, tx, b.ID, "owner stopped task b after the deploy", record.StopOwner)
	}); err != nil {
		t.Fatalf("stop task b after migration: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("deliver the queued notice: %v", err)
	}
	_, sent := publisher.snapshot()
	if len(sent) != 1 {
		t.Fatalf("delivered %+v, want one notice", sent)
	}
	notice, ok := sent[0].payload.(record.Notice)
	if !ok || notice.Kind != "held" || notice.Escalation != original.Escalation || !strings.Contains(notice.Summary, original.Summary) ||
		!strings.Contains(notice.Summary, "may no longer apply") || sent[0].message != "earlier hold on LEGION-1 (historical)" {
		t.Fatalf("delivered %q with %+v, want the original escalation in a historical notice", sent[0].message, sent[0].payload)
	}
	if err := pool.QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, row.ID, row.Payload).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("delivery changed the queued payload: equal=%t error=%v", unchanged, err)
	}
}
