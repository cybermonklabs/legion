package access

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func (s *Server) PageLogin(w http.ResponseWriter, r *http.Request, formerHostOrigins []string) (page core.PageCaller, ok bool) {
	r = s.WithResolvedCaller(r)
	core.SetTokenExpiryHeader(w, r)
	page, err := s.PageCallerOf(r)
	switch {
	case err != nil && core.PresentsAuthorization(r):
		s.WriteAuthenticationError(w, r, err)
	case len(formerHostOrigins) != 0 && errors.Is(err, identity.ErrNoIdentity):
		identity.WriteErrorWithFields(w, r, core.RequestRefusalForm(r), err, &identity.ErrorFields{Former: true, Origins: formerHostOrigins})
	case err != nil:
		core.WriteSignInRefusal(w, r, core.RequestRefusalForm(r), err)
	case page.Caller.Credential.ApproveOnly:
		core.WriteError(w, r, apicode.ApproveOnlyToken, s.ApproveRefusal)
	case !page.Caller.Credential.Cut.IsZero():
		core.WriteError(w, r, apicode.AsOfTokenNotServed, "this token reads Dispatch as of "+core.CutText(page.Caller.Credential.Cut)+"; "+authWhoamiRoute+" holds no past answer")
	default:
		return page, true
	}
	return core.PageCaller{}, false
}

func (s *Server) PageMemberKind(w http.ResponseWriter, r *http.Request, page core.PageCaller) (kind *string, ok bool) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil, true
	}
	viewer, err := s.ViewerOf(r.Context(), page.Caller)
	if err != nil {
		s.WriteHandlerError(w, r, core.ViewerReadRefusal(err))
		return nil, false
	}
	return MemberKindOf(viewer, true), true
}

const authWhoamiRoute = http.MethodGet + " /auth/whoami"
