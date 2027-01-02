package access

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/tokens"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TokenOperations binds the operations of the personal tokens to handlers that run on the server that
// server answers.
func TokenOperations(server func() *core.Server) []routing.Binding {
	handle := tokenHandlers{server}
	return []routing.Binding{
		routing.Bind(tokens.List, handle.list, routing.Hooks{}),
		routing.Bind(tokens.Create, handle.create, routing.Hooks{}),
		routing.Bind(tokens.Change, handle.change, routing.Hooks{
			AuthorizeRequestKey:    handle.authorizeChange,
			AuthorizeStoredSuccess: handle.authorizeStoredChange,
		}),
		routing.Bind(tokens.Revoke, handle.revoke, routing.Hooks{
			AuthorizeRequestKey: handle.authorizeRevoke,
			AuthorizeStoredSuccess: func(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
				return stored, handle.authorizeRevoke(ctx, request)
			},
		}),
	}
}

type tokenHandlers struct{ server func() *core.Server }

func (h tokenHandlers) list(ctx context.Context, in *tokens.ListInput) (*tokens.ListAnswer, error) {
	person, err := tokenOwner(in.Callers())
	if err != nil {
		return nil, err
	}
	page, err := tokens.Pages.Open(in.Page())
	if err != nil {
		return nil, err
	}
	rows, total, err := (&Server{Server: h.server()}).agentTokenPage(ctx, person.ID, page)
	if err != nil {
		return nil, err
	}
	answer := &tokens.ListAnswer{}
	answer.Body.Total = total
	answer.Body.Items, answer.Body.Next = keyset.Cut(page.Page, rows, tokenPlace)
	return answer, nil
}

func tokenPlace(token tokens.Token) keyset.Place {
	return keyset.Place{keyset.IntegerValue(token.CreatedAt.UnixMicro()), keyset.UUIDValue(uuid.MustParse(token.ID))}
}

func (h tokenHandlers) create(ctx context.Context, in *tokens.CreateInput) (*tokens.CreateAnswer, error) {
	person, err := tokenOwner(in.Callers())
	if err != nil {
		return nil, err
	}
	made, err := (&Server{Server: h.server()}).createAgentTokenFrom(ctx, person, createAgentTokenInput{
		Name: in.Body.Name, Scopes: in.Body.Scopes, Projects: in.Body.Projects, ExpiresAt: in.Body.ExpiresAt,
	})
	if err != nil {
		return nil, memberRefusal(err)
	}
	return &tokens.CreateAnswer{Body: tokens.CreatedToken{Token: tokens.Token(made.AgentToken), Secret: made.Token}}, nil
}

func (h tokenHandlers) change(ctx context.Context, in *tokens.ChangeInput) (*tokens.Answer, error) {
	person, err := tokenOwner(in.Callers())
	if err != nil {
		return nil, err
	}
	s, missing := &Server{Server: h.server()}, missingAgentTokenV2(in.ID)
	reach, err := s.heldAgentToken(ctx, in.ID, person.ID, missing)
	if err != nil {
		return nil, err
	}
	changed, err := s.updateAgentTokenScopesFrom(ctx, in.ID, person, reach, updateAgentTokenScopesInput{Scopes: in.Body.Scopes}, missing)
	if err != nil {
		return nil, memberRefusal(err)
	}
	return &tokens.Answer{Body: tokens.Token(changed)}, nil
}

func (h tokenHandlers) authorizeChange(ctx context.Context, request *routing.Request) error {
	person, err := tokenOwner(request.Callers)
	if err != nil {
		return err
	}
	id := request.PathValue("id")
	_, err = (&Server{Server: h.server()}).heldAgentToken(ctx, id, person.ID, missingAgentTokenV2(id))
	return err
}

func (h tokenHandlers) authorizeStoredChange(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	again, err := h.server().CallerAfterWait(ctx)
	if err != nil && !errors.Is(err, core.ErrNoRequestViewer) {
		return nil, err
	}
	return stored, h.authorizeChange(again, request)
}

func memberRefusal(err error) error {
	refused, ok := errors.AsType[*apicode.Refused](err)
	if !ok || refused.Code != apicode.AgentTokenInput && refused.Code != apicode.TokenScopesInput {
		return err
	}
	return apicode.RefuseInput(refused.Input, apicode.InvalidInput, "body.%s: %s", refused.Input, refused.Message)
}

func (h tokenHandlers) revoke(ctx context.Context, in *tokens.RevokeInput) (*tokens.RevokeAnswer, error) {
	person, err := tokenOwner(in.Callers())
	if err != nil {
		return nil, err
	}
	s := &Server{Server: h.server()}
	revoke, err := s.tokenRevokeOf(ctx, in.ID, person.ID)
	if err != nil {
		return nil, err
	}
	revoked, err := s.revokeAgentTokenOf(ctx, revoke.rule, revoke.id, revoke.by, revoke.reach)
	if err == nil && !revoked {
		err = noRevocableAgentTokenV2(in.ID)
	}
	if err != nil {
		return nil, err
	}
	return &tokens.RevokeAnswer{}, nil
}

func (h tokenHandlers) authorizeRevoke(ctx context.Context, request *routing.Request) error {
	person, err := tokenOwner(request.Callers)
	if err != nil {
		return err
	}
	s, named := &Server{Server: h.server()}, request.PathValue("id")
	revoke, err := s.tokenRevokeOf(ctx, named, person.ID)
	if err != nil || revoke.rule == store.OwnerRevokesAnyPersonalToken {
		return err
	}
	held, err := s.holdsAgentToken(ctx, revoke.id, revoke.by, revoke.reach)
	if err == nil && !held {
		err = noRevocableAgentTokenV2(named)
	}
	return err
}

func tokenOwner(callers routing.Callers) (model.Actor, error) {
	person, err := callers.Person()
	if err != nil {
		return model.Actor{}, err
	}
	return person.(model.Actor), nil
}
