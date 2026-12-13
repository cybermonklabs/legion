package oauthstore

import (
	"context"
	"errors"
	"fmt"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
)

// ReadDelegationRegistration leaves the permanent evidence unlocked so Dispatch checks hold no
// row lock or pooled connection while they wait.
func (s *Store) ReadDelegationRegistration(ctx context.Context, session, registrar string) (account string, found bool, err error) {
	err = s.db(ctx).QueryRow(ctx, `select coalesce(verified_account, '') from pod_session_registrars
		where session_name = $1 and registrar = $2`, session, registrar).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the session's permanent registration: %w", err)
	}
	return account, true, nil
}

// LockDelegationRegistration holds the permanent evidence until the issuance transaction ends.
// The transient registration is deliberately not read: release, expiry and sweep end pod trades,
// not the registrar's separate authority to delegate.
func (s *Store) LockDelegationRegistration(ctx context.Context, session, registrar string) (account string, found bool, err error) {
	state, err := txOf(ctx)
	if err != nil {
		return "", false, err
	}
	err = state.tx.QueryRow(ctx, `select coalesce(verified_account, '') from pod_session_registrars
		where session_name = $1 and registrar = $2 for update`, session, registrar).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("lock the session's permanent registration: %w", err)
	}
	return account, true, nil
}

// LockDelegationActor serializes issuance with revocation of the ordinary daemon token. A
// narrowed token is never an actor, so only the ordinary table can supply this lock.
func (s *Store) LockDelegationActor(ctx context.Context, signature string) error {
	state, err := txOf(ctx)
	if err != nil {
		return err
	}
	var active bool
	err = state.tx.QueryRow(ctx, `select active and expires_at > clock_timestamp() from oauth_access_tokens
		where signature = $1 for share`, signature).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return oauth2.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock the delegation actor's token: %w", err)
	}
	return nil
}
