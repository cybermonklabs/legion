package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InvitationReadError is a failed invitation read, not a decision that no invitation stands.
// Its caller can distinguish that read from a failed row or bucket write without importing the
// authentication layer into access. It keeps the read's text and error chain unchanged.
type InvitationReadError struct {
	Err error
}

func (e *InvitationReadError) Error() string { return e.Err.Error() }
func (e *InvitationReadError) Unwrap() error { return e.Err }

// PrepareInvitedMember locks login's member row and settles its kind for an invited sign-in in
// tx, the caller's system-pool transaction. login is the canonical email (model.CanonicalLogin).
// It takes the machine-login approval and project locks
// (lockForDowngrade), then inserts a limited unsigned row if none exists, and locks the people
// row. Under that lock it rereads Invited. A failed read is an InvitationReadError; no invitation
// answers false. The caller must roll back either result, including any inserted row, and must
// record an admitted sign-in in this same transaction while these locks are still held.
//
// A registered row keeps its kind; an unregistered full row becomes limited, with the same access
// loss effects as an admin's downgrade but no registration and no MEMBER_OWNS refusal: a limited
// member may own a project and sees what they own. A new row is limited. Each change of who is
// limited writes limited-members to bucket before recordDowngradeLosses takes its locks. No
// Google sign-in or refresh confirmation is written here.
func PrepareInvitedMember(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, login string) (bool, error) {
	public, err := lockForDowngrade(ctx, tx, login)
	if err != nil {
		return false, err
	}
	inserted, err := tx.Exec(ctx, `
		insert into people (email, member_kind, signed_in_at) values ($1, $2, null)
		on conflict (email) do nothing
	`, login, model.MemberRestricted)
	if err != nil {
		return false, fmt.Errorf("record an invited person: %w", err)
	}
	var kind model.MemberKind
	var registered bool
	if err := tx.QueryRow(ctx, `select member_kind, registered_at is not null from people where email = $1 for update`, login).Scan(&kind, &registered); err != nil {
		return false, fmt.Errorf("lock an invited person's row: %w", err)
	}
	invited, err := Invited(ctx, tx, login)
	if err != nil {
		return false, &InvitationReadError{Err: err}
	}
	if !invited {
		return false, nil
	}
	switch {
	case inserted.RowsAffected() == 1:
		if err := bucket.rewrite(ctx, tx, bucketChange{limited: true}); err != nil {
			return false, err
		}
		if err := store.AnnounceAccessChange(ctx, tx); err != nil {
			return false, err
		}
	case !registered && kind == model.MemberFull:
		if _, err := tx.Exec(ctx, `update people set member_kind = $2 where email = $1`, login, model.MemberRestricted); err != nil {
			return false, fmt.Errorf("write an invited person's member kind: %w", err)
		}
		if err := kindChanged(ctx, tx, bucket, login, model.MemberRestricted, public); err != nil {
			return false, err
		}
		if err := store.AnnounceAccessChange(ctx, tx); err != nil {
			return false, err
		}
	}
	return true, nil
}
