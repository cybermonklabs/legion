package access

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func (s *Server) PageLogin(w http.ResponseWriter, r *http.Request, formerHostOrigins []string) (login string, signIn, ok bool) {
	r = s.WithResolvedCaller(r)
	core.SetTokenExpiryHeader(w, r)
	page, err := s.PageCallerOf(r)
	switch {
	case err != nil && core.PresentsAuthorization(r):
		s.WriteAuthenticationError(w, r, err)
	case len(formerHostOrigins) != 0 && errors.Is(err, identity.ErrNoIdentity):
		identity.WriteErrorWithFields(w, err, &identity.ErrorFields{Former: true, Origins: formerHostOrigins})
	case err != nil:
		closed := accesslog.ClosedByClient(w, err)
		if code, _ := identity.Refusal(err); code == apicode.IdentityError && !closed {
			slog.Warn("dispatch: caller lookup failed", "route", accesslog.RouteOf(r.Context()), "code", code.V1Name(), "error", docs.LoggedFault(err))
		}
		identity.WriteError(w, err)
	case page.Caller.Credential.ApproveOnly:
		core.WriteError(w, r, apicode.ApproveOnlyToken, s.ApproveRefusal)
	case !page.Caller.Credential.Cut.IsZero():
		core.WriteError(w, r, apicode.AsOfTokenNotServed, "this token reads Dispatch as of "+core.CutText(page.Caller.Credential.Cut)+"; "+authWhoamiRoute+" holds no past answer")
	default:
		return page.Person().ID, page.Human, true
	}
	return "", false, false
}

const authWhoamiRoute = http.MethodGet + " /auth/whoami"
