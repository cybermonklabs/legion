package workflowcore_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// gateCheckingEngine checks the locks on a different connection while the real carrier runs.
type gateCheckingEngine struct {
	workflowcore.Engine
	pool *pgxpool.Pool
	seen atomic.Int32
}

func (c *gateCheckingEngine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	other, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = other.Rollback(context.Background()) }()
	var barrier, factLock, ownTree, otherTree bool
	if err := other.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(1208004, hashtext($1)),
		pg_try_advisory_xact_lock(hashtext('legion.apply_fact')),
		pg_try_advisory_xact_lock(1208003, hashtext('tree/' || $2)),
		pg_try_advisory_xact_lock(1208003, hashtext('tree/' || $3))`,
		testpg.Project, issue, otherLockIssue).Scan(&barrier, &factLock, &ownTree, &otherTree); err != nil {
		return err
	}
	if !barrier || !factLock || ownTree {
		return fmt.Errorf("composed carrier's independent probe took shared barrier=%t, global fact lock=%t, own tree=%t; want true, true, false",
			barrier, factLock, ownTree)
	}
	if !otherTree {
		return fmt.Errorf("the carrier held unrelated tree %s", otherLockIssue)
	}
	c.seen.Add(1)
	return c.Engine.Enqueue(ctx, tx, issue, payload)
}

const otherLockIssue = "LEGION-209"

func seedLockTree(r *rig, key string) {
	r.t.Helper()
	recordtest.Seed(r.t, r.pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: key, Project: rigProject, Title: key, Phase: phase.Planning, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Planning)
}

func seedOtherRestingRoot(r *rig, ancestor string) {
	r.t.Helper()
	seedLockTree(r, otherLockIssue)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: otherLockIssue, Step: record.DesignStepSpec, ArtifactID: "other-spec",
			LatestVersion: 1, EverOpened: true, RestsOn: []string{ancestor}}); err != nil {
			return err
		}
		roots, err := record.RestingRoots(ctx, tx, records, ancestor)
		if err != nil {
			return err
		}
		if len(roots) != 1 || roots[0].Key != otherLockIssue {
			return fmt.Errorf("seeded resting roots on %s = %+v, want only %s", ancestor, roots, otherLockIssue)
		}
		return nil
	})
}

func seedComposition(r *rig) {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state) values ($1, $2, '{}')`,
			workflowcore.Name, rigProject)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into core_issue_tables (core, project, issue, state)
			values ($1, $2, $3, '{}')`, workflowcore.Name, rigProject, issueKey)
		return err
	})
}

func lockCheckingRunner(r *rig) (*workflowRunner, *gateCheckingEngine) {
	r.t.Helper()
	records := record.NewStore()
	flow := &gateCheckingEngine{Engine: engine.New(records, engine.Config{Project: rigProject, Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core),
		pool: r.pool}
	return workflowcore.Runner(r.facts, workflowcore.New(records, flow)).WithClock(r.clock), flow
}

// A direct composed apply holds the subject's tree while the carrier writes, not the exclusive
// barrier or the global fact key.
func TestADirectComposedApplyHoldsItsTreeWithoutTheExclusiveBarrier(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	seedComposition(r)
	const otherAncestor = "LEGION-210"
	seedLockTree(r, otherAncestor)
	seedOtherRestingRoot(r, otherAncestor)
	runner, flow := lockCheckingRunner(r)
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	if flow.seen.Load() == 0 {
		t.Fatal("no real outbox carrier ran; the tree key was not checked")
	}
	if starts := r.starts(); len(starts) != 1 || starts[0].Obligation == nil {
		t.Fatalf("starts = %+v, want the implementer's start carrying the owed obligation", starts)
	}
}

func TestApplyInRefusesAnUnheldRestingRootOnTheSubject(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	seedComposition(r)
	seedOtherRestingRoot(r, issueKey)
	runner := r.runner()
	event := workflowcore.Event(issueKey, workflow.NewReport(0, report))

	abort := errors.New("roll back without retrying the shared apply")
	var refusal error
	if err := store.TransactScoped(t.Context(), r.facts, "test an uncovered resting root", treelock.ForIssues(issueKey), func(ctx context.Context, tx pgx.Tx) error {
		_, refusal = runner.ApplyIn(ctx, tx, issueKey, report.Key, event)
		return abort
	}); !errors.Is(err, abort) || !errors.Is(refusal, treelock.ErrNeedsExclusive) || !strings.Contains(refusal.Error(), "load the state:") {
		t.Fatalf("apply holding only %s, with %s resting on it = %v (outer: %v); want a scope refusal while loading the state",
			issueKey, otherLockIssue, refusal, err)
	}

	if err := store.TransactScoped(t.Context(), r.facts, "test a covered resting root", treelock.ForIssues(issueKey, otherLockIssue), func(ctx context.Context, tx pgx.Tx) error {
		result, err := runner.ApplyIn(ctx, tx, issueKey, report.Key, event)
		if err != nil {
			return fmt.Errorf("apply holding both trees, without an exclusive retry: %v", err)
		}
		if !result.Spent || result.Repeat {
			return fmt.Errorf("apply holding both trees = %+v, want the first application of the report", result)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestApplyInRequiresCoverageOfRelevantDispatchChildren(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		tree   string
		status string
		open   bool
	}{
		{name: "open in the subject's tree", tree: issueKey, status: "todo", open: true},
		{name: "open in another tree", tree: otherLockIssue, status: "todo", open: true},
		{name: "open but known only to Dispatch", status: "todo", open: true},
		{name: "unreleased in the backlog", status: "backlog", open: true},
		{name: "shown done by Dispatch", tree: otherLockIssue, status: "done"},
		{name: "shown in icebox by Dispatch", tree: otherLockIssue, status: "icebox"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r, report := planned(t)
			seedComposition(r)
			if test.tree != "" {
				parent := issueKey
				recordtest.Seed(t, r.pool, record.Issue{Key: otherLockIssue, Repo: "sjawhar/legion", DefaultBranch: "main",
					GitHubRepo: "sjawhar/legion", Tree: test.tree, Parent: &parent, Project: rigProject, Title: "child",
					Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "V1", LastDispatchSeq: 1}, phase.Implementing)
			}
			r.openChild(otherLockIssue, test.status)
			runner := r.runner()
			event := workflowcore.Event(issueKey, workflow.NewReport(0, report))
			scope := treelock.ForIssues(issueKey)
			if test.open && test.tree != issueKey {
				abort := errors.New("roll back the uncovered apply without retrying")
				var refusal error
				err := store.TransactScoped(t.Context(), r.facts, "test an uncovered Dispatch child", scope, func(ctx context.Context, tx pgx.Tx) error {
					_, refusal = runner.ApplyIn(ctx, tx, issueKey, report.Key, event)
					return abort
				})
				if !errors.Is(err, abort) || !errors.Is(refusal, treelock.ErrNeedsExclusive) || !strings.Contains(refusal.Error(), "load the state:") {
					t.Fatalf("apply without the Dispatch child's coverage = %v (transaction: %v); want a scope refusal while loading", refusal, err)
				}
				scope.Resting = &treelock.RestingRef{ChildrenOf: []string{issueKey}}
			}
			if err := store.TransactScoped(t.Context(), r.facts, "test a covered Dispatch child", scope, func(ctx context.Context, tx pgx.Tx) error {
				if err := treelock.ProjectRead(ctx); !errors.Is(err, treelock.ErrNeedsExclusive) {
					return fmt.Errorf("the covered apply did not take a shared scope: project read = %v", err)
				}
				result, err := runner.ApplyIn(ctx, tx, issueKey, report.Key, event)
				if err != nil {
					return fmt.Errorf("apply with the Dispatch child's coverage, without an exclusive retry: %v", err)
				}
				if !result.Spent || result.Repeat {
					return fmt.Errorf("apply with the Dispatch child's coverage = %+v, want the first application of the report", result)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			starts := r.starts()
			if test.open {
				if len(starts) != 0 {
					t.Fatalf("starts = %+v, want none while the Dispatch child is open", starts)
				}
				if n := r.count(`select count(*) from issues where key = $1 and children_wait_children = array[$2]::text[]`, issueKey, otherLockIssue); n != 1 {
					t.Fatalf("the applied report left %d waits naming child %s, want one", n, otherLockIssue)
				}
			} else if len(starts) != 1 || starts[0].Phase != phase.Implementing {
				t.Fatalf("starts = %+v, want the implementer's start after the child closed in Dispatch", starts)
			}
		})
	}
}

// A due work point tells its owner under the tree key, not under the old global fact key.
func TestAComposedPointHoldsItsTreeWithoutTheExclusiveBarrier(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	id, _ := opened(r, report)
	work := r.holding(id).point(t, composed.PointWork)
	r.clock.Set(wall(work.Due))
	runner, flow := lockCheckingRunner(r)
	if n, err := r.outboxPoints(runner, rigProject, wall(work.Due)); err != nil || n != 1 {
		t.Fatalf("run the work point = %d, %v; want 1, nil", n, err)
	}
	if flow.seen.Load() == 0 || r.acts(id).owner != 1 {
		t.Fatal("the work point did not enqueue an owner notice under the checked locks")
	}
}

// A caller holding a different tree cannot reach the issue's obligation table lock, even when the
// row already exists. A caller holding the subject's tree can apply the same report.
func TestApplyInRefusesAnUnheldTreeBeforeLockingComposition(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	seedLockTree(r, otherLockIssue)
	seedComposition(r)
	runner := r.runner()
	event := workflowcore.Event(issueKey, workflow.NewReport(0, report))
	before := outboxCount(t, r.pool)
	if err := store.TransactScoped(t.Context(), r.facts, "test an unrelated tree's apply", treelock.ForIssues(otherLockIssue), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := runner.ApplyIn(ctx, tx, issueKey, report.Key, event); !errors.Is(err, treelock.ErrNeedsExclusive) {
			return fmt.Errorf("apply under the other tree: %v; want the scope refusal", err)
		}
		var now int64
		return r.pool.QueryRow(ctx, `select now from core_issue_tables where core = $1 and project = $2
			and issue = $3 for update nowait`, workflowcore.Name, rigProject, issueKey).Scan(&now)
	}); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`select count(*) from core_subjects where subject = $1`, issueKey); n != 0 || outboxCount(t, r.pool) != before {
		t.Fatal("the refused apply left a subject row or changed the outbox")
	}
	if err := store.TransactScoped(t.Context(), r.facts, "test a covered subject's apply", treelock.ForIssues(issueKey), func(ctx context.Context, tx pgx.Tx) error {
		result, err := runner.ApplyIn(ctx, tx, issueKey, report.Key, event)
		if err != nil {
			return fmt.Errorf("apply under the subject's tree, without an exclusive retry: %v", err)
		}
		if !result.Spent || result.Repeat {
			return fmt.Errorf("the covered apply answered %+v, want the first application of the report", result)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A composed apply in a transaction store.TransactScoped did not open, which waited in no fact gate,
// is refused before it sends anything (treelock.ErrNotRunner), so even a caller that commits that
// transaction writes nothing of the apply.
func TestAComposedApplyInAPlainTransactionIsRefusedWithNothingWritten(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	records := record.NewStore()
	flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	runner := workflowcore.Runner(r.facts, workflowcore.New(records, flow)).WithClock(r.clock)
	before := outboxCount(t, r.pool)
	var refusal error
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.facts, func(ctx context.Context, tx pgx.Tx) error {
		_, refusal = runner.ApplyIn(ctx, tx, issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(refusal, treelock.ErrNotRunner) {
		t.Fatalf("the apply in a plain transaction answered %v, want treelock.ErrNotRunner", refusal)
	}
	if err := testpg.TransactNoBarrierYet(t.Context(), r.facts, func(ctx context.Context, tx pgx.Tx) error {
		_, refusal = runner.ApplyIn(ctx, tx, issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(refusal, treelock.ErrNeedsExclusive) {
		t.Fatalf("the apply in a runner-marked transaction with no take answered %v, want a scope refusal", refusal)
	}
	var events, subjects int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from core_events where key = $1), (select count(*) from core_subjects where subject = $2)`,
		report.Key, issueKey).Scan(&events, &subjects); err != nil {
		t.Fatal(err)
	}
	if after := outboxCount(t, r.pool); events != 0 || subjects != 0 || after != before {
		t.Fatalf("after the refused apply committed, core_events holds %d rows of its key, core_subjects %d of its issue and the outbox %d rows (%d before), want nothing written",
			events, subjects, after, before)
	}
}

// outboxCount is how many rows the outbox holds.
func outboxCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
