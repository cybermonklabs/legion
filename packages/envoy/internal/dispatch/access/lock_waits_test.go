//go:build testhooks

package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock an access write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before (store.ExecLockWait, and
// advisorystore/lockwait.go for the registry's takes): another write of the same group, channel
// list or owner holds it through its whole transaction, and an owner write holds the person it
// names for share (OwnerAllowed) through its own, which a change of that person's kind and an
// invited person's passkey sign-in (PrepareInvitedMember) wait behind
// (storetest.RequireLockWaitsPastTheRolesDefault). A first passkey sign-in of a new person holds
// the row it created through its own transaction too, whose link lock waits past the default, and
// a second sign-in of that person waits behind it. An enrollment holds its link's row from its
// settlement (store.LockPasskeyLink) through its whole transaction, and a removal that withdraws the
// person's unused links (withdrawUninvitedLinks) waits behind it. An invited person's passkey
// sign-in holds their row for update from its settlement through its link's lock wait, and an owner
// write that names them (OwnerAllowed) waits behind it. A session's tie waits so for both its locks: behind a change that holds its
// person's sessions exclusive, as accessrule.RecordReachedProjects does, and behind another proof
// of the same session. The session owners' lock that accessrule.RecordReachedProjects takes is
// held to the same in its own package.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheAccessWritesLocksWaitPastTheRolesDefault(t *testing.T) {
	const login = "waits@example.test"
	database := storetest.Open(t)
	const member, newPerson = "member@example.test", "new-invitee@example.test"
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, member); err != nil {
		t.Fatalf("seed the full member whose row the owner write holds: %v", err)
	}
	const unlisted = "unlisted-invitee@example.test"
	unlistedLink := sha256.Sum256([]byte("the link of a person no project names"))
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, _, err := store.MakeLinkTx(t.Context(), tx, unlistedLink, unlisted, "owner@example.test")
		return err
	}); err != nil {
		t.Fatalf("make the unused link of a person no project names: %v", err)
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
		_, err := PrepareInvitedMember(ctx, tx, member, nil)
		return err
	}
	newInvitedMember := func(ctx context.Context, tx pgx.Tx) error {
		_, err := PrepareInvitedMember(ctx, tx, newPerson, nil)
		return err
	}
	newRegistration := func(ctx context.Context, tx pgx.Tx) error {
		_, err := SetMemberKind(ctx, tx, newPerson, model.MemberRestricted)
		return err
	}
	enrollingLink := func(ctx context.Context, tx pgx.Tx) error { return store.LockPasskeyLink(ctx, tx, unlistedLink) }
	withdrawal := func(ctx context.Context, tx pgx.Tx) error { return withdrawUninvitedLinks(ctx, tx, unlisted) }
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
		{Name: "a member's row behind an owner write (SetMemberKind)", Hold: ownerWrite, Wait: memberKind},
		{Name: "an invited person's row behind an owner write (PrepareInvitedMember)", Hold: ownerWrite, Wait: invitedMember},
		{Name: "a new invited person's row behind another first sign-in of theirs (PrepareInvitedMember)", Hold: newInvitedMember, Wait: newInvitedMember},
		{Name: "an admin's registration of a new email behind its first sign-in (SetMemberKind)", Hold: newInvitedMember, Wait: newRegistration},
		{Name: "an unlisted person's unused link behind its enrollment (withdrawUninvitedLinks)", Hold: enrollingLink, Wait: withdrawal},
		{Name: "a person's row behind their passkey sign-in (OwnerAllowed)", Hold: invitedMember, Wait: ownerWrite},
		{Name: "a session's tie behind its person's change (lockSessionTie)", Hold: personChange, Wait: tie},
		{Name: "a session's tie behind another proof of it (lockSessionTie)", Hold: otherProof, Wait: tie},
	})
}

// TestATransferNeverGivesAProjectToARowItDidNotLock: newbie's first sign-in commits their full row
// after the transfer's OwnerAllowed found no row to lock and before its read of their kind. The
// transfer refuses them as an owner (ErrOwnerNotAllowed), as it did where one statement locked and
// read the row, and PRIV keeps its owner: a change of newbie's kind that took the row meanwhile would
// read no project of theirs and could make them restricted before the transfer committed.
func TestATransferNeverGivesAProjectToARowItDidNotLock(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	err := inTx(t, database, func(tx pgx.Tx) error {
		_, _, err := SetOwner(t.Context(), &signInBeforeTheRead{Tx: tx, signIn: func() {
			if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, newbie); err != nil {
				t.Errorf("commit the person's first sign-in: %v", err)
			}
		}}, events.NewBroker(), "PRIV", newbie, model.Actor{Kind: "user", ID: olga})
		return err
	})
	if !errors.Is(err, ErrOwnerNotAllowed) {
		t.Errorf("the transfer to a person whose row it did not lock answered %v, want ErrOwnerNotAllowed", err)
	}
	if _, _, owner := ownerChanges(t, database, "PRIV"); owner != olga {
		t.Errorf("PRIV's owner is %q after the transfer to a person whose row it did not lock, want %q as before", owner, olga)
	}
}

type signInBeforeTheRead struct {
	pgx.Tx
	signIn func()
}

func (tx *signInBeforeTheRead) Unwrapped() pgx.Tx { return tx.Tx }

func (tx *signInBeforeTheRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.HasPrefix(sql, "select member_kind from people") {
		tx.signIn()
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}
