package treelock_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

// A transaction can write one issue several times, from the copy that it read before its first write or from a later one. Only
// the row that it found first says whether another transaction changed the issue in between.
func TestACopyIsComparedWithTheRowThatTheTransactionFoundFirst(t *testing.T) {
	t.Parallel()
	const issue = "TEST-1"
	for _, tc := range []struct {
		name          string
		first         int64
		copied, found int64
		refused       bool
	}{
		{name: "the copy of the row", copied: 4, found: 4},
		{name: "a copy from before another transaction's change", copied: 3, found: 4, refused: true},
		{name: "a copy that no row holds", copied: 5, found: 4, refused: true},
		{name: "a row built by hand", copied: 0, found: 4},
		{name: "the first copy again, after the transaction's own write", first: 4, copied: 4, found: 5},
		{name: "a copy of the transaction's own write", first: 4, copied: 5, found: 5},
		{name: "an old copy after the transaction's own write", first: 4, copied: 3, found: 5, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := treelock.WithHeld(context.Background(), "project", pgx.ReadCommitted)
			defer treelock.HeldOf(ctx).End()
			treelock.HoldIssue(ctx, "TEST-2", 9)
			if tc.first != 0 {
				treelock.HoldIssue(ctx, issue, tc.first)
			}
			err := treelock.CheckIssueCopy(ctx, issue, tc.copied, tc.found)
			var changed *treelock.IssueChangedError
			if tc.refused != errors.As(err, &changed) || !tc.refused && err != nil {
				t.Fatalf("a copy of version %d over the row at %d: %v, want it refused %t", tc.copied, tc.found, err, tc.refused)
			}
			if tc.refused && changed.Issue != issue {
				t.Errorf("the refusal names %s, want %s", changed.Issue, issue)
			}
		})
	}
}
