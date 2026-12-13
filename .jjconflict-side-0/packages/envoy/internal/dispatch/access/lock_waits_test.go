package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock an access write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before, as every take of the advisory lock
// registry that waits does (advisorystore's lockwait.go): another write of the same group,
// channel list, owner or person's sessions holds it through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheAccessWritesLocksWaitPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	database := storetest.Open(t)
	group := func(ctx context.Context, tx pgx.Tx) error { return LockGroupName(ctx, tx, "operators") }
	owner := func(ctx context.Context, tx pgx.Tx) error { return roomForAGroup(ctx, tx, "owner@example.test") }
	reached := func(ctx context.Context, tx pgx.Tx) error {
		return store.RecordReachedProjects(ctx, tx, []string{"WAIT"}, []string{"reached@example.test"})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a group's name (LockGroupName)", Hold: group, Wait: group},
		{Name: "the Slack channels (lockSlackChannels)", Hold: lockSlackChannels, Wait: lockSlackChannels},
		{Name: "an owner's groups (roomForAGroup)", Hold: owner, Wait: owner},
		{Name: "a person's sessions (store.RecordReachedProjects)", Hold: reached, Wait: reached},
	})
}
