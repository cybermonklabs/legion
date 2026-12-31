package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAnUnstartedChildIsHandedOverAfterItsRootClosesByHand(t *testing.T) {
	t.Parallel()
	for _, standing := range []record.Issue{
		{Phase: phase.Retro},
		{Phase: phase.Held, Hold: &record.Hold{From: phase.Retro}},
	} {
		name := string(standing.Phase)
		if standing.Hold != nil {
			name += "-from-" + string(standing.Hold.From)
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			now := time.Date(2026, 11, 4, 4, 0, 0, 0, time.UTC)
			engine := New(record.NewStore(), Config{Project: "LEGION", Linger: time.Hour, ProductionCheckBound: 48 * time.Hour,
				Clock: func() time.Time { return now }}, nil, testCore)
			root, child := "LEGION-208", "LEGION-210"
			rootKey := root
			seedAt(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Project: "LEGION", Title: "root", Phase: standing.Phase, Hold: standing.Hold, Generation: 7,
				Status: "retro", DispatchStatus: "retro", Rank: "U", LastDispatchSeq: 1}, standing.Phase)
			seedIssue(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: &rootKey, Project: "LEGION", Title: "unstarted child", Phase: phase.Admitted, Generation: 7,
				Status: "todo", Rank: "V2", LastDispatchSeq: 1})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root, Repo: "sjawhar/legion", Number: 43,
				Branch: "legion/LEGION-208", HeadSHA: "head", Failing: []string{}})

			apply := applyFacts(t, pool, engine)
			apply("closed-by-hand", intake.DispatchIssue{Key: root, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.closed",
				Status: "done", Title: "root", Rank: "U"})
			var lingering bool
			if err := pool.QueryRow(ctx, "select linger_until is not null from issues where key = $1", root).Scan(&lingering); err != nil || !lingering {
				t.Fatalf("the hand-closed root lingers = %v, %v; want its tree lingering", lingering, err)
			}
			if _, err := pool.Exec(ctx, "update issues set status = 'done', dispatch_status = 'done' where key = $1", root); err != nil {
				t.Fatalf("record the status the person's close shows: %v", err)
			}

			apply("linger", intake.LingerExpired{Issue: root, Generation: 7})

			assertHandedOver(t, pool, child, root, 7)
		})
	}
}

func assertHandedOver(t *testing.T, pool *pgxpool.Pool, key, tree string, generation uint64) {
	t.Helper()
	handover := handoverOf(t, pool, key)
	if handover == nil || handover.Tree != tree || handover.Generation != generation || handover.Cancelled {
		t.Fatalf("the hand-over fence of %s = %+v, want %s at generation %d, standing", key, handover, tree, generation)
	}
	var writes int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1
		and payload->>'status' = 'todo' and payload->>'kind' = 'hand-over' and payload->>'handOverTree' = $2
		and payload->>'handOverLinger' = $3`, key, tree, fmt.Sprint(generation)).Scan(&writes); err != nil || writes != 1 {
		t.Fatalf("the hand-over writes of %s = %d, %v; want one fenced on %s's linger %d: nothing else would ever start it",
			key, writes, err, tree, generation)
	}
}

func handoverOf(t *testing.T, pool *pgxpool.Pool, key string) *record.Handover {
	t.Helper()
	var handover *record.Handover
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		found, err := record.NewStore().Handover(context.Background(), tx, key)
		handover = found
		return err
	}); err != nil {
		t.Fatalf("read the hand-over of %s: %v", key, err)
	}
	return handover
}
