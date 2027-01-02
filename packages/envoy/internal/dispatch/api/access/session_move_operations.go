package access

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/dispatchops/sessionmoves"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SessionMoveOperations binds the two calls of a session's move to handlers that run on the server that
// server answers.
func SessionMoveOperations(server func() *core.Server) []routing.Binding {
	handle := sessionMoveHandlers{server}
	return []routing.Binding{
		routing.Bind(sessionmoves.Reserve, handle.reserve, routing.Hooks{}),
		routing.Bind(sessionmoves.Record, handle.record, routing.Hooks{}),
	}
}

type sessionMoveHandlers struct{ server func() *core.Server }

func (h sessionMoveHandlers) reserve(ctx context.Context, in *sessionmoves.ReserveInput) (*sessionmoves.ReserveAnswer, error) {
	s := &Server{Server: h.server()}
	admitted, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	caller := admitted.(model.Actor)
	if in.SessionID != caller.ID {
		return nil, apicode.Refuse(apicode.NotAuthor, "a session reserves the move of its own id, and the address names another session")
	}
	if err := s.reservesSessionMoves(); err != nil {
		return nil, err
	}
	sandbox, named := sandboxUID(in.Body.SandboxUID)
	if !named {
		return nil, apicode.RefuseInput("sandbox_uid", apicode.InvalidInput, "sandbox_uid is the uid of the staged Sandbox, a lowercase UUID that is not all zeros")
	}
	reserved, err := s.reserveSessionMove(ctx, caller, sandbox, in.Body.RegistrationProof)
	if err != nil {
		return nil, err
	}
	return &sessionmoves.ReserveAnswer{CacheControl: sessionmoves.NotStored, Body: sessionmoves.Reservation(reserved)}, nil
}

func (h sessionMoveHandlers) record(ctx context.Context, in *sessionmoves.RecordInput) (*sessionmoves.RecordAnswer, error) {
	s, body := &Server{Server: h.server()}, in.Body
	sandbox, named := sandboxUID(body.SandboxUID)
	if !named {
		return nil, apicode.RefuseInput("sandbox_uid", apicode.InvalidInput, "sandbox_uid is the uid of the Sandbox, a lowercase UUID that is not all zeros")
	}
	person := model.CanonicalLogin(body.Person)
	if person == "" {
		return nil, apicode.RefuseInput("person", apicode.InvalidInput, "person is the owner's label or full login, and cannot be blank")
	}
	if body.State == sessionmoves.Consumed {
		if body.Generation != nil || body.LegacySourceSandboxUID != nil {
			return nil, apicode.Refuse(apicode.InvalidInput, "generation and legacy_source_sandbox_uid go with the state assigned alone")
		}
		consumed, err := s.consumeSessionMove(ctx, in.SessionID, person, sandbox)
		if err != nil {
			return nil, err
		}
		return &sessionmoves.RecordAnswer{CacheControl: sessionmoves.NotStored, Body: sessionmoves.Move{SessionID: consumed.SessionID, Person: consumed.Person}}, nil
	}
	if body.Generation == nil {
		return nil, apicode.RefuseInput("generation", apicode.InvalidInput, "the state assigned requires generation, the time of the watch record that moved the session")
	}
	generation, err := time.Parse(time.RFC3339Nano, *body.Generation)
	if err != nil {
		return nil, apicode.RefuseInput("generation", apicode.InvalidInput, "generation must be an RFC 3339 time in UTC")
	}
	move := sessionMoveAssignment{session: in.SessionID, person: person, sandbox: sandbox, generation: generation}
	if body.LegacySourceSandboxUID != nil {
		admitted, _, err := in.Callers().Admitted()
		if err != nil {
			return nil, err
		}
		if err := s.assignsLegacyMoves(admitted.(model.Actor)); err != nil {
			return nil, err
		}
		source, named := sandboxUID(*body.LegacySourceSandboxUID)
		if !named || source == sandbox {
			return nil, apicode.RefuseInput("legacy_source_sandbox_uid", apicode.InvalidInput, "legacy_source_sandbox_uid must be a lowercase UUID different from sandbox_uid")
		}
		if !canonicalFullLogin(body.Person) {
			return nil, apicode.RefuseInput("person", apicode.InvalidInput, "a legacy move requires the canonical full login of its person")
		}
		move.source = &source
	}
	assigned, err := s.assignSessionMove(ctx, move)
	if err != nil {
		return nil, err
	}
	return &sessionmoves.RecordAnswer{CacheControl: sessionmoves.NotStored, Body: sessionmoves.Move{
		SessionID: assigned.SessionID, Person: assigned.Person, SandboxUID: assigned.SandboxUID,
		LegacySourceSandboxUID: assigned.LegacySourceSandboxUID, Generation: assigned.Generation, PriorRegistration: assigned.PriorRegistration,
	}}, nil
}
