package graph

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/definitions"
	wire "github.com/sjawhar/envoy/dispatchwire/definitions"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// DefinitionOperations binds the operations of the definitions to handlers that run on the server that
// server answers.
func DefinitionOperations(server func() *core.Server) []routing.Binding {
	handle := definitionHandlers{server}
	return []routing.Binding{
		routing.Bind(definitions.List, handle.list, routing.Hooks{}),
		routing.Bind(definitions.Create, handle.create, routing.Hooks{Recovery: routing.Recover(handle.createdAgain, routing.ReplaysMerged)}),
		routing.Bind(definitions.Get, handle.get, routing.Hooks{}),
		routing.Bind(definitions.Stream, handle.stream, routing.Hooks{}),
	}
}

type definitionHandlers struct{ server func() *core.Server }

func (h definitionHandlers) list(ctx context.Context, in *definitions.ListInput) (*definitions.ListAnswer, error) {
	person, err := actingPersonOf(in.Callers())
	if err != nil {
		return nil, err
	}
	items, total, err := graphkit.Of(h.server()).DefinitionsOf(ctx, person.ID, core.PageQuery{Limit: in.Limit})
	if err != nil {
		return nil, err
	}
	return &definitions.ListAnswer{Body: wire.DefinitionList{Items: items, Total: total}}, nil
}

func (h definitionHandlers) create(ctx context.Context, in *definitions.CreateInput) (*definitions.CreateAnswer, error) {
	s := &Server{Server: h.server()}
	request, _ := routing.RequestOf(ctx)
	read, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (wire.Definition, error) {
		started := s.Clock().Now()
		deadline := started.Add(graphkit.Of(s.Server).DefineBound())
		bounded, cancel := s.Clock().WithDeadline(ctx, deadline)
		defer cancel()
		person, err := actingPersonOf(in.Callers())
		if err != nil {
			return wire.Definition{}, err
		}
		caller, err := admittedCallerOf(in.Callers())
		if err != nil {
			return wire.Definition{}, err
		}
		return s.define(bounded, askedDefinition{
			DefineInput: in.Body, testModel: request.Headers.Get(graphkit.TestModelHeader),
			person: person, caller: caller, started: started, deadline: deadline,
		})
	})
	if err != nil {
		return nil, err
	}
	return &definitions.CreateAnswer{Body: read}, nil
}

func (h definitionHandlers) createdAgain(ctx context.Context, request *routing.Request, point core.DefinitionRecovery) (*definitions.CreateAnswer, error) {
	person, err := actingPersonOf(request.Callers)
	if err != nil {
		return nil, err
	}
	read, err := (&Server{Server: h.server()}).definitionAgain(ctx, point.DefinitionID, person.ID)
	if err != nil {
		return nil, err
	}
	return &definitions.CreateAnswer{Body: read}, nil
}

func (h definitionHandlers) get(ctx context.Context, in *definitions.GetInput) (*definitions.GetAnswer, error) {
	if routing.AsksEvents(ctx) {
		draft, err := h.draft(ctx, in)
		if err != nil {
			return nil, err
		}
		return routing.AsEvents[wire.Definition](draft), nil
	}
	person, err := readerOf(in)
	if err != nil {
		return nil, err
	}
	read, err := graphkit.Of(h.server()).DefinitionOf(ctx, in.ID, person.ID)
	if err != nil {
		return nil, err
	}
	return routing.AsJSON(read), nil
}

func (h definitionHandlers) stream(ctx context.Context, in *definitions.GetInput) (*routing.Stream, error) {
	draft, err := h.draft(ctx, in)
	if err != nil {
		return nil, err
	}
	return &routing.Stream{Body: func(ctx huma.Context) {
		r, w := humago.Unwrap(ctx)
		draft(w, r)
	}}, nil
}

func (h definitionHandlers) draft(ctx context.Context, in *definitions.GetInput) (func(http.ResponseWriter, *http.Request), error) {
	person, err := readerOf(in)
	if err != nil {
		return nil, err
	}
	caller, err := admittedCallerOf(in.Callers())
	if err != nil {
		return nil, err
	}
	return (&Server{Server: h.server()}).definitionStream(ctx, in.ID, person.ID, caller)
}

func readerOf(in *definitions.GetInput) (model.Actor, error) {
	person, err := actingPersonOf(in.Callers())
	if err != nil {
		return model.Actor{}, err
	}
	if _, err := uuid.Parse(in.ID); err != nil {
		return model.Actor{}, core.Errorf(apicode.DefinitionNotFound, "%s", apiform.IDPathProblem("definition"))
	}
	return person, nil
}

func actingPersonOf(callers routing.Callers) (model.Actor, error) {
	person, err := callers.Person()
	if err != nil {
		return model.Actor{}, err
	}
	return person.(model.Actor), nil
}

func admittedCallerOf(callers routing.Callers) (model.Actor, error) {
	caller, _, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, err
	}
	return caller.(model.Actor), nil
}
