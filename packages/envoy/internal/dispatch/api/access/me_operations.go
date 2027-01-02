package access

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/me"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// GitHubAccount is the GitHub account linked to the verified principal of person's browser, whose link it
// ends first where end says so. verified is false for a request that names no such principal.
type GitHubAccount func(ctx context.Context, server *core.Server, callers routing.Callers, person string, end bool) (status me.GitHubAccountStatus, verified bool, err error)

// MeOperations binds the operations on the caller's own entry to handlers that run on the server that
// server answers.
func MeOperations(server func() *core.Server, account GitHubAccount) []routing.Binding {
	handle := meHandlers{server, account}
	return []routing.Binding{
		routing.Bind(me.Read, handle.read, routing.Hooks{}),
		routing.Bind(me.Change, handle.change, routing.Hooks{}),
	}
}

type meHandlers struct {
	server  func() *core.Server
	account GitHubAccount
}

func (h meHandlers) read(ctx context.Context, in *me.ReadInput) (*me.ReadAnswer, error) {
	return h.answer(ctx, in.Callers(), false)
}

func (h meHandlers) change(ctx context.Context, in *me.ChangeInput) (*me.ReadAnswer, error) {
	account, named := in.Members()["github_account"]
	if !named {
		return nil, apicode.Refuse(apicode.InvalidInput, "the body names nothing to change: send github_account")
	}
	if string(account) != "null" {
		return nil, apicode.RefuseInput("github_account", apicode.InvalidInput,
			"github_account takes null alone, which ends the link: an account is linked by GitHub's own sign-in")
	}
	answer, err := h.answer(ctx, in.Callers(), true)
	if err == nil && answer.Body.GitHubAccount == nil {
		return nil, apicode.Refuse(apicode.BrowserSignInRequired,
			"this browser's sign-in names no verified account, which a GitHub account is linked to: sign in again")
	}
	return answer, err
}

func (h meHandlers) answer(ctx context.Context, callers routing.Callers, endLink bool) (*me.ReadAnswer, error) {
	admitted, human, err := callers.Admitted()
	if err != nil {
		return nil, err
	}
	caller := admitted.(model.Actor)
	request, _ := routing.RequestOf(ctx)
	who, err := (&Server{Server: h.server()}).whoIs(ctx, request.Headers, caller, human)
	if err != nil {
		return nil, err
	}
	who.LeftOut = []string{"github_account"}
	if human {
		account, verified, err := h.account(ctx, h.server(), callers, caller.ID, endLink)
		if err != nil {
			return nil, err
		}
		if verified {
			who.GitHubAccount, who.LeftOut = &account, []string{}
		}
	}
	return &me.ReadAnswer{Body: who}, nil
}

func (s *Server) whoIs(ctx context.Context, sent http.Header, caller model.Actor, human bool) (me.MeV2, error) {
	who := MeOf(&http.Request{Header: sent}, caller, human)
	who.Origins = s.Deps.WhoamiOrigins
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return who, nil
	}
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return me.MeV2{}, core.ViewerReadRefusal(err)
	}
	who.MemberKind = MemberKindOf(viewer, true)
	who.Admin = core.AdminReachesCaller(viewer, caller, human, "", s.Deps.Admins)
	return who, nil
}
