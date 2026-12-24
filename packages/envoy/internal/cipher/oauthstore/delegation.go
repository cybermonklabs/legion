package oauthstore

import (
	"context"
	"errors"
	"fmt"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
)

func (s *Store) ReadDelegationRegistration(ctx context.Context, session, registrar string) (evidence *PodEvidence, found bool, err error) {
	evidence, found, err = scanDelegationEvidence(s.db(ctx).QueryRow(ctx, `select verified_account, verified_issuer from pod_session_registrars
		where session_name = $1 and registrar = $2`, session, registrar))
	if err != nil {
		return nil, false, fmt.Errorf("read the session's permanent registration: %w", err)
	}
	return evidence, found, nil
}

func (s *Store) LockDelegationRegistration(ctx context.Context, session, registrar string) (evidence *PodEvidence, found bool, err error) {
	state, err := txOf(ctx)
	if err != nil {
		return nil, false, err
	}
	evidence, found, err = scanDelegationEvidence(state.tx.QueryRow(ctx, `select verified_account, verified_issuer from pod_session_registrars
		where session_name = $1 and registrar = $2 for update`, session, registrar))
	if err != nil {
		return nil, false, fmt.Errorf("lock the session's permanent registration: %w", err)
	}
	return evidence, found, nil
}

func scanDelegationEvidence(row pgx.Row) (*PodEvidence, bool, error) {
	var account, issuer *string
	err := row.Scan(&account, &issuer)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case account == nil || issuer == nil:
		return nil, true, nil
	}
	return &PodEvidence{Account: *account, Issuer: *issuer}, true, nil
}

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
