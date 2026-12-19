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
)

// A root's close episode is fenced on the root's own generation, which its next change raises,
// and not on the tree's run, which the change leaves. The root leaves the workflow at generation 4
// with tree generation 4, which queues the close of its tree at generation 4. Its next change
// writes it at generation 5 and leaves its tree generation at 4, and it closes again at generation
// 5. The close of generation 4, as the outbox runs its close_tree row under its event
// (CloseTreeEventID) only then, closes nothing; the close of generation 5 closes the tree, so the
// reads below are seen to read a close.
func TestARootsCloseIsFencedOnItsOwnGeneration(t *testing.T) {
	t.Parallel()
	const root = "ACME-1"
	pool := migratedPool(t)
	ctx := context.Background()
	seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "ACME",
		Title: "Root", Phase: phase.Admitted, Generation: 4, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	engine := New(record.NewStore(), Config{
		Project: "ACME", Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3, ProductionCheckRole: claim.RoleTester,
		ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, nil)
	apply := func(source, id string, fact intake.Fact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, countedFixturePool(pool), source, id, fact, engine, admissionStub{})
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply %s: %+v, %v", id, result.Refusal, err)
		}
	}
	generations := func() (generation, treeGeneration uint64, left bool) {
		t.Helper()
		var g, tg int64
		if err := pool.QueryRow(ctx, `select generation, tree_generation, phase = 'done' from issues where key = $1`, root).
			Scan(&g, &tg, &left); err != nil {
			t.Fatalf("read %s: %v", root, err)
		}
		return uint64(g), uint64(tg), left
	}
	closes := func() (treeCloses, removals int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*) filter (where kind = 'supervise' and payload->>'op' = 'tree_close'),
			count(*) filter (where kind = 'workspace_remove') from outbox`).Scan(&treeCloses, &removals); err != nil {
			t.Fatalf("read the closes of %s: %v", root, err)
		}
		return treeCloses, removals
	}
	closesNothing := func(when string) {
		t.Helper()
		if treeCloses, removals := closes(); treeCloses != 0 || removals != 0 {
			t.Fatalf("%s: %d tree closes and %d workspace removals are queued, want none: the close of generation 4 is over", when, treeCloses, removals)
		}
	}

	apply("api", "close-4", intake.CloseRoot{Issue: root, Reason: "the change is made"})
	if generation, treeGeneration, left := generations(); generation != 4 || treeGeneration != 4 || !left {
		t.Fatalf("after the close, %s stands at generation %d, tree generation %d, left %t; want 4, 4, left", root, generation, treeGeneration, left)
	}

	// The next change, as its write records it: the root's own generation rises, and the root is
	// back in the workflow.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Issue(ctx, tx, root)
		if err != nil {
			return err
		}
		stored.Generation, stored.Status = 5, "in_progress"
		_, err = recordtest.SeedAt(ctx, tx, record.NewStore(), *stored, phase.Admitted)
		return err
	})
	if generation, treeGeneration, left := generations(); generation != 5 || treeGeneration != 4 || left {
		t.Fatalf("after the next change, %s stands at generation %d, tree generation %d, left %t; want 5, 4, not left", root, generation, treeGeneration, left)
	}

	apply("api", "close-5", intake.CloseRoot{Issue: root, Reason: "the next change is made"})
	if generation, treeGeneration, left := generations(); generation != 5 || treeGeneration != 4 || !left {
		t.Fatalf("after the later close, %s stands at generation %d, tree generation %d, left %t; want 5, 4, left", root, generation, treeGeneration, left)
	}
	rows, err := pool.Query(ctx, `select (payload->>'generation')::bigint from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindCloseTree), root)
	if err != nil {
		t.Fatalf("read the close_tree rows of %s: %v", root, err)
	}
	closeRows, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || fmt.Sprint(closeRows) != "[4 5]" {
		t.Fatalf("the close_tree rows of %s name the generations %v, %v; want [4 5]", root, closeRows, err)
	}
	apply("outbox", CloseTreeEventID(root, 4), intake.CloseTree{Issue: root, Generation: 4})
	closesNothing("after the close of generation 4 in the close of generation 5")
	if generation, _, left := generations(); generation != 5 || !left {
		t.Fatalf("after the close of generation 4, %s stands at generation %d, left %t; want generation 5 still left", root, generation, left)
	}

	apply("outbox", CloseTreeEventID(root, 5), intake.CloseTree{Issue: root, Generation: 5})
	if treeCloses, removals := closes(); treeCloses != len(claim.Roles) || removals != 1 {
		t.Fatalf("after the close of generation 5, %d tree closes and %d workspace removals are queued, want %d and 1",
			treeCloses, removals, len(claim.Roles))
	}
}
