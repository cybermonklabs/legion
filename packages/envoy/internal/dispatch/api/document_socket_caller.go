package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func (s *server) pageLogin(w http.ResponseWriter, r *http.Request, formerHostOrigins []string) (login string, signIn, ok bool) {
	r = s.ResolvePersonalToken(r)
	w = core.NameTokenExpiry(w, r)
	page, err := s.PageCallerOf(r)
	switch {
	case err != nil && presentsAuthorization(r):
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

func (s *server) documentSocketStillResolves(r *http.Request) error {
	reader, decided := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if _, presented := ciphertoken.Presented(r); presented {
		if err := s.BrokerTokenCheck(r); err != nil {
			return err
		}
		if !decided {
			return errSocketNotAdmitted
		}
		return nil
	} else if !presentsAuthorization(r) {
		_, err := s.SignInLogin(r)
		return err
	} else {
		check := r.WithContext(context.WithValue(r.Context(), core.ResolvedCallerKey{}, nil))
		resolved, err := s.PageCallerOf(check)
		if err != nil {
			return err
		}
		if !decided {
			return errSocketNotAdmitted
		}
		if admissionOf(resolved) != reader.admitted {
			return errSocketCredentialChanged
		}
	}
	return nil
}

var errSocketCredentialChanged = errors.New("the token this document socket was admitted with has changed its scopes since")

var errSocketNotAdmitted = errors.New("the document socket's upgrade decided no caller")

type admittedCredential struct {
	scopes   string
	readOnly bool
}

func admissionOf(page core.PageCaller) admittedCredential {
	scopes := slices.Clone(page.Caller.Credential.Scopes)
	slices.Sort(scopes)
	return admittedCredential{scopes: strings.Join(scopes, " "), readOnly: page.Caller.Credential.ReadOnly}
}

func presentsAuthorization(r *http.Request) bool {
	_, present := auth.BearerToken(r)
	return present
}
