package access

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sessionMoveAssigned struct {
	sessionMoveConsumed
	SandboxUID             string                       `json:"sandbox_uid,omitempty" format:"uuid" description:"The destination Sandbox UID, returned for legacy moves."`
	LegacySourceSandboxUID string                       `json:"legacy_source_sandbox_uid,omitempty" format:"uuid" description:"The source Sandbox UID, returned for legacy moves."`
	Generation             string                       `json:"generation,omitempty" format:"date-time" description:"The recorded generation in UTC, returned for legacy moves."`
	PriorRegistration      *oauthwire.PriorRegistration `json:"prior_registration,omitempty" description:"Present only for a confirmed keyed legacy service registration."`
}

var (
	errSessionMoveLegacyRegistry     = errors.New("Dispatch cannot confirm the stopped Envoy registration for this legacy move")
	errSessionMoveLegacySource       = errors.New("the legacy source session still has an Envoy registration; repeat the assignment once the listener removes it")
	errSessionMoveLegacyRegistration = errors.New("legacy moves require an untagged keyless registration or a keyed registration of the configured legacy account")
	errSessionMoveLegacyPending      = errors.New("a live box reservation holds this session's move")
)

func (s *Server) readLegacyMoveRegistration(ctx context.Context, sessionID string) (*oauthwire.PriorRegistration, error) {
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
		return &oauthwire.PriorRegistration{Principal: registration.Principal, KeyThumbprint: registration.KeyThumbprint}, nil
	default:
		return nil, errSessionMoveLegacyRegistration
	}
}

func (s *Server) recordLegacySessionMove(ctx context.Context, input sessionMoveAssignInput, sandbox, source uuid.UUID, generation time.Time) (sessionMoveAssigned, error) {
	var assigned bool
	if err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerManagesSessionMoves, func(q store.Queryer) error {
		current, err := core.CurrentSessionMove(ctx, q, input.SessionID)
		assigned = current.MatchesAssignment(input.SandboxUID, generation)
		return err
	}); err != nil {
		return sessionMoveAssigned{}, err
	}
	var prior *oauthwire.PriorRegistration
	readErr := errSessionMoveLegacyRegistry
	if !assigned {
		prior, readErr = s.readLegacyMoveRegistration(ctx, input.SessionID)
	}

	assignment := sessionMoveAssigned{
		sessionMoveConsumed:    sessionMoveConsumed{SessionID: input.SessionID, Person: input.Person},
		SandboxUID:             input.SandboxUID,
		LegacySourceSandboxUID: *input.LegacySourceSandboxUID,
		Generation:             generation.UTC().Format(time.RFC3339Nano),
	}
	err := s.changeSessionMoves(ctx, func(tx pgx.Tx) error {
		if err := lockSessionMoves(ctx, tx, input.SessionID); err != nil {
			return err
		}
		current, err := core.CurrentSessionMove(ctx, tx, input.SessionID)
		if err != nil {
			return err
		}
		if current.Sandbox != "" && current.Person != input.Person {
			return errSessionMoveOwnerConflict
		}
		if current.MatchesAssignment(input.SandboxUID, generation) {
			var principal, thumbprint *string
			err := tx.QueryRow(ctx, `
				select prior_registration_principal, prior_registration_key_thumbprint from session_moves
				where sandbox_uid = $1 and legacy_source_sandbox_uid = $2`, sandbox, source).Scan(&principal, &thumbprint)
			if err != nil {
				return err
			}
			if principal != nil && thumbprint != nil {
				assignment.PriorRegistration = &oauthwire.PriorRegistration{Principal: *principal, KeyThumbprint: *thumbprint}
			}
			return nil
		}
		if current.Sandbox != "" && (current.Sandbox != assignment.LegacySourceSandboxUID || !generation.After(current.Generation)) {
			return errStaleSessionMoveGeneration
		}
		var held, pending bool
		err = tx.QueryRow(ctx, `select
			exists (select 1 from session_moves where sandbox_uid = $1),
			exists (select 1 from session_moves where session_id = $2 and consumed_at is null and expires_at > clock_timestamp())`,
			sandbox, input.SessionID).Scan(&held, &pending)
		if err != nil {
			return err
		}
		if held {
			return pgx.ErrNoRows
		}
		if readErr != nil {
			return readErr
		}
		if pending {
			return errSessionMoveLegacyPending
		}
		var principal, thumbprint *string
		if prior != nil {
			principal, thumbprint = &prior.Principal, &prior.KeyThumbprint
		}
		tag, err := tx.Exec(ctx, `
			insert into session_moves (sandbox_uid, session_id, person, source_machine, expires_at, consumed_at,
				generation, generation_submicro, legacy_source_sandbox_uid, prior_registration_principal, prior_registration_key_thumbprint)
			values ($1, $2, $3, 'watch', statement_timestamp(), statement_timestamp(), $4, $5, $6, $7, $8)
			on conflict (sandbox_uid) do nothing`, sandbox, input.SessionID, input.Person, generation.Truncate(time.Microsecond),
			int16(generation.Nanosecond()%1000), source, principal, thumbprint)
		if err == nil && tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		assignment.PriorRegistration = prior
		return err
	})
	return assignment, err
}
