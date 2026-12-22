package workflow

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// s5TakeTree is a tree the writer of a take writes in (takeCarried): a tree that runs, whose root
// LEGION-208 stands implementing (enterVerifying), and a lingering tree, whose root LEGION-208 is done
// and lingers while its member LEGION-209 stands merging (takeLingering). build records the tree and
// answers the issue whose plan the test seeds, and the engine.
type s5TakeTree struct {
	name    string
	lingers bool
	build   func(t *testing.T, pool *pgxpool.Pool) (record.Issue, *Engine)
}

func s5TakeTrees() []s5TakeTree {
	return []s5TakeTree{
		{name: "a tree that runs", build: func(t *testing.T, pool *pgxpool.Pool) (record.Issue, *Engine) {
			return stepRoot(t, pool, phase.Implementing), noCheckEngine()
		}},
		{name: "a lingering tree", lingers: true, build: func(t *testing.T, pool *pgxpool.Pool) (record.Issue, *Engine) {
			until := mergeCloseNow.Add(time.Hour)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 7, Status: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {})
			return child, New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
				Clock: func() time.Time { return mergeCloseNow }}, nil, testCore)
		}},
	}
}

// s5Written is what the writer of a take left in its transaction (s5WriteTake): its own answer, and
// the issue and its plan as the transaction then held them.
type s5Written struct {
	wrote error
	issue record.Issue
	plan  *record.StoredPlan
}

// s5WriteTake writes the take of the merge of task a of key, its own pull request #44 merged to main,
// with the writer of tree's kind (enterVerifying, or takeLingering in a lingering tree, as takeCarried
// routes it) and the core's final as given, on a's scope and the record's row of #44, in one fact's
// transaction (Engine.OpenFact) that is then rolled back, and answers what the writer left
// (s5Written). It reads the writer's write alone: the take's assertion (tookAsChosen) that follows
// the writer in takeCarried is not run.
func s5WriteTake(t *testing.T, pool *pgxpool.Pool, engine *Engine, tree s5TakeTree, key string, final bool) s5Written {
	t.Helper()
	write := engine.enterVerifying
	if tree.lingers {
		write = engine.takeLingering
	}
	var got s5Written
	err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("%s is not recorded", key)
		}
		s, err := engine.scopeOf(ctx, tx, *issue, "a")
		if err != nil {
			return err
		}
		pr, err := engine.store.PullRequestRowByNumber(ctx, tx, "sjawhar/legion", 44)
		if err != nil {
			return err
		}
		if pr == nil || !record.IssueMerged(pr) {
			return fmt.Errorf("premise: a's own pull request #44 is %+v, want it merged to main", pr)
		}
		if got.wrote = write(ctx, tx, s, pr, final); got.wrote != nil {
			return errReaderRolledBack
		}
		written, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		got.issue = *written
		if got.plan, err = engine.store.Plan(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		return errReaderRolledBack
	})
	if !errors.Is(err, errReaderRolledBack) {
		t.Fatalf("the transaction of the take of a's merge: %v", err)
	}
	return got
}

// S5 (INFRA-3570): the workflow core alone decides whether the take of a task's merge is the issue's
// last, and the writer of the take applies that decision (takeCarried) and does not judge it again
// from the plan. A take before the issue's last (final false) ends its task alone, done at its merge,
// and writes no own state of the issue's, even where the plan as the record holds it after the take
// would put the issue in verifying (every other task done, ownStateAfter). Here b stands done at its
// merge with its own pull request merged, a stands at its merge with its own merged, and the take of
// a's merge the writer is given is early. Each writer, in a tree that runs (enterVerifying) and in a
// lingering tree (takeLingering), answers no error and leaves a done at its merge, the issue's own
// state none (not verifying and not done), the issue out of verifying, and no task named as the one
// a verifying stands over. That record disagrees with the core, and the take's assertion refuses it
// after the writer (tookAsChosen, TestAnEarlyTakeWhoseRecordEndsTheIssueFailsTheFact), so the test
// reads the writer's write alone, in a transaction it rolls back.
//
// The fault this catches is a writer that judges the take from the plan (moveTask's ownStateAfter on
// the move to verifying), under which the early take writes the issue verifying over a.
func TestAnEarlyTakeWritesNoOwnStateWhereThePlanWouldVerify(t *testing.T) {
	t.Parallel()
	for _, tree := range s5TakeTrees() {
		t.Run(tree.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			issue, engine := tree.build(t, pool)
			s5Merges(t, pool, issue, s5TaskA(record.TaskRunning, s5AtMergePlace), s5Siblings()[1], "a")
			got := s5WriteTake(t, pool, engine, tree, issue.Key, false)
			if got.wrote != nil {
				t.Fatalf("the early take of a's merge on %s answered %v, want it written", issue.Key, got.wrote)
			}
			if got.plan == nil {
				t.Fatalf("after the early take of a's merge %s holds no plan", issue.Key)
			}
			if own := ownStateAfter(record.IssueVerifying, walksOf(issue.Key, got.plan)); own != record.IssueVerifying {
				t.Fatalf("premise: the plan of %s after a's take puts it in %q, want verifying: every task of it done", issue.Key, own)
			}
			if a, ok := got.plan.TaskOf("a"); !ok || a.State != record.TaskDone || a.Place != s5AtMergePlace {
				t.Fatalf("after the early take of a's merge task a stands %+v, want done at its merge", a)
			}
			if got.issue.OwnState != record.IssueStateNone || got.issue.Phase == phase.Verifying {
				t.Fatalf("after the early take of a's merge %s stands %s with own state %q, want own state none and out of verifying: only the core's final take writes verifying",
					issue.Key, got.issue.Phase, got.issue.OwnState)
			}
			for _, task := range got.plan.Tasks {
				if task.VerifyingOver {
					t.Fatalf("after the early take of a's merge task %s of %s is named as the task a verifying stands over, want none", task.Task, issue.Key)
				}
			}
		})
	}
}
