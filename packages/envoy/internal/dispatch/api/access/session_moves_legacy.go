package access

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/dispatchops/sessionmoves"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sessionMoveAssigned struct {
	sessionMoveConsumed
	SandboxUID             string                         `json:"sandbox_uid,omitempty" format:"uuid" description:"The destination Sandbox UID, returned for legacy moves."`
	LegacySourceSandboxUID string                         `json:"legacy_source_sandbox_uid,omitempty" format:"uuid" description:"The source Sandbox UID, returned for legacy moves."`
	Generation             string                         `json:"generation,omitempty" format:"date-time" description:"The recorded generation in UTC, returned for legacy moves."`
	PriorRegistration      *cipheroauth.PriorRegistration `json:"prior_registration,omitempty" description:"Present only for a confirmed keyed legacy service registration."`
}

var (
	errSessionMoveLegacyRegistry     = errors.New("Dispatch cannot confirm the stopped Envoy registration for this legacy move")
	errSessionMoveLegacySource       = errors.New("the legacy source session still has an Envoy registration; repeat the assignment once the listener removes it")
	errSessionMoveLegacyRegistration = errors.New("legacy moves require an untagged keyless registration or a keyed registration of the configured legacy account")
	errSessionMoveLegacyPending      = errors.New("a live box reservation holds this session's move")
)

func (s *Server) readLegacyMoveRegistration(ctx context.Context, sessionID string) (*cipheroauth.PriorRegistration, error) {
	if s.Deps.Envoy == nil {
		return nil, errSessionMoveLegacyRegistry
	}
	registration, err := s.Deps.Envoy.StoppedMoveRegistration(ctx, sessionID)
	if errors.Is(err, dispatchenvoy.ErrStillRegistered) {
		return nil, errSessionMoveLegacySource
	}
	if err != nil {
		return nil, errSessionMoveLegacyRegistry
	}
	switch {
	case registration.Principal == "" && registration.KeyThumbprint == "":
		return nil, nil
	case registration.Principal == "service:"+s.Deps.SessionMoveLegacy.Account && registration.KeyThumbprint != "":
		return &cipheroauth.PriorRegistration{Principal: registration.Principal, KeyThumbprint: registration.KeyThumbprint}, nil
	default:
		return nil, errSessionMoveLegacyRegistration
	}
}

func (s *Server) recordLegacySessionMove(ctx context.Context, move sessionMoveAssignment) (sessionMoveAssigned, error) {
	var held bool
	if err := store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, sessionmoves.OwnerManagesSessionMoves, func(q store.Queryer) error {
		current, err := core.CurrentSessionMove(ctx, q, move.session)
		held = current.MatchesAssignment(move.sandbox.String(), move.generation)
		return err
	}); err != nil {
		return sessionMoveAssigned{}, err
	}
	var prior *cipheroauth.PriorRegistration
	readErr := errSessionMoveLegacyRegistry
	if !held {
		prior, readErr = s.readLegacyMoveRegistration(ctx, move.session)
	}

	assigned := sessionMoveAssigned{
		sessionMoveConsumed:    sessionMoveConsumed{SessionID: move.session, Person: move.person},
		SandboxUID:             move.sandbox.String(),
		LegacySourceSandboxUID: move.source.String(),
		Generation:             move.generation.UTC().Format(time.RFC3339Nano),
	}
	err := s.changeSessionMoves(ctx, func(tx pgx.Tx) error {
		if err := lockSessionMoves(ctx, tx, move.session); err != nil {
			return err
		}
		current, err := core.CurrentSessionMove(ctx, tx, move.session)
		if err != nil {
			return err
		}
		if current.Sandbox != "" && current.Person != move.person {
			return errSessionMoveOwnerConflict
		}
		if current.MatchesAssignment(move.sandbox.String(), move.generation) {
			var principal, thumbprint *string
			err := tx.QueryRow(ctx, `
				select prior_registration_principal, prior_registration_key_thumbprint from session_moves
				where sandbox_uid = $1 and legacy_source_sandbox_uid = $2`, move.sandbox, *move.source).Scan(&principal, &thumbprint)
			if err != nil {
				return err
			}
			if principal != nil && thumbprint != nil {
				assigned.PriorRegistration = &cipheroauth.PriorRegistration{Principal: *principal, KeyThumbprint: *thumbprint}
			}
			return nil
		}
		if current.Sandbox != "" && (current.Sandbox != assigned.LegacySourceSandboxUID || !move.generation.After(current.Generation)) {
			return errStaleSessionMoveGeneration
		}
		var taken, pending bool
		err = tx.QueryRow(ctx, `select
			exists (select 1 from session_moves where sandbox_uid = $1),
			exists (select 1 from session_moves where session_id = $2 and consumed_at is null and expires_at > clock_timestamp())`,
			move.sandbox, move.session).Scan(&taken, &pending)
		if err != nil {
			return err
		}
		if taken {
			return pgx.ErrNoRows
		}
		if readErr != nil {
			return readErr
		}
		if pending {
			return errSessionMoveLegacyPending
		}
		assigned.PriorRegistration = prior
		return insertSessionMove(ctx, tx, move, move.person, prior)
	})
	return assigned, err
}
