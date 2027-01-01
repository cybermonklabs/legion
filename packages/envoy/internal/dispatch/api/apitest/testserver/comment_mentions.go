//go:build testhooks

package testserver

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func SettledCommentDeliveries(t *testing.T, database *store.Store, commentID string) []model.CommentDelivery {
	t.Helper()
	return WaitForCommentDeliveries(t, database, commentID, "no attempt pending", apitest.AttemptsSettled)
}

func WaitForCommentDeliveries(
	t *testing.T, database *store.Store, commentID, want string, done func([]model.CommentDelivery) bool,
) []model.CommentDelivery {
	t.Helper()
	type reading struct {
		Attempts []model.CommentDelivery
		Err      error
	}
	ctx := testwait.ReadingContext(t)
	read := func() (reading, bool) {
		rows, err := database.Pool.Query(ctx, `
			select `+inboxsql.CommentDeliveryColumns+` from comment_deliveries where comment_id = $1 order by target, attempt
		`, commentID)
		if err != nil {
			return reading{Err: fmt.Errorf("read comment %s attempts: %w", commentID, err)}, false
		}
		attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) {
			return conversationkit.ScanCommentDeliveryForTest(row)
		})
		if err != nil {
			return reading{Err: fmt.Errorf("read comment %s attempts: %w", commentID, err)}, false
		}
		return reading{Attempts: attempts}, done(attempts)
	}
	if got, ready := read(); ready {
		return got.Attempts
	}
	RelayBesideOnce(t, database)
	return testwait.Until(t, fmt.Sprintf("comment %s's attempts to be %s", commentID, want), read).Attempts
}
