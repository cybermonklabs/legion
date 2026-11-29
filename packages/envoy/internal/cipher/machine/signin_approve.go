package machine

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// ErrSignInEnded refuses a box-approve decision after the sign-in was revoked.
var ErrSignInEnded = errors.New("the person revoked this box sign-in")

// lookupSignInApprove reads a box-approve request even after it can no longer be decided.
// A revocation before the deadline ends an undecided request and stays visible after the deadline.
func (s *Service) lookupSignInApprove(ctx context.Context, code string) (RecordView, error) {
	req, err := s.Store.LookupSignInApprove(ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		return RecordView{}, ErrNotFound
	}
	if err != nil {
		return RecordView{}, err
	}
	state := req.State
	switch state {
	case oauthwire.ApproveRequestRefused:
		state = "denied"
	case oauthwire.ApproveRequestPending, oauthwire.ApproveRequestExpired:
		if req.RevokedAt != nil && req.RevokedAt.Before(req.ExpiresAt) {
			state = "revoked"
		}
	}
	return RecordView{
		Kind: wire.KindPersonSignInApprove, RecordID: req.ID, Approver: req.Person, State: state,
		MachineAccount: req.MachineAccount, Thumbprint: req.Thumbprint,
		CreatedAt: req.CreatedAt, ExpiresAt: req.ExpiresAt, DecidedAt: req.DecidedAt,
	}, nil
}

// DecideSignInApprove checks the normalized code, person and live pending request under the
// store's locks. It checks scopes before the store writes either the decision or the grant.
// The sign-in's approve bit and its approved request commit together.
func (s *Service) DecideSignInApprove(ctx context.Context, id string, approve bool, login, code string, scopes *[]string) (string, error) {
	var state string
	err := pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		var err error
		state, err = store.DecideSignInApproveTx(ctx, tx, id, login, oauth.NormalizeUserCode(code), approve, func() error {
			switch {
			case approve && (scopes == nil || len(*scopes) != 1 || (*scopes)[0] != oauthwire.ScopeApprove):
				return fmt.Errorf("%w: a box-approve request must grant approve alone", ErrScopesRequired)
			case !approve && scopes != nil:
				return ErrDenialTakesNoScopes
			}
			return nil
		})
		return err
	})
	var guard *pgconn.PgError
	switch {
	case err == nil:
		return state, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", ErrNotFound
	case errors.Is(err, store.ErrSignInApproveCodeMismatch):
		return "", ErrCodeMismatch
	case errors.Is(err, store.ErrSignInApproveAlreadyDecided), errors.As(err, &guard) && guard.Code == "23514":
		return "", ErrAlreadyDecided
	case errors.Is(err, store.ErrSignInApproveExpired):
		return "", ErrLoginExpired
	case errors.Is(err, store.ErrSignInRevoked):
		return "", ErrSignInEnded
	default:
		return "", err
	}
}
