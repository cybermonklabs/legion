package workflowcore_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const otherTreeIssue = "LEGION-209"

func seedOtherTree(t *testing.T, r *rig) {
	t.Helper()
	recordtest.Seed(t, r.pool, record.Issue{Key: otherTreeIssue, Tree: otherTreeIssue, Project: "LEGION", Title: "second",
		Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Phase: phase.Planning, Status: "in_progress", Rank: "U", Generation: 1}, phase.Planning)
}

func TestComposedApplyReplaysItsResultUnderItsTreeFence(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	// Fresh workflow events also read the roots of other trees that rest on this issue.
	// A repeat reads the kept result without reloading the workflow state.
	r.apply(report.Key, workflow.NewReport(0, report))
	attempts := 0
	err := store.TransactScoped(t.Context(), r.facts, "apply a workflow report", treelock.ForTrees(issueKey), func(ctx context.Context, tx pgx.Tx) error {
		attempts++
		result, err := r.runner().ApplyIn(ctx, tx, issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
		if err == nil && !result.Repeat {
			t.Error("the composed runner applied its spent event again")
		}
		return err
	})
	if err != nil || attempts != 1 {
		t.Fatalf("composed apply under its own tree: %d attempts, %v; want one attempt and no refusal", attempts, err)
	}
	if n := r.count(`select count(*) from core_live_obligations where issue = $1`, issueKey); n != 1 {
		t.Fatalf("the committed apply wrote %d live obligations for %s, want one", n, issueKey)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and issue = $1`, issueKey); n != 3 {
		t.Fatalf("the committed apply queued %d points on %s, want three", n, issueKey)
	}
}

func TestCoreEffectOfAnotherTreeIsRefusedBeforeRetry(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	seedOtherTree(t, r)

	stop := errors.New("do not retry this test's write")
	var writeErr error
	err := store.TransactScoped(t.Context(), r.facts, "write another tree's core effect", treelock.ForTrees(issueKey), func(ctx context.Context, tx pgx.Tx) error {
		_, writeErr = tx.Exec(ctx, `insert into core_effects (core, subject, id, kind, effect) values ($1, $2, 1, 'start', '{}')`, workflowcore.Name, otherTreeIssue)
		return stop
	})
	var pgErr *pgconn.PgError
	if !errors.Is(err, stop) || !errors.As(writeErr, &pgErr) || pgErr.Code != "LGT01" {
		t.Fatalf("another tree's core_effects write: %v; transaction: %v; want LGT01", writeErr, err)
	}
}

func TestComposedFirstUseDoesNotWaitForAnotherTree(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		seedSpent bool
	}{
		{name: "new project"},
		{name: "spent points from another subject", seedSpent: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r, report := planned(t)
			seedOtherTree(t, r)
			if test.seedSpent {
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `insert into core_events (core, subject, key, at, source_at, effects)
						values ($1, $2, 'point:LEGION:9', 0, 0, '[]'), ($1, $2, 'point:LEGION:40', 0, 0, '[]')`,
						workflowcore.Name, otherTreeIssue)
					return err
				})
			}
			holder := testpg.ForProject(testpg.OpenPool(t, r.pool.Config().ConnString()))
			ctx, cancel := context.WithTimeout(t.Context(), testpg.BarrierWaitBound)
			defer cancel()
			if err := store.TransactScoped(ctx, holder, "hold another tree during first use", treelock.ForIssues(otherTreeIssue),
				func(context.Context, pgx.Tx) error {
					// Use the outer context, not the holder's transaction context: these are independent facts.
					result, err := r.runner().Apply(ctx, issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
					if err != nil || !result.Spent || result.Repeat {
						return fmt.Errorf("first apply with %s still held: spent=%t repeat=%t, %v", otherTreeIssue, result.Spent, result.Repeat, err)
					}
					return nil
				}); err != nil {
				t.Fatal(err)
			}
			var ids []int64
			if err := r.pool.QueryRow(t.Context(), `select coalesce(array_agg((payload->>'id')::bigint order by (payload->>'id')::bigint), '{}')
				from outbox where issue = $1 and kind = 'core_point'`, issueKey).Scan(&ids); err != nil {
				t.Fatal(err)
			}
			if want := []int64{1, 2, 3}; !slices.Equal(ids, want) {
				t.Fatalf("first apply queued points %v, want %v from the issue's own counter", ids, want)
			}
		})
	}
}

func TestComposedFirstUseSerializesSameSubjectAndCompetingTrees(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	seedLockTree(r, otherTreeIssue)
	otherReport := report
	otherReport.Key = "handoff:LEGION-209:7:7:7:planner:planning:default:0:1:c1:"
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		run, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), otherTreeIssue, claim.RolePlanner,
			record.RunEntry{Entry: 1, Task: "plan the work", Given: "plan the work"}, epoch.Add(-time.Hour))
		otherReport.Claim = string(run.Claim)
		return err
	})
	if n := r.count(`select count(*) from core_obligation_tables where core = $1 and project = $2`, workflowcore.Name, rigProject); n != 0 {
		t.Fatalf("before first use the project has %d rows, want none", n)
	}

	secondPool := testpg.ForProject(testpg.OpenPool(t, r.pool.Config().ConnString())).(*store.Pool)
	otherPool := testpg.ForProject(testpg.OpenPool(t, r.pool.Config().ConnString())).(*store.Pool)
	ctx, cancel := context.WithTimeout(t.Context(), 3*testpg.BarrierWaitBound)
	defer cancel()
	apply := func(pool corerun.Pool, subject, key string, event workflow.Event) error {
		runner := workflowcore.Runner(pool, r.adapter()).WithClock(r.clock)
		return store.TransactScoped(ctx, pool, "apply a competing first-use fact", treelock.ForIssues(subject), func(ctx context.Context, tx pgx.Tx) error {
			result, err := runner.ApplyIn(ctx, tx, subject, key, workflowcore.Event(subject, event))
			if err != nil || !result.Spent || result.Repeat {
				return fmt.Errorf("apply %s in one tree-scoped attempt: spent=%t repeat=%t, %v", key, result.Spent, result.Repeat, err)
			}
			return nil
		})
	}
	appliedSecond, appliedOther := make(chan error, 1), make(chan error, 1)
	var deliveryKey string
	if err := store.TransactScoped(ctx, r.facts, "hold the first project table insert open", treelock.ForIssues(issueKey),
		func(firstCtx context.Context, tx pgx.Tx) error {
			result, err := r.runner().ApplyIn(firstCtx, tx, issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
			if err != nil || !result.Spent || result.Repeat {
				return fmt.Errorf("apply the first report in one tree-scoped attempt: spent=%t repeat=%t, %v", result.Spent, result.Repeat, err)
			}
			effects := workflowEffects(result.Effects)
			if len(effects) == 0 || effects[0].Kind != workflow.EffectOweTask {
				return fmt.Errorf("first report emitted %+v, want the owed task to deliver", effects)
			}
			id := effects[0].ID
			deliveryKey = workflowcore.DeliveredKey(id)
			go func() { appliedSecond <- apply(secondPool, issueKey, deliveryKey, workflow.NewDelivered(0, id)) }()
			go func() {
				appliedOther <- apply(otherPool, otherTreeIssue, otherReport.Key, workflow.NewReport(0, otherReport))
			}()

			// The same subject waits on its tree, so it cannot collide on the insert. The other
			// tree must reach the insert itself while the first project row is still uncommitted.
			pid := int32(tx.Conn().PgConn().PID())
			var sameTree, competingInsert bool
			var probeErr error
			ready := testwait.Holds(testpg.BarrierWaitBound, testwait.Poll, func() bool {
				probeErr = r.pool.QueryRow(ctx, `select
					exists (select from pg_locks l where not l.granted and l.locktype = 'advisory'
						and l.classid = 1208003 and $1 = any(pg_blocking_pids(l.pid))),
					exists (select from pg_locks l join pg_locks rel on rel.pid = l.pid
						where not l.granted and l.locktype = 'transactionid' and $1 = any(pg_blocking_pids(l.pid))
						and rel.granted and rel.mode = 'RowExclusiveLock'
						and rel.relation = 'core_obligation_tables'::regclass)`, pid).Scan(&sameTree, &competingInsert)
				return probeErr != nil || (sameTree && competingInsert)
			})
			if probeErr != nil {
				return fmt.Errorf("probe the first apply's lock waiters: %w", probeErr)
			}
			if !ready {
				return fmt.Errorf("before first commit PostgreSQL showed a tree waiter=%t and an insert waiter=%t; want both", sameTree, competingInsert)
			}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	for _, competing := range []struct {
		key  string
		done <-chan error
	}{{deliveryKey, appliedSecond}, {otherReport.Key, appliedOther}} {
		select {
		case err := <-competing.done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatalf("apply %s after the first commit: %v", competing.key, ctx.Err())
		}
	}

	if n := r.count(`select count(*) from core_obligation_tables where core = $1 and project = $2`, workflowcore.Name, rigProject); n != 1 {
		t.Fatalf("after the competing first uses the project has %d rows, want one", n)
	}
	if n := r.count(`select count(*) from core_issue_tables where core = $1 and project = $2`, workflowcore.Name, rigProject); n != 2 {
		t.Fatalf("after the competing first uses the project has %d issue tables, want two", n)
	}
	for _, applied := range []struct{ subject, key string }{
		{issueKey, report.Key}, {issueKey, deliveryKey}, {otherTreeIssue, otherReport.Key},
	} {
		if n := r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, applied.subject, applied.key); n != 1 {
			t.Errorf("fact %s on %s was recorded %d times, want once", applied.key, applied.subject, n)
		}
	}
	if n := r.count(`select count(*) from core_live_obligations where issue = $1`, issueKey); n != 0 {
		t.Errorf("delivery left %d live obligations on %s, want none", n, issueKey)
	}
	if n := r.count(`select count(*) from core_live_obligations where issue = $1`, otherTreeIssue); n != 1 {
		t.Errorf("the other report left %d live obligations on %s, want one", n, otherTreeIssue)
	}
}

func TestComposedFirstUseRefusesAnUncoveredSubject(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	seedOtherTree(t, r)
	adapter := workflowcore.Composed(r.adapter())
	const missing = "LEGION-210"
	for _, test := range []struct {
		name  string
		scope treelock.Scope
		check func(context.Context, pgx.Tx) error
	}{
		{
			name:  "another tree",
			scope: treelock.ForIssues(otherTreeIssue),
			check: func(ctx context.Context, tx pgx.Tx) error {
				_, err := adapter.LockComposition(ctx, tx, issueKey)
				if !errors.Is(err, treelock.ErrNeedsExclusive) {
					return fmt.Errorf("lock composition for %s under %s: %v; want an exclusive retry", issueKey, otherTreeIssue, err)
				}
				return nil
			},
		},
		{
			name:  "the issue key alone",
			scope: treelock.Scope{Kind: treelock.KindTrees, IssueKeys: []string{issueKey}},
			check: func(ctx context.Context, tx pgx.Tx) error {
				_, err := adapter.LockComposition(ctx, tx, issueKey)
				if !errors.Is(err, treelock.ErrNeedsExclusive) {
					return fmt.Errorf("lock composition for %s under its issue key alone: %v; want an exclusive retry", issueKey, err)
				}
				return nil
			},
		},
		{
			name:  "unrecorded issue",
			scope: treelock.ForIssueKey(missing),
			check: func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.runner().ApplyIn(ctx, tx, missing, "unrecorded", workflowcore.Event(missing, workflow.NewDelivered(0, 1)))
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "LGT03" {
					return fmt.Errorf("apply on unrecorded %s: %v; want a placement refusal", missing, err)
				}
				return nil
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := store.TransactScoped(t.Context(), r.facts, "try first use without the subject tree", test.scope, test.check); err != nil {
				t.Fatal(err)
			}
			if n := r.count(`select count(*) from core_obligation_tables where core = $1 and project = $2`, workflowcore.Name, rigProject); n != 0 {
				t.Fatalf("a refused first use wrote %d project rows, want none", n)
			}
		})
	}
}

func TestAPointCannotApplyOnAnotherIssueOfItsProject(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	seedOtherTree(t, r)
	id, _ := opened(r, report)
	work := r.holding(id).point(t, composed.PointWork)
	r.clock.Advance(time.UnixMilli(int64(work.Due)).Sub(r.clock.Now()))
	point := corerun.Point{Project: "LEGION", Issue: otherTreeIssue, ID: work.ID, Due: work.Due,
		Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, Point: work.Point}
	applied, err := r.runner().DeliverPoint(t.Context(), point)
	if applied || err == nil || !strings.Contains(err.Error(), "is an obligation of "+issueKey+", queued on "+otherTreeIssue) {
		t.Fatalf("deliver point on the other issue: applied %t, %v; want point ownership refusal", applied, err)
	}
	point.Issue = issueKey
	if applied, err := r.runner().DeliverPoint(t.Context(), point); err != nil || !applied {
		t.Fatalf("deliver the same point on its owning issue: applied %t, %v; want true, nil", applied, err)
	}
}
