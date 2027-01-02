package access

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const sessionMoveLife = 15 * time.Minute

type sessionMoveInput struct {
	SandboxUID string `json:"sandbox_uid" required:"true" description:"The uid of the Sandbox the move staged for this session."`
}

type sessionMoveReserveInput struct {
	sessionMoveInput
	RegistrationProof string `json:"registration_proof" required:"true" description:"The proof returned to this session by its current Envoy registration. Send it in the request body only."`
}

type sessionMoveConsumeInput struct {
	sessionMoveInput
	SessionID string `json:"session_id" required:"true" description:"The session id the watch expects this reservation to name."`
	Person    string `json:"person" required:"true" description:"The expected owner label or full login."`
}

type sessionMoveAssignInput struct {
	sessionMoveInput
	SessionID              string  `json:"session_id" required:"true" description:"The session id the watch assigns to the Sandbox."`
	Person                 string  `json:"person" required:"true" description:"The recorded owner. Legacy moves require the canonical full login."`
	Generation             string  `json:"generation" required:"true" format:"date-time" description:"The RFC 3339 UTC timestamp, with up to nine fractional digits, of the watch record that moved the session onto this Sandbox."`
	LegacySourceSandboxUID *string `json:"legacy_source_sandbox_uid,omitempty" format:"uuid" description:"The stopped source Sandbox UID for a legacy move. Only the configured central watch can set it."`
}

type sessionMoveChange struct {
	State                  string  `json:"state" required:"true" enum:"reserved,assigned,consumed"`
	SandboxUID             string  `json:"sandbox_uid" required:"true" description:"The uid of the Sandbox that the session moves to."`
	RegistrationProof      string  `json:"registration_proof,omitempty" description:"For reserved: the proof that the session's current Envoy registration returned to it. Send it in the request body only."`
	Person                 string  `json:"person,omitempty" description:"For assigned and consumed: the owner of the session, as the watch knows them. A legacy move needs the canonical full login."`
	Generation             string  `json:"generation,omitempty" format:"date-time" description:"For assigned: the RFC 3339 UTC timestamp, with up to nine fractional digits, of the watch record that moved the session onto this Sandbox."`
	LegacySourceSandboxUID *string `json:"legacy_source_sandbox_uid,omitempty" format:"uuid" description:"For assigned: the stopped source Sandbox UID of a legacy move. Only the configured central watch can set it."`
}

type sessionMoveAssignment struct {
	sessionMoveInput
	Person                 string  `json:"person" required:"true"`
	Generation             string  `json:"generation" required:"true" format:"date-time"`
	LegacySourceSandboxUID *string `json:"legacy_source_sandbox_uid,omitempty" format:"uuid"`
}

type sessionMoveConsumption struct {
	sessionMoveInput
	Person string `json:"person" required:"true"`
}

type sessionMoveChanged struct {
	SessionID  string     `json:"session_id" description:"The session that moves."`
	SandboxUID string     `json:"sandbox_uid,omitempty" description:"For reserved and assigned: the uid of the Sandbox that the session moves to."`
	Person     string     `json:"person,omitempty" description:"For assigned and consumed: the person who owns the session."`
	ExpiresAt  *time.Time `json:"expires_at,omitempty" description:"For reserved: when the reservation can no longer be consumed."`
}

type sessionMoveAnswer struct {
	SessionID  string    `json:"session_id" description:"The session whose id the Sandbox is to run under: the caller's own."`
	SandboxUID string    `json:"sandbox_uid" description:"The Sandbox uid the reservation names."`
	ExpiresAt  time.Time `json:"expires_at" description:"When the reservation can no longer be consumed."`
}

type sessionMoveConsumed struct {
	SessionID string `json:"session_id" description:"The session id assigned to the Sandbox."`
	Person    string `json:"person" description:"The person who owns the assigned session."`
}

var (
	sessionMoveConsumerRefusal = apicode.Refusal{Condition: apicode.CallerConsumesNoSessionMoves, Code: apicode.SessionMoveConsumerRequired}
	sessionMoveUnheldRefusal   = apicode.Refusal{Condition: apicode.SessionMoveUnheld, Code: apicode.SessionMoveNotFound}
	sessionMoveAssignedRefusal = apicode.Refusal{Condition: apicode.SessionMoveSandboxHeld, Code: apicode.AlreadyActioned}
	sessionMoveOwnerRefusal    = apicode.Refusal{Condition: apicode.SessionMoveOwnerConflict, Code: apicode.NotAuthor}
	sessionMoveStaleRefusal    = apicode.Refusal{Condition: apicode.SessionMoveStale, Code: apicode.AlreadyActioned}
)

func (s *Server) createSessionMove(w http.ResponseWriter, r *http.Request) {
	s.reserveSessionMove(w, r, http.StatusCreated)
}

func (s *Server) putSessionMoveReservation(w http.ResponseWriter, r *http.Request) {
	s.reserveSessionMove(w, r, http.StatusOK)
}

func (s *Server) reserveSessionMove(w http.ResponseWriter, r *http.Request, status int) {
	ctx := r.Context()
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if named := r.PathValue("session_id"); named != "" && named != actor.ID {
		core.WriteError(w, r, apicode.NotAuthor, "a box reserves the move of its own session alone")
		return
	}
	person := model.CanonicalLogin(*actor.Owner)
	if len(s.Deps.SessionMoveConsumers) == 0 {
		core.WriteError(w, r, apicode.NotAuthor, "session move reservations are disabled until a consumer is configured")
		return
	}
	var input sessionMoveReserveInput
	if _, err := core.ReadJSONBodyAllowingNUL(r, &input, core.MaxJSONRequestBytes, core.ErrJSONTooLarge); err != nil {
		var refusal *apicode.Refused
		if errors.As(err, &refusal) && (refusal.Code == apicode.JSONContentType || refusal.Code == apicode.RequestTooLarge) {
			s.WriteHandlerError(w, r, refusal)
		} else {
			core.WriteError(w, r, apicode.InvalidJSON, "invalid session move reservation body")
		}
		return
	}
	sandbox, err := uuid.Parse(input.SandboxUID)
	if err != nil || sandbox == uuid.Nil || sandbox.String() != input.SandboxUID {
		core.WriteError(w, r, apicode.InvalidAsk, "a session move names the staged Sandbox by its uid, a lowercase UUID")
		return
	}
	if s.Deps.Envoy == nil {
		core.WriteError(w, r, apicode.EnvoyUnavailable, "Dispatch cannot verify that the session is live")
		return
	}
	stop := core.AuthTimeOf(ctx).Span()
	session, err := s.Deps.Envoy.LiveMoveRegistration(ctx, actor.ID)
	stop()
	if err != nil && !errors.Is(err, dispatchenvoy.ErrNotFound) {
		accesslog.ClosedByClient(w, err)
		core.WriteError(w, r, apicode.EnvoyUnavailable, "Dispatch cannot verify that the session is live")
		return
	}
	if err != nil {
		core.WriteError(w, r, apicode.NotAuthor, "the session must be live to reserve the move of its id")
		return
	}
	if _, err := liveMoveOwner(session.RegistrationPrincipal); err != nil {
		switch {
		case errors.Is(err, errSessionMoveNonPerson):
			core.WriteError(w, r, apicode.SessionMoveNonPerson, err.Error())
		case errors.Is(err, errSessionMoveUnsupportedPrincipal):
			core.WriteError(w, r, apicode.NotAuthor, err.Error())
		default:
			core.WriteError(w, r, apicode.EnvoyUnavailable, err.Error())
		}
		return
	}
	if presented := actor.Credential.KeyThumbprint; presented == "" || session.KeyThumbprint != presented {
		core.WriteError(w, r, apicode.NotAuthor, "this request's credential is not bound to the key the session's current Envoy "+
			"registration was made with, so it is not the live session")
		return
	}
	hash := sha256.Sum256([]byte(input.RegistrationProof))
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], hash[:])
	if input.RegistrationProof == "" || subtle.ConstantTimeCompare(encoded[:], []byte(session.ProofHash)) != 1 {
		core.WriteError(w, r, apicode.NotAuthor, "this request does not prove the session's current Envoy registration")
		return
	}
	var answer sessionMoveAnswer
	err = s.changeSessionMoves(ctx, func(tx pgx.Tx) error {
		if err := lockSessionMoves(ctx, tx, actor.ID); err != nil {
			return fmt.Errorf("lock the session's move: %w", err)
		}
		if _, err := tx.Exec(ctx, `
        delete from session_moves
        where session_id = $1 and consumed_at is null and expires_at <= clock_timestamp()`, actor.ID); err != nil {
			return fmt.Errorf("clear the session's expired reservation: %w", err)
		}
		return tx.QueryRow(ctx, `
        insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
        values ($1, $2, $3, $4::uuid, clock_timestamp() + $5::interval)
        returning session_id, sandbox_uid::text, expires_at`,
			actor.ID, person, actor.Credential.BoxMachine, sandbox.String(), sessionMoveLife.String()).
			Scan(&answer.SessionID, &answer.SandboxUID, &answer.ExpiresAt)
	})
	state := store.ReadSQLState(err)
	switch {
	case state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == "session_moves_one_pending":
		core.WriteError(w, r, apicode.NotAuthor, "this session already holds a live reservation of its move")
		return
	case state.Is(pgerrcode.UniqueViolation):
		core.WriteError(w, r, apicode.NotAuthor, "this Sandbox uid is reserved already, or a move spent it")
		return
	case err != nil:
		s.WriteHandlerError(w, r, fmt.Errorf("reserve the session move: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	core.WriteJSON(w, status, answer)
}

func lockSessionMoves(ctx context.Context, tx pgx.Tx, session string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`, session)
}

func (s *Server) changeSessionMoves(ctx context.Context, change func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Deps.Store.Pool, func(tx pgx.Tx) error {
		return store.AsOwner(ctx, tx, store.OwnerManagesSessionMoves, change)
	})
}

func (s *Server) consumeSessionMove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input sessionMoveConsumeInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sandbox, err := uuid.Parse(input.SandboxUID)
	if err != nil || sandbox == uuid.Nil || sandbox.String() != input.SandboxUID {
		core.WriteError(w, r, apicode.InvalidAsk, "a session move is consumed by the staged Sandbox's uid, a lowercase UUID")
		return
	}
	input.SessionID = strings.TrimSpace(cmp.Or(r.PathValue("session_id"), input.SessionID))
	input.Person = model.CanonicalLogin(input.Person)
	if input.SessionID == "" || input.Person == "" {
		core.WriteError(w, r, apicode.InvalidAsk, "consuming a session move requires session_id and person")
		return
	}
	var consumed sessionMoveConsumed
	err = s.changeSessionMoves(ctx, func(tx pgx.Tx) error {
		var session string
		if err := tx.QueryRow(ctx, `select session_id from session_moves where sandbox_uid = $1::uuid`,
			sandbox).Scan(&session); err != nil {
			return err
		}
		if err := lockSessionMoves(ctx, tx, session); err != nil {
			return err
		}
		var wasConsumed, superseded bool
		if err := tx.QueryRow(ctx, `
            select move.person, move.consumed_at is not null,
                case when move.consumed_at is null then exists (
                    select 1 from session_moves newer
                    where newer.session_id = move.session_id and newer.consumed_at >= move.created_at
                ) else false end
            from session_moves move
            where move.sandbox_uid = $1::uuid and move.session_id = $2
                and (move.consumed_at is not null or move.expires_at > clock_timestamp())`,
			sandbox, session).Scan(&consumed.Person, &wasConsumed, &superseded); err != nil {
			return err
		}
		if input.SessionID != session {
			return errSessionMoveSessionMismatch
		}
		if !sessionMoveOwnerMatches(input.Person, model.CanonicalLogin(consumed.Person)) {
			return errSessionMoveOwnerConflict
		}
		if superseded {
			return errStaleSessionMoveGeneration
		}
		consumed.SessionID = session
		current, err := core.CurrentSessionMove(ctx, tx, session)
		if err != nil {
			return err
		}
		if current.Sandbox != "" && current.Person != consumed.Person {
			return errSessionMoveOwnerConflict
		}
		if wasConsumed {
			if current.Sandbox != input.SandboxUID {
				return errStaleSessionMoveGeneration
			}
			return nil
		}
		return tx.QueryRow(ctx, `
            update session_moves set consumed_at = statement_timestamp(), generation = statement_timestamp()
            where sandbox_uid = $1::uuid and session_id = $2 and person = $3
                and consumed_at is null and expires_at > clock_timestamp()
            returning session_id, person`, sandbox, session, consumed.Person).Scan(&consumed.SessionID, &consumed.Person)
	})
	switch {
	case errors.Is(err, errSessionMoveOwnerConflict), errors.Is(err, errSessionMoveSessionMismatch):
		core.WriteError(w, r, apicode.NotAuthor, err.Error())
		return
	case errors.Is(err, errStaleSessionMoveGeneration):
		core.WriteError(w, r, apicode.AlreadyActioned, err.Error())
		return
	case errors.Is(err, pgx.ErrNoRows):
		core.WriteError(w, r, apicode.SessionMoveNotFound, "no live reservation or assignment names this Sandbox")
		return
	case err != nil:
		s.WriteHandlerError(w, r, fmt.Errorf("consume the session move: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	core.WriteJSON(w, http.StatusOK, consumed)
}

var (
	sessionMoveGenerationPattern       = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|\+00:00)$`)
	errStaleSessionMoveGeneration      = errors.New("the current assignment supersedes this move")
	errSessionMoveOwnerConflict        = errors.New("the move must match the session's recorded owner")
	errSessionMoveSessionMismatch      = errors.New("the expected session id does not match the reservation")
	errSessionMoveNonPerson            = errors.New("the authenticated registration names a service principal")
	errSessionMoveUnsupportedPrincipal = errors.New("the authenticated registration uses an unsupported principal type")
	errSessionMoveRegistry             = errors.New("Dispatch cannot confirm the session's Envoy registration owner")
)

func sessionMoveOwnerMatches(label, owner string) bool {
	local, _, _ := strings.Cut(owner, "@")
	return owner != "" && (label == owner || label == local)
}

func (s *Server) sessionMoveRegistryOwner(ctx context.Context, sessionID string) (string, error) {
	if s.Deps.Envoy == nil {
		return "", errSessionMoveRegistry
	}
	registration, err := s.Deps.Envoy.LiveMoveRegistration(ctx, sessionID)
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		owner, err := s.Deps.Envoy.StoppedMoveOwner(ctx, sessionID)
		if err != nil {
			return "", errSessionMoveRegistry
		}
		if owner.NonPerson {
			return "", errSessionMoveNonPerson
		}
		if owner.Unsupported {
			return "", errSessionMoveUnsupportedPrincipal
		}
		if person := model.CanonicalLogin(owner.Person); person != "" {
			return person, nil
		}
		return "", errSessionMoveRegistry
	}
	if err != nil {
		return "", errSessionMoveRegistry
	}
	return liveMoveOwner(registration.RegistrationPrincipal)
}

func liveMoveOwner(principal string) (string, error) {
	kind, name, tagged := strings.Cut(principal, ":")
	if !tagged || kind == "" || strings.IndexFunc(kind, unicode.IsSpace) >= 0 || strings.TrimSpace(name) == "" {
		return "", errSessionMoveRegistry
	}
	switch kind {
	case "person":
		return name, nil
	case "service":
		return "", errSessionMoveNonPerson
	default:
		return "", errSessionMoveUnsupportedPrincipal
	}
}

func (s *Server) assignSessionMove(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var input sessionMoveAssignInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.SessionID = cmp.Or(r.PathValue("session_id"), input.SessionID)
	sandbox, err := uuid.Parse(input.SandboxUID)
	if err != nil || sandbox == uuid.Nil || sandbox.String() != input.SandboxUID {
		core.WriteError(w, r, apicode.InvalidAsk, "a session move assignment names the Sandbox by its uid, a lowercase UUID")
		return
	}
	var source uuid.UUID
	if input.LegacySourceSandboxUID != nil {
		if !s.Deps.SessionMoveLegacy.Admits(caller) {
			core.WriteError(w, r, apicode.SessionMoveConsumerRequired, "only the configured central watch can assign a legacy move")
			return
		}
		source, err = uuid.Parse(*input.LegacySourceSandboxUID)
		if err != nil || source == uuid.Nil || source == sandbox || source.String() != *input.LegacySourceSandboxUID {
			core.WriteError(w, r, apicode.InvalidAsk, "legacy_source_sandbox_uid must be a lowercase UUID different from sandbox_uid")
			return
		}
		local, domain, _ := strings.Cut(input.Person, "@")
		if local == "" || domain == "" || strings.Contains(domain, "@") || strings.IndexFunc(input.Person, unicode.IsSpace) >= 0 ||
			input.Person != model.CanonicalLogin(input.Person) || input.SessionID == "" || input.SessionID != strings.TrimSpace(input.SessionID) {
			core.WriteError(w, r, apicode.InvalidAsk, "a legacy move requires the exact session id and canonical full login")
			return
		}
	} else {
		input.SessionID = strings.TrimSpace(input.SessionID)
		input.Person = model.CanonicalLogin(input.Person)
		if input.SessionID == "" || input.Person == "" {
			core.WriteError(w, r, apicode.InvalidAsk, "a session move assignment requires session_id and person")
			return
		}
	}
	generation, err := time.Parse(time.RFC3339Nano, input.Generation)
	if err != nil || !sessionMoveGenerationPattern.MatchString(input.Generation) {
		core.WriteError(w, r, apicode.InvalidAsk, "a session move assignment requires generation as an RFC 3339 UTC timestamp with at most nine fractional digits")
		return
	}
	var assignment sessionMoveAssigned
	if input.LegacySourceSandboxUID != nil {
		assignment, err = s.recordLegacySessionMove(r.Context(), input, sandbox, source, generation)
	} else {
		assignment.sessionMoveConsumed, err = s.recordSessionMove(r.Context(), input, sandbox, generation)
	}
	switch {
	case errors.Is(err, errSessionMoveRegistry), errors.Is(err, errSessionMoveLegacyRegistry):
		core.WriteError(w, r, apicode.EnvoyUnavailable, err.Error())
		return
	case errors.Is(err, errSessionMoveLegacySource):
		core.WriteError(w, r, apicode.SessionMoveSourceRegistered, err.Error())
		return
	case errors.Is(err, errSessionMoveNonPerson):
		core.WriteError(w, r, apicode.SessionMoveNonPerson, err.Error())
		return
	case errors.Is(err, errSessionMoveOwnerConflict), errors.Is(err, errSessionMoveUnsupportedPrincipal),
		errors.Is(err, errSessionMoveLegacyRegistration):
		core.WriteError(w, r, apicode.NotAuthor, err.Error())
		return
	case errors.Is(err, errStaleSessionMoveGeneration), errors.Is(err, errSessionMoveLegacyPending):
		core.WriteError(w, r, apicode.AlreadyActioned, err.Error())
		return
	case errors.Is(err, pgx.ErrNoRows):
		core.WriteError(w, r, apicode.AlreadyActioned, "this Sandbox already has a reservation or assignment; it cannot be assigned here")
		return
	case err != nil:
		s.WriteHandlerError(w, r, fmt.Errorf("assign the session to a Sandbox: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	core.WriteJSON(w, http.StatusOK, assignment)
}

func (s *Server) recordSessionMove(ctx context.Context, input sessionMoveAssignInput, sandbox uuid.UUID, generation time.Time) (sessionMoveConsumed, error) {
	var hasMove bool
	if err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerManagesSessionMoves, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select exists (select 1 from session_moves where session_id = $1 and consumed_at is not null)
			    or exists (select 1 from session_moves where session_id = $1 and consumed_at is null)`,
			input.SessionID).Scan(&hasMove)
	}); err != nil {
		return sessionMoveConsumed{}, fmt.Errorf("read session moves before assignment: %w", err)
	}
	var registryOwner string
	var registryErr error
	if !hasMove {
		registryOwner, registryErr = s.sessionMoveRegistryOwner(ctx, input.SessionID)
	}
	assignment := sessionMoveConsumed{SessionID: input.SessionID}
	err := s.changeSessionMoves(ctx, func(tx pgx.Tx) error {
		if err := lockSessionMoves(ctx, tx, input.SessionID); err != nil {
			return err
		}
		current, err := core.CurrentSessionMove(ctx, tx, input.SessionID)
		if err != nil {
			return err
		}
		owner := current.Person
		if current.Sandbox == "" {
			err := tx.QueryRow(ctx, `select person from session_moves where session_id = $1 and consumed_at is null`,
				input.SessionID).Scan(&owner)
			switch {
			case err == nil:
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			case hasMove:
				return errSessionMoveRegistry
			default:
				if registryErr != nil {
					return registryErr
				}
				owner = registryOwner
			}
		}
		owner = model.CanonicalLogin(owner)
		if !sessionMoveOwnerMatches(input.Person, owner) {
			return errSessionMoveOwnerConflict
		}
		assignment.Person = owner
		if current.MatchesAssignment(input.SandboxUID, generation) {
			var legacy bool
			if err := tx.QueryRow(ctx, `select legacy_source_sandbox_uid is not null from session_moves where sandbox_uid = $1`, sandbox).Scan(&legacy); err != nil {
				return err
			}
			if legacy {
				return errStaleSessionMoveGeneration
			}
			return nil
		}
		if current.Sandbox != "" && !generation.After(current.Generation) {
			return errStaleSessionMoveGeneration
		}
		return insertSessionMove(ctx, tx, input, sandbox, owner, generation, nil)
	})
	return assignment, err
}

// insertSessionMove answers pgx.ErrNoRows where the Sandbox has a move already.
func insertSessionMove(ctx context.Context, tx pgx.Tx, input sessionMoveAssignInput, sandbox uuid.UUID, person string, generation time.Time, prior *cipheroauth.PriorRegistration) error {
	var principal, thumbprint *string
	if prior != nil {
		principal, thumbprint = &prior.Principal, &prior.KeyThumbprint
	}
	tag, err := tx.Exec(ctx, `
		insert into session_moves (sandbox_uid, session_id, person, source_machine, expires_at, consumed_at,
			generation, generation_submicro, legacy_source_sandbox_uid, prior_registration_principal, prior_registration_key_thumbprint)
		values ($1, $2, $3, 'watch', statement_timestamp(), statement_timestamp(), $4, $5, $6::uuid, $7, $8)
		on conflict (sandbox_uid) do nothing`, sandbox, input.SessionID, person, generation.Truncate(time.Microsecond),
		int16(generation.Nanosecond()%1000), input.LegacySourceSandboxUID, principal, thumbprint)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}
