package access

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock an access write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before (store.ExecLockWait): another write of
// the same group, channel list or owner holds it through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). The session owners' lock that
// accessrule.RecordReachedProjects takes is held to the same in its own package.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheAccessWritesLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	group := func(ctx context.Context, tx pgx.Tx) error { return LockGroupName(ctx, tx, "operators") }
	owner := func(ctx context.Context, tx pgx.Tx) error { return roomForAGroup(ctx, tx, "owner@example.test") }
	lists := func(ctx context.Context, tx pgx.Tx) error {
		held, err := advisorystore.TryAccessLists().Try(ctx, tx)
		if err == nil && !held {
			err = errors.New("the lock of the access lists is not free")
		}
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the access lists (NoteChange)", Hold: lists, Wait: NoteChange},
		{Name: "a group's name (LockGroupName)", Hold: group, Wait: group},
		{Name: "the Slack channels (lockSlackChannels)", Hold: lockSlackChannels, Wait: lockSlackChannels},
		{Name: "an owner's groups (roomForAGroup)", Hold: owner, Wait: owner},
	})
}
