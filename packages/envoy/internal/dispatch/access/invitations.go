package access

import (
	"context"
	"errors"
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

// ErrFullMemberStays refuses an invited sign-in, a passkey's or Google's, of a full member whom no
// admin registered: only somebody new becomes a restricted member, so the sign-in that would make a
// full member restricted is refused, as PUT /api/v2/members/{email} refuses to make one, and writes
// nothing.
var ErrFullMemberStays = errors.New("a sign-in by invitation makes no full member a limited member")

// PrepareInvitedMember rechecks the invitation (Invited) and settles an invited sign-in, a passkey's
// or Google's, under the person row's lock. The caller must roll back when no invitation stands or
// the settlement refuses. Only somebody new becomes a restricted member: a person with no row
// becomes one from their first record. A restricted member, and a full member whom an admin
// registered (people.registered_at), keep their kind and their row. Any other full member is
// ErrFullMemberStays, after the row's lock and the invitation's read, and nothing is written.
// It takes that lock as a lock wait (store.ExecLockWaitTag), as SetMemberKind does: an owner write
// holds the row for share (OwnerAllowed) through its whole transaction, whose own lock waits wait
// past the role's default statement_timeout. Before it creates the row, it takes the address's
// passkey lock (store.LockPasskeyAddress), so a second sign-in of a new person waits there past
// that default, and not on the row the first created and holds.
//
// A person with no row, whom Answer judges as a full member for the secrets broker, becomes a
// restricted member when it makes their row, so the broker gets a note of it (noteLimited), which
// goes with the caller's transaction.
//
// The one write that makes the person restricted, a new person's row, is refused with
// store.ErrRowSecurityNotReady while a request can still run without the row policies, as
// SetMemberKind refuses one (store.RequireRowSecurity), and the caller rolls back, so no row is
// written and a link stays unused. A sign-in that keeps the kind reads no switch. It shares the
// switch's row only at that write, after the person's row and the caller's lock, where
// SetMemberKind shares it before the person's row. By then tx holds a transaction id of its own
// (from the insert), so the late share holds the feed's horizon no longer. And it waits on no
// writer that holds the switch's row and waits for this person's row: SetMemberKind takes the
// address's passkey lock, which this transaction holds, before the switch's row.
//
// lock, where it is not nil, takes the caller's own locks once the person's row is locked and the
// invitation read, and before the note: an enrollment passes the lock of its link's row
// (store.LockPasskeyLink). The locks of an enrollment, in order: the address's passkey lock; their
// people row; the link's row (lock); for a new person, the row security switch's row
// (store.RequireRowSecurity); then, in EnrollTx, their people row again, which holds the
// passkey account, the link's row again, and user_sessions. Each other writer takes the locks it
// shares with this one in the same order: an access write takes owner locks, the approvals lock and
// people rows, then the email's links lock, then link rows; a link's creation (store.MakeLinkTx)
// takes the links lock, then link rows; a passkey confirmation, sweep or end (identity's
// passkey_confirmation.go), the passkey deletion route and an admin's write of the person's kind or
// registration (SetMemberKind, RemoveRegistration) take the address's passkey lock first; and a
// provider sign-in (peoplestore's signIn) takes the address's passkey lock, then people,
// user_sessions and browser_principals.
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
	if kind == model.MemberFull && !registered {
		return false, ErrFullMemberStays
	}
	if lock != nil {
		if err := lock(ctx, tx); err != nil {
			return false, err
		}
	}
	if isNew {
		if err := store.RequireRowSecurity(ctx, tx); err != nil {
			return false, err
		}
		if err := noteLimited(ctx, tx, login); err != nil {
			return false, err
		}
		return true, store.AnnounceAccessChange(ctx, tx)
	}
	return true, nil
}
