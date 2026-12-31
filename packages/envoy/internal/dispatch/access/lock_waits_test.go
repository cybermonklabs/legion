//go:build testhooks

package access

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock an access write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before (store.ExecLockWait): another write of
// the same group, channel list or owner holds it through its whole transaction, and an owner write
// holds the person it names for share (OwnerAllowed) through its own, which a change of that
// person's kind and an invited person's passkey sign-in (PrepareInvitedMember) wait behind
// (storetest.RequireLockWaitsPastTheRolesDefault). A first passkey sign-in of a new person holds
// the row it created through its own transaction too, whose link lock waits past the default, and
// a second sign-in of that person waits behind it. The session owners' lock that
// accessrule.RecordReachedProjects takes is held to the same in its own package.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheAccessWritesLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	const member, newPerson = "member@example.test", "new-invitee@example.test"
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
	invitedMember := func(ctx context.Context, tx pgx.Tx) error {
		_, err := PrepareInvitedMember(ctx, tx, member)
		return err
	}
	newInvitedMember := func(ctx context.Context, tx pgx.Tx) error {
		_, err := PrepareInvitedMember(ctx, tx, newPerson)
		return err
	}
	sessionTie := func(ctx context.Context, tx pgx.Tx) error {
		return TieSessionIn(ctx, tx, "ses_lock_wait", member)
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a group's name (LockGroupName)", Hold: group, Wait: group},
		{Name: "the Slack channels (lockSlackChannels)", Hold: lockSlackChannels, Wait: lockSlackChannels},
		{Name: "an owner's groups (roomForAGroup)", Hold: owner, Wait: owner},
		{Name: "a member's row behind an owner write (SetMemberKind)", Hold: ownerWrite, Wait: memberKind},
		{Name: "an invited person's row behind an owner write (PrepareInvitedMember)", Hold: ownerWrite, Wait: invitedMember},
		{Name: "a new invited person's row behind another first sign-in of theirs (PrepareInvitedMember)", Hold: newInvitedMember, Wait: newInvitedMember},
		{Name: "a session's person and proof (TieSession)", Hold: sessionTie, Wait: sessionTie},
	})
}

// TestAChangeOfKindNeverWritesARowItDidNotLock: a person's first sign-in commits their row after
// SetMemberKind found none to lock and before its next statement. The change answers that nobody
// has signed in, as it did where one statement locked and read the row, and writes nothing.
func TestAChangeOfKindNeverWritesARowItDidNotLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const member = "first-sign-in@example.test"
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := SetMemberKind(t.Context(), &signInBeforeTheRead{Tx: tx, signIn: func() {
			if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, member); err != nil {
				t.Errorf("commit the person's first sign-in: %v", err)
			}
		}}, member, model.MemberRestricted)
		return err
	})
	if !errors.Is(err, ErrMemberNotFound) {
		t.Errorf("the change of a person whose row it did not lock answered %v, want ErrMemberNotFound", err)
	}
	var restricted bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from people where email = $1 and member_kind = 'restricted')`, member).Scan(&restricted); err != nil {
		t.Fatalf("read the person's kind: %v", err)
	}
	if restricted {
		t.Error("the change made the person restricted without their row's lock, want nothing written")
	}
}

type signInBeforeTheRead struct {
	pgx.Tx
	signIn func()
}

func (tx *signInBeforeTheRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.HasPrefix(sql, "select member_kind from people") {
		tx.signIn()
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}
