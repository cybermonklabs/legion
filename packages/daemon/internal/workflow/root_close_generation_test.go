package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A root's close is fenced on the root's own generation, which its next change raises, and not on
// the tree's run, which the change leaves (record.Issue.TreeClosedAt). The root closes at
// generation 4 with tree generation 4, and nothing of its tree runs, so its leave closes the tree
// at once (closeTreeIfDue), each row naming root generation 4. Its next change writes it at
// generation 5 and leaves its tree generation at 4. A tree close of generation 4 coming due, as a
// timer's fact and as the outbox's run of its row, then closes nothing, also after the root closes
// again at generation 5, whose leave closes the tree again with rows naming generation 5.
func TestARootsCloseIsFencedOnItsOwnGeneration(t *testing.T) {
	t.Parallel()
	const root = "ACME-1"
	pool := migratedPool(t)
	ctx := context.Background()
	seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "ACME",
		Title: "Root", Phase: phase.Admitted, Generation: 4, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	engine := New(record.NewStore(), Config{
		Project: "ACME", Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester,
		ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, nil, testCore)
	apply := func(source, id string, fact intake.Fact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), source, id, fact, engine, admissionStub{})
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply %s: %+v, %v", id, result.Refusal, err)
		}
	}
	generations := func() (generation, treeGeneration uint64, at phase.Phase) {
		t.Helper()
		var g, tg int64
		if err := pool.QueryRow(ctx, `select generation, tree_generation, phase from issues where key = $1`, root).
			Scan(&g, &tg, &at); err != nil {
			t.Fatalf("read %s: %v", root, err)
		}
		return uint64(g), uint64(tg), at
	}
	// closes is the root generation each tree_close row names, in the order queued, and the number
	// of workspace removals.
	closes := func() (string, int) {
		t.Helper()
		rows, err := pool.Query(ctx, `select coalesce((payload->>'linger')::bigint, 0) from outbox
			where kind = 'supervise' and payload->>'op' = 'tree_close' order by id`)
		if err != nil {
			t.Fatalf("read the tree closes of %s: %v", root, err)
		}
		named, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("scan the tree closes of %s: %v", root, err)
		}
		var removals int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'workspace_remove'`).Scan(&removals); err != nil {
			t.Fatalf("read the workspace removals of %s: %v", root, err)
		}
		return fmt.Sprint(named), removals
	}
	// closedAt is closes' answer once the closes of generations have been queued, one close each.
	closedAt := func(generations ...int64) (string, int) {
		var named []int64
		for _, generation := range generations {
			for range claim.Roles {
				named = append(named, generation)
			}
		}
		return fmt.Sprint(named), len(generations)
	}
	assertCloses := func(when string, generations ...int64) {
		t.Helper()
		gotNamed, gotRemovals := closes()
		wantNamed, wantRemovals := closedAt(generations...)
		if gotNamed != wantNamed || gotRemovals != wantRemovals {
			t.Fatalf("%s: tree closes naming root generations %s and %d workspace removals are queued, want %s and %d",
				when, gotNamed, gotRemovals, wantNamed, wantRemovals)
		}
	}

	apply("api", "close-4", intake.CloseRoot{Issue: root, Reason: "the change is made"})
	if generation, treeGeneration, at := generations(); generation != 4 || treeGeneration != 4 || at != phase.Done {
		t.Fatalf("after the close, %s stands at generation %d, tree generation %d, in %s; want 4, 4, done", root, generation, treeGeneration, at)
	}
	assertCloses("after the close of generation 4", 4)

	// The next change, as its write records it: the root's own generation rises.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Issue(ctx, tx, root)
		if err != nil {
			return err
		}
		stored.Generation, stored.Status = 5, "in_progress"
		_, err = recordtest.SeedAt(ctx, tx, record.NewStore(), *stored, phase.Admitted)
		return err
	})
	if generation, treeGeneration, at := generations(); generation != 5 || treeGeneration != 4 || at != phase.Admitted {
		t.Fatalf("after the next change, %s stands at generation %d, tree generation %d, in %s; want 5, 4, admitted", root, generation, treeGeneration, at)
	}
	apply("timer", "close-due-4", intake.TreeCloseDue{Issue: root, Generation: 4})
	assertCloses("after a close of generation 4 came due under the next change", 4)

	apply("api", "close-5", intake.CloseRoot{Issue: root, Reason: "the next change is made"})
	if generation, treeGeneration, at := generations(); generation != 5 || treeGeneration != 4 || at != phase.Done {
		t.Fatalf("after the later close, %s stands at generation %d, tree generation %d, in %s; want 5, 4, done", root, generation, treeGeneration, at)
	}
	assertCloses("after the close of generation 5", 4, 5)
	apply("timer", "close-due-4-again", intake.TreeCloseDue{Issue: root, Generation: 4})
	// The outbox runs a TreeClose row as this fact, under its event ID (TreeCloseEventID).
	apply("outbox", TreeCloseEventID(root, 4, 1), intake.TreeCloseDue{Issue: root, Generation: 4})
	assertCloses("after a close of generation 4 came due once the root closed at generation 5", 4, 5)
}
