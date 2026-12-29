package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock an access write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before (advisorystore/lockwait.go): another
// write of the same group, channel list or owner holds it through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). A session's tie waits so for both its locks:
// behind a change that holds its person's sessions exclusive, as accessrule.RecordReachedProjects
// does, and behind another proof of the same session. The session owners' lock that
// accessrule.RecordReachedProjects takes is held to the same in its own package.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheAccessWritesLocksWaitPastTheRolesDefault(t *testing.T) {
	const login = "waits@example.test"
	database := storetest.Open(t)
	group := func(ctx context.Context, tx pgx.Tx) error { return LockGroupName(ctx, tx, "operators") }
	owner := func(ctx context.Context, tx pgx.Tx) error { return roomForAGroup(ctx, tx, "owner@example.test") }
	personChange := func(ctx context.Context, tx pgx.Tx) error {
		_, err := advisorystore.LockSessionOwners([]string{login}).Exec(ctx, tx)
		return err
	}
	otherProof := func(ctx context.Context, tx pgx.Tx) error {
		return lockSessionTie(ctx, tx, "ses_waits", "another@example.test")
	}
	tie := func(ctx context.Context, tx pgx.Tx) error { return lockSessionTie(ctx, tx, "ses_waits", login) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a group's name (LockGroupName)", Hold: group, Wait: group},
		{Name: "the Slack channels (lockSlackChannels)", Hold: lockSlackChannels, Wait: lockSlackChannels},
		{Name: "an owner's groups (roomForAGroup)", Hold: owner, Wait: owner},
		{Name: "a session's tie behind its person's change (lockSessionTie)", Hold: personChange, Wait: tie},
		{Name: "a session's tie behind another proof of it (lockSessionTie)", Hold: otherProof, Wait: tie},
	})
}
