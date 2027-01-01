package access

import (
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

func (s *Server) PageLogin(w http.ResponseWriter, r *http.Request, formerHostOrigins []string) (login string, signIn, ok bool) {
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
		return page.Person().ID, page.Human, true
	}
	return "", false, false
}

const authWhoamiRoute = http.MethodGet + " /auth/whoami"
