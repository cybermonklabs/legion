package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it runs each lock under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestAPairedAttemptsRowLocksWaitPastTheRolesDefault(t *testing.T) {
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	mentioned := movedReply(t, rig, moved, "steer", "session:s-beta")
	retried := movedReply(t, rig, moved, "steer", "session:s-beta")
	failFirstAttempts(t, rig, retried, 1)
	pressRetry(t, rig, messagePath, retried, "steer")
	pending := func(post string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			return sendSchema{witness: true}.lockAttemptRows(ctx, tx, `d.comment_id = $1 and d.state = 'pending'`, post)
		}
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, rig.database, []storetest.LockWait{
		{Name: "the comment's row of a mention (lockAttemptRows)", Hold: pending(mentioned), Wait: pending(mentioned)},
		{Name: "the message's row of a message Retry (lockAttemptRows)", Hold: pending(retried), Wait: pending(retried)},
	})
}
