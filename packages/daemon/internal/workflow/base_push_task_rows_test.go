package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

// A push onto the base of one task's pull request records the commit it left that base at on that
// task's row alone (basePush, record.Store.SetPullRequestBaseMoved): the row is the pull request of
// its branch, and a push onto a base says nothing of a pull request on another. LEGION-209's task a
// has its pull request #41 on main, and task b, which does not merge, its #42 on release/v7.1 (the
// rows of taskRowsIssue). A push onto release/v7.1 moves #42's base and leaves #41's as it was; a
// push onto main then moves #41's and leaves #42's at the release branch's commit.
//
// The fault it catches is the write keyed by the issue alone (its control: SetPullRequestBaseMoved
// of every row of the issue, so #41 reads the release branch's commit after the first push).
func TestAPushOntoOneTasksBaseMovesOnlyThatTasksRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	taskRowsIssue(t, pool, taskRow{head: "head-a"}, taskRow{head: "head-b"})
	b := taskPullRequestOf(t, pool, "b")
	b.Base = "release/v7.1"
	seedPR(t, pool, b)
	engine := testEngine(config.DesignGateRootIssues, nil)
	moved := func(when string, wantA, wantB string) {
		t.Helper()
		if got := taskPullRequestOf(t, pool, "b").BaseMoved; got != wantB {
			t.Fatalf("%s b's #42 on release/v7.1 records its base moved to %q, want %q", when, got, wantB)
		}
		if got := taskPullRequestOf(t, pool, "a").BaseMoved; got != wantA {
			t.Fatalf("%s a's #41 on main records its base moved to %q, want %q: the push is of another task's base", when, got, wantA)
		}
	}

	// The handler runs in a fact's transaction (factTx) rather than through Apply, as the other
	// tests of taskRowsIssue do: Apply walks the issue's plan after the handler, and the walk
	// refuses a plan of several tasks in this release.
	push := func(fact intake.BasePush) {
		t.Helper()
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.basePush(ctx, tx, fact)
			return err
		})
	}
	push(intake.BasePush{Repo: "acme/widgets", Branch: "release/v7.1", After: "release-moved"})
	moved("after the push onto release/v7.1", "", "release-moved")
	push(intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "main-moved"})
	moved("after the push onto main", "main-moved", "release-moved")
}
