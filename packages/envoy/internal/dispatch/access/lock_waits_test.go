package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock an access write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before (store.ExecLockWait): another write of
// the same group, channel list or owner holds it through its whole transaction, and an owner write
// holds the person it names for share (OwnerAllowed) through its own, which a change of that
// person's kind waits behind (storetest.RequireLockWaitsPastTheRolesDefault). The session owners'
// lock that accessrule.RecordReachedProjects takes is held to the same in its own package.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheAccessWritesLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	const member = "member@example.test"
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, member); err != nil {
		t.Fatalf("seed the full member whose row the owner write holds: %v", err)
	}
	group := func(ctx context.Context, tx pgx.Tx) error { return LockGroupName(ctx, tx, "operators") }
	owner := func(ctx context.Context, tx pgx.Tx) error { return roomForAGroup(ctx, tx, "owner@example.test") }
	ownerWrite := func(ctx context.Context, tx pgx.Tx) error {
		_, err := OwnerAllowed(ctx, tx, member)
		return err
	}
	memberKind := func(ctx context.Context, tx pgx.Tx) error {
		_, err := SetMemberKind(ctx, tx, member, model.MemberFull)
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a group's name (LockGroupName)", Hold: group, Wait: group},
		{Name: "the Slack channels (lockSlackChannels)", Hold: lockSlackChannels, Wait: lockSlackChannels},
		{Name: "an owner's groups (roomForAGroup)", Hold: owner, Wait: owner},
		{Name: "a member's row behind an owner write (SetMemberKind)", Hold: ownerWrite, Wait: memberKind},
	})
}
