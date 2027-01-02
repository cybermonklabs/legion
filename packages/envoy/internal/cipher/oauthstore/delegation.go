package oauthstore

import (
	"context"
	"errors"
	"fmt"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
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

// HoldDelegationActor reads the actor's stored origin and admits it before other locks. The
// returned operation locks the token after HoldAccess and checks that it is still live and
// comes from the admitted origin. Both operations use the transaction of ctx.
func (s *Store) HoldDelegationActor(ctx context.Context, signature string) (lock func() error, err error) {
	state, err := txOf(ctx)
	if err != nil {
		return nil, err
	}
	origin, err := tokenOrigin(ctx, state.tx, signature, "")
	if err == nil {
		err = serviceends.Admit(ctx, state.tx, origin.Platform())
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, oauth2.ErrNotFound), errors.Is(err, serviceends.ErrEnded):
		return func() error { return oauth2.ErrNotFound }, nil
	case err != nil:
		return nil, fmt.Errorf("hold the ends of the delegation actor: %w", err)
	}
	return func() error {
		locked, err := tokenOrigin(ctx, state.tx, signature, " for share of token")
		switch {
		case errors.Is(err, pgx.ErrNoRows), errors.Is(err, oauth2.ErrNotFound):
			return oauth2.ErrNotFound
		case err != nil:
			return fmt.Errorf("lock the delegation actor's token: %w", err)
		case *locked != *origin:
			return fmt.Errorf("lock the delegation actor's token: its origin changed from %+v to %+v", *origin, *locked)
		}
		return nil
	}, nil
}
