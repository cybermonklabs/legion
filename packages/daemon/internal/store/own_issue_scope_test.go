package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// ForOwnIssueIfRecorded of BET's issue, taken by LEGION's daemon, takes no tree and no barrier of
// BET: it names the issue for its own project only. It is the issue half of a push's scope; the
// push's whole scope, which also holds the pull requests on the branch, is
// intake's TestAPushToAnotherProjectsIssueBranchHoldsTheTreesOfThePullRequestsOnIt. Control: a take
// that keeps the other project's issue holds BET's barrier, and the test fails.
func TestForOwnIssueIfRecordedTakesNoTreeOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	legion, _ := twoProjectStores(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := TransactScoped(ctx, legion.Pool(), "a push to legion/BET-1", treelock.ForOwnIssueIfRecorded("BET-1"), func(ctx context.Context, tx pgx.Tx) error {
		var pid uint32
		if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
			return err
		}
		if got, want := barrierLocks(t, legion, pid, "BET", "LEGION"), []string{"LEGION ShareLock true"}; !slices.Equal(got, want) {
			t.Errorf("barriers held = %v, want %v", got, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
