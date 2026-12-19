package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// savepoint is the transaction of a move a joined write made (store.TransactWith's join): the join
// releases it, and so closes it, before the fact settles. A read on it once released answers
// pgx.ErrTxClosed, as pgx answers it.
type savepoint struct {
	noTx
	released bool
}

// gateReads is a record of an empty tree that keeps each transaction a read of its design gates was
// asked on, and answers a read on a released savepoint with pgx.ErrTxClosed.
type gateReads struct {
	record.Store
	reads *[]pgx.Tx
}

func (s gateReads) GatesOf(_ context.Context, tx pgx.Tx, tree string) (map[record.DesignStep]record.DesignGate, error) {
	*s.reads = append(*s.reads, tx)
	if sp, ok := tx.(*savepoint); ok && sp.released {
		return nil, fmt.Errorf("read design gates for %s: %w", tree, pgx.ErrTxClosed)
	}
	return nil, nil
}

func (gateReads) TreeIssues(context.Context, pgx.Tx, string) ([]record.Issue, error) {
	return nil, nil
}

func (gateReads) TreeTold(context.Context, pgx.Tx, string) ([]record.DesignTold, error) {
	return nil, nil
}

func (gateReads) PullRequestsOf(context.Context, pgx.Tx, []string) (map[string]record.PullRequest, error) {
	return nil, nil
}

func (gateReads) OpenRuns(context.Context, pgx.Tx, []string) ([]record.Run, error) {
	return nil, nil
}

// A move's check of owed news (queueMovedNews) that waits for the start the fact holds of its issue
// for the workflow core (afterStarts) reads, at the settle (giveStarts), on the settle's
// transaction: the move's own may be a savepoint a join released before the fact settled. Read on
// it, the completion failed "read design gates for ACME-0: tx is closed" (TestRigDaemon's
// retro-merged case, INFRA-3570 S2). A check the fact holds no start for reads at once, on its
// move's transaction, before the release.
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
			var reads []pgx.Tx
			engine := &Engine{store: gateReads{reads: &reads}}
			ctx := engine.OpenFact(t.Context())
			runs, err := factRunsOf(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.held {
				runs.handOffs = append(runs.handOffs, handOff{issue: issue.Key, tree: issue.Tree, task: "a"})
			}
			move, settle := &savepoint{}, &savepoint{}
			if err := engine.queueMovedNews(ctx, move, issue); err != nil {
				t.Fatalf("the move's check of owed news: %v", err)
			}
			move.released = true
			// The settle has given the core the start it held, so the parts that waited for it run.
			dropHandOffs(ctx, issue.Key, "a")
			if err := engine.giveStarts(ctx, settle, runs, ""); err != nil {
				t.Fatalf("the settle's parts held for its starts: %v", err)
			}
			want, on := pgx.Tx(move), "its move's transaction"
			if tc.held {
				want, on = settle, "the settle's transaction"
			}
			if len(reads) != 1 || reads[0] != want {
				t.Fatalf("the check read the design gates %d times, on %v; want once, on %s", len(reads), reads, on)
			}
		})
	}
}
