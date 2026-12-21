package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A root whose default task has passed its last step waits before its retro for the issue beneath
// it, in awaiting_children on the child input wait the obsolete-holds migration writes in place of
// an earlier release's hold for its children (store migration 20261221162813_obsolete_holds: the
// wait's start and owner, no children, no task and no reason), and the board shows the status of
// its last step. An outside session moves the board, which the daemon re-asserts its own status
// over and which leaves the wait as it stands; then the last issue beneath the root leaves, and
// the retro the wait held lands on the board: Dispatch reads retro. The control has no move, so
// the same check is seen to pass where the board was never moved. Nothing posted beside the board
// carries the architect's rules for ending a child. The root's status rows then run through the
// outbox's own status executor against the board, oldest first, as the outbox runs an issue's
// status writes one at a time in the order they were made: each row queued before the release is
// still waiting when the release queues its own. The earlier release's case of a person's todo on
// the held root, set back with the hold's why, is gone with that hold: no writer of this release
// holds a root for its children or writes that why.
func TestTheRetroThatEndsAChildrenHoldLandsOnTheBoard(t *testing.T) {
	t.Parallel()
	const rootKey, childKey = "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name string
		// moved is the status the board is moved to before the last issue leaves, "" for none, and
		// session the session that moves it.
		moved, session string
	}{
		{name: "an outside session's status on the waiting root, then the last issue beneath it leaves", moved: "in_progress", session: "ses-outside"},
		{name: "control: the last issue beneath it leaves with the board never moved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Linger: time.Hour, Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			parent := rootKey
			root := record.Issue{Key: rootKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION",
				Title: "root", Phase: phase.AwaitingChildren, ChildrenWait: &record.ChildrenWait{Start: phase.Retro, Since: now.Add(-time.Hour)}, Generation: 1,
				Status: "needs_review", DispatchStatus: "needs_review", Rank: "A", LastDispatchSeq: 1, HandedOver: true}
			child := record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: rootKey, Project: "LEGION",
				Title: "child", Parent: &parent, Phase: phase.Reviewing, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
				Rank: "B", LastDispatchSeq: 1, HandedOver: true}
			if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: rootKey, Generation: 1, Source: record.PlanSourceDefault, GivenAt: now.Add(-2 * time.Hour)}
				task := record.PlanTask{Issue: rootKey, Generation: 1, Task: "default", BlockText: "The project's default steps.", StepsByDefault: true,
					State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceRetro}}
				steps := []record.PlanStep{
					{Issue: rootKey, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementation"},
					{Issue: rootKey, Generation: 1, Task: "default", Position: 2, Role: "reviewer", Type: "review"},
				}
				seed := func(issue record.Issue) error {
					_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
					return err
				}
				// The root's own plan is written first, so the seed names its one task the wait's
				// owner and stands it at its retro, which the wait holds.
				for _, put := range []error{
					records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps),
					seed(root),
					seed(child),
				} {
					if put != nil {
						return put
					}
				}
				// The run walks the line whose retro comes before the merge, as the hold's retro did,
				// so the wait holds the retro's start (run_retros.retro_beside_merge false).
				if _, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge) values ($1, 1, $1, $2, false)
					on conflict (issue, generation) do update set retro_beside_merge = false`, rootKey, now.Add(-2*time.Hour)); err != nil {
					return err
				}
				_, err := records.OpenTreeLifecycle(ctx, tx, "legion", rootKey, treelifecycle.AuthorityWorkflow)
				return err
			}); err != nil {
				t.Fatalf("seed the waiting root, the child beneath it and the root's plan: %v", err)
			}
			board := &boardDispatch{status: "needs_review"}
			runner := &outbox{pool: pool, records: records, dispatch: board, dispatchProject: "LEGION",
				handlers: []intake.Handler{engine, admission}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			apply := func(id string, fact intake.DispatchIssue) {
				t.Helper()
				if result, err := intake.ApplyFact(ctx, pool, "dispatch", id, fact, engine, admission); err != nil || result.Refusal != nil {
					t.Fatalf("apply %s = %+v, %v; want it taken", id, result.Refusal, err)
				}
				settleOwedPasses(t, pool, engine, admission)
			}
			// writeRootStatuses runs each status row of the root the outbox holds, oldest first, under
			// a lease, and finishes it, as the outbox's status lane does.
			writeRootStatuses := func() {
				t.Helper()
				var rows []record.OutboxRow
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					rows, err = records.PendingStatusWrites(ctx, tx, "LEGION")
					return err
				}); err != nil {
					t.Fatalf("read the status rows: %v", err)
				}
				for _, row := range rows {
					if row.Issue != rootKey {
						continue
					}
					row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
					if err := runner.execute(ctx, row); err != nil {
						t.Fatalf("run the status row %d of %s: %v", row.ID, rootKey, err)
					}
					if _, err := pool.Exec(ctx, "delete from outbox where id = $1", row.ID); err != nil {
						t.Fatalf("finish the status row %d: %v", row.ID, err)
					}
				}
			}
			stored := func(key string) record.Issue {
				t.Helper()
				return *storedIssueOf(t, ctx, pool, records, key)
			}

			if tc.moved != "" {
				board.status = tc.moved
				apply("root-moved", intake.DispatchIssue{Key: rootKey, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
					Status: tc.moved, Title: "root", Rank: "A", HandedOver: true, ActorSession: tc.session})
				if got := stored(rootKey); got.Phase != phase.AwaitingChildren || !got.WaitsOnChildren() || got.ChildrenWait.Start != phase.Retro {
					t.Fatalf("%s after the board moved to %s stands in %s with wait %+v, want it still waiting on its children before its retro", rootKey, tc.moved, got.Phase, got.ChildrenWait)
				}
			}
			apply("child-done", intake.DispatchIssue{Key: childKey, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed",
				Status: "done", Title: "child", Parent: rootKey, Rank: "B", HandedOver: true})
			if got := stored(rootKey); got.Phase != phase.Retro || got.ChildrenWait != nil || got.Hold != nil {
				t.Fatalf("%s after the last issue beneath it left stands in %s with wait %+v and hold %+v, want its retro started", rootKey, got.Phase, got.ChildrenWait, got.Hold)
			}
			writeRootStatuses()
			if board.status != "retro" {
				t.Fatalf("Dispatch reads %s as %q once its retro started, want retro", rootKey, board.status)
			}
			for _, post := range board.posted {
				if strings.Contains(post, record.EndChildRule) || strings.Contains(post, record.StatusNotTakenYet) {
					t.Errorf("Dispatch was posted %q, which carries the architect's rules for ending a child: a person reads it", post)
				}
			}
		})
	}
}
