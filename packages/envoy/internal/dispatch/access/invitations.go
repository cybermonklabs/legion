package access

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InvitationReadError leaves the caller unable to decide whether admission still stands.
type InvitationReadError struct{ Err error }

func (e *InvitationReadError) Error() string { return e.Err.Error() }
func (e *InvitationReadError) Unwrap() error { return e.Err }

// withdrawUninvitedLinks withdraws email's unused enrollment links once nothing invites email
// (InvitedSQL), so a new invitation does not revive a link from an earlier one. Keep its refusal
// distinct from an unknown token, including for a ceremony that started before the withdrawal. It
// takes the rows it withdraws as a lock wait (store.ExecLockWait): an enrollment holds its link's
// row from its settlement (store.LockPasskeyLink) through the person's sessions' lock, which waits
// past the role's default statement_timeout.
func withdrawUninvitedLinks(ctx context.Context, tx pgx.Tx, email string) error {
	if err := store.LockPasskeyLinks(ctx, tx, email); err != nil {
		return err
	}
	uninvited := `email = $1 and used_at is null and not withdrawn and not ` + InvitedSQL("$1")
	if err := store.ExecLockWait(ctx, tx, `select 1 from passkey_links where `+uninvited+` for update`, email); err != nil {
		return fmt.Errorf("lock unused enrollment links: %w", err)
	}
	if _, err := tx.Exec(ctx, `update passkey_links set withdrawn = true where `+uninvited, email); err != nil {
		return fmt.Errorf("withdraw unused enrollment links: %w", err)
	}
	return nil
}

// withdrawEachUninvitedLinks is withdrawUninvitedLinks for each of people, in sorted order, so two
// writes that withdraw the links of the same people take their links locks in one order.
func withdrawEachUninvitedLinks(ctx context.Context, tx pgx.Tx, people []string) error {
	people = slices.Clone(people)
	slices.Sort(people)
	for _, person := range slices.Compact(people) {
		if err := withdrawUninvitedLinks(ctx, tx, person); err != nil {
			return err
		}
	}
	return nil
}

// PrepareInvitedMember rechecks the invitation (Invited) and settles an invited sign-in, a passkey's
// or Google's, under the person row's lock. The caller must roll back when no invitation stands. A
// new person becomes a restricted member. A person with a passkey account, or whom an admin
// registered (people.registered_at), keeps their kind; any other full member becomes restricted,
// so no invited sign-in makes a full member of a row an earlier write that was no registration
// left full.
// It takes that lock as a lock wait (store.ExecLockWaitTag), as SetMemberKind does: an owner write
// holds the row for share (OwnerAllowed) through its whole transaction, whose own lock waits wait
// past the role's default statement_timeout. Before it creates the row, it takes the address's
// passkey lock (store.LockPasskeyAddress), so a second sign-in of a new person waits there past
// that default, and not on the row the first created and holds.
//
// A person with no row, whom Answer judges as a full member for the secrets broker, becomes a
// restricted member when it makes their row, so the broker gets a note of it (noteLimited), as
// writeLockedMemberKind writes one for a full member made restricted; both go with the caller's
// transaction.
//
// lock, where it is not nil, takes the caller's own locks once the person's row is locked and the
// invitation read, and before any write of the kind: an enrollment passes the lock of its link's row
// (store.LockPasskeyLink). Making a full member restricted takes their sessions' lock
// (accessrule.RecordReachedProjects), and an access write that withdraws the person's links
// (withdrawUninvitedLinks) takes their link rows before that lock, so the enrollment takes its link
// row before that lock too. The locks of an enrollment, in order: the address's passkey lock; for
// a person with no passkey account (no passkey handle in their people row), their machine-login
// approvals lock and the owner lock of each project they see as a full member
// (lockRestrictedMemberWrite); their people row; the link's row (lock); their sessions' lock, where
// a full member is made restricted; then, in EnrollTx, their people row again, which holds the
// passkey account, the link's row again, and user_sessions. Each other writer takes the
// locks it shares with this one in the same order: an access write takes owner locks, the
// approvals lock and people rows, then the email's links lock, then link rows, then the sessions'
// lock; a link's creation (store.MakeLinkTx) takes the links lock, then link rows; a passkey
// confirmation, sweep or end (identity's passkey_confirmation.go) and the passkey deletion route
// take the address's passkey lock first; and a provider sign-in (peoplestore's signIn) takes the
// address's passkey lock, then people, user_sessions and browser_principals.
func PrepareInvitedMember(ctx context.Context, tx pgx.Tx, email string, lock func(context.Context, pgx.Tx) error) (bool, error) {
	login := model.CanonicalLogin(email)
	if err := store.LockPasskeyAddress(ctx, tx, login); err != nil {
		return false, err
	}
	inserted, err := tx.Exec(ctx, `insert into people (email, member_kind) values ($1, $2)
		on conflict (email) do nothing`, login, model.MemberRestricted)
	if err != nil {
		return false, fmt.Errorf("record an invited person: %w", err)
	}
	isNew := inserted.RowsAffected() != 0
	var hasAccount bool
	var seen []string
	if !isNew {
		if err := tx.QueryRow(ctx, passkeyAccountExistsSQL, login).Scan(&hasAccount); err != nil {
			return false, fmt.Errorf("read whether the passkey account exists: %w", err)
		}
		if !hasAccount {
			seen, err = lockRestrictedMemberWrite(ctx, tx, login)
			if err != nil {
				return false, err
			}
		}
	}
	locked, err := store.ExecLockWaitTag(ctx, tx, `select 1 from people where email = $1 for update`, login)
	if err != nil {
		return false, fmt.Errorf("lock an invited person: %w", err)
	}
	if locked.RowsAffected() == 0 {
		return false, fmt.Errorf("lock an invited person: %w", pgx.ErrNoRows)
	}
	var kind model.MemberKind
	var registered bool
	if err := tx.QueryRow(ctx, `select member_kind, registered_at is not null from people where email = $1`, login).Scan(&kind, &registered); err != nil {
		return false, fmt.Errorf("read an invited person's kind: %w", err)
	}
	invited, err := Invited(ctx, tx, login)
	if err != nil {
		return false, &InvitationReadError{Err: err}
	}
	if !invited {
		return false, nil
	}
	if lock != nil {
		if err := lock(ctx, tx); err != nil {
			return false, err
		}
	}
	if isNew {
		if err := noteLimited(ctx, tx, login); err != nil {
			return false, err
		}
		return true, store.AnnounceAccessChange(ctx, tx)
	}
	if !hasAccount && !registered && kind == model.MemberFull {
		if err := tx.QueryRow(ctx, passkeyAccountExistsSQL, login).Scan(&hasAccount); err != nil {
			return false, fmt.Errorf("recheck whether the passkey account exists: %w", err)
		}
		if !hasAccount {
			if _, err := writeLockedMemberKind(ctx, tx, login, kind, model.MemberRestricted, seen); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

const passkeyAccountExistsSQL = `select exists (select 1 from people where email = $1 and passkey_handle is not null)`
