package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

type newsReads struct {
	record.Store
	reads []pgx.Tx
}

func (s *newsReads) TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	s.reads = append(s.reads, tx)
	return s.Store.TreeIssues(ctx, tx, tree)
}

// A joined move releases its savepoint before the fact settles, so a deferred check
// cannot use the move's transaction.
func TestAMovesCheckHeldForTheFactsStartReadsOnTheSettlesTransaction(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "ACME-1", Tree: "ACME-0"}
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "a check of an issue the fact holds no start of reads at once on its move's transaction"},
		{name: "a check held for the fact's start reads at the settle on the settle's transaction", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			store := &newsReads{Store: record.NewStore()}
			engine := &Engine{store: store}
			ctx := engine.OpenFact(t.Context())
			runs, err := factRunsOf(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.held {
				runs.handOffs = append(runs.handOffs, handOff{issue: issue.Key, tree: issue.Tree, task: "a"})
			}
			settle, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = settle.Rollback(ctx) }()
			move, err := settle.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.queueMovedNews(ctx, move, issue); err != nil {
				t.Fatalf("the move's check of owed news: %v", err)
			}
			if err := move.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			dropHandOffs(ctx, issue.Key, "a")
			if err := engine.giveStarts(ctx, settle, runs, ""); err != nil {
				t.Fatalf("the settle's parts held for its starts: %v", err)
			}
			want, on := pgx.Tx(move), "its move's transaction"
			if tc.held {
				want, on = settle, "the settle's transaction"
			}
			if len(store.reads) != 1 || store.reads[0] != want {
				t.Fatalf("the check read the tree %d times, on %v; want once, on %s", len(store.reads), store.reads, on)
			}
		})
	}
}
