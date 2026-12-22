package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InvitationReadError leaves the caller unable to decide whether admission still stands.
type InvitationReadError struct{ Err error }

func (e *InvitationReadError) Error() string { return e.Err.Error() }
func (e *InvitationReadError) Unwrap() error { return e.Err }

// PrepareInvitedMember names the login in people and rechecks direct listing under its row lock.
// The caller must roll back when listing is absent. A returning person keeps their member kind.
func PrepareInvitedMember(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	login := model.CanonicalLogin(email)
	inserted, err := tx.Exec(ctx, `insert into people (email, member_kind) values ($1, $2)
		on conflict (email) do nothing`, login, model.MemberRestricted)
	if err != nil {
		return false, fmt.Errorf("record an invited person: %w", err)
	}
	var held bool
	if err := tx.QueryRow(ctx, `select true from people where email = $1 for update`, login).Scan(&held); err != nil {
		return false, fmt.Errorf("lock an invited person: %w", err)
	}
	listed, err := Listed(ctx, tx, login)
	if err != nil {
		return false, &InvitationReadError{Err: err}
	}
	if listed && inserted.RowsAffected() != 0 {
		if err := store.AnnounceAccessChange(ctx, tx); err != nil {
			return false, err
		}
	}
	return listed, nil
}
