package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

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
