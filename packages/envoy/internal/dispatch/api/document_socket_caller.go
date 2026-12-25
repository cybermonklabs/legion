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
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// (documentSocketStillResolves) and the login check of a page's write (refuseChangedLogin) each
// a document holds it to the projects that credential reads (withinSeenDocument).
type pageCaller struct {
	caller model.Actor
	human  bool
}

var errNoPagePerson = errorf(apicode.Unauthorized,
	"this request's credential does not hold the "+model.ScopePerson+" scope, so it signs no person in to the page")

func (s *server) pageCallerOf(r *http.Request) (pageCaller, error) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		return pageCaller{}, err
	}
	page := pageCaller{caller: caller, human: human}
	if !caller.Credential.Holds(model.ScopePerson) {
		return page, errNoPagePerson
	}
	return page, nil
}

func (page pageCaller) person() model.Actor {
	return personActor(page.caller, page.caller.Credential.Session)
}

// refuses on a read of the present (refuseLimitedToken): an approve-only token 403
func (s *server) pageLogin(w http.ResponseWriter, r *http.Request, formerHostOrigins []string) (login string, signIn, ok bool) {
	page, err := s.pageCallerOf(r)
	switch {
	case err != nil && presentsAuthorization(r):
		s.writeAuthenticationError(w, r, err)
	case len(formerHostOrigins) != 0 && errors.Is(err, identity.ErrNoIdentity):
		identity.WriteErrorWithFields(w, r, requestRefusalForm(r), err, map[string]any{"former": true, "origins": formerHostOrigins})
	case err != nil:
		closed := accesslog.ClosedByClient(w, err)
		if code, _ := identity.Refusal(err); code == apicode.IdentityError && !closed {
			slog.Warn("dispatch: resolve the request's person failed", apirefusal.LogFields(err)...)
		}
		identity.WriteError(w, r, requestRefusalForm(r), err)
	case page.caller.Credential.ApproveOnly:
		writeError(w, r, apicode.ApproveOnlyToken, s.approveRefusal)
	case !page.caller.Credential.Cut.IsZero():
		writeError(w, r, apicode.AsOfTokenNotServed, "this token reads Dispatch as of "+cutText(page.caller.Credential.Cut)+"; "+authWhoamiRoute+" holds no past answer")
	default:
		return page.person().ID, page.human, true
	}
	return "", false, false
}

const authWhoamiRoute = http.MethodGet + " /auth/whoami"

func (s *server) documentSocketStillResolves(r *http.Request) error {
	var held *admittedCredential
	if record, ok := r.Context().Value(socketAdmissionKey{}).(*socketAdmissionRecord); ok {
		select {
		case <-record.recorded:
			held = &record.admitted
		default:
		}
	}
	if _, presented := ciphertoken.Presented(r); presented {
		if err := s.brokerTokenCheck(r); err != nil {
			return err
		}
		if held == nil {
			return errSocketNotAdmitted
		}
		return nil
	} else if !presentsAuthorization(r) {
		_, err := s.signInLogin(r)
		return err
	} else {
		check := r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, nil))
		resolved, err := s.pageCallerOf(check)
		if err != nil {
			return err
		}
		if held == nil {
			return errSocketNotAdmitted
		}
		if admissionOf(resolved) != *held {
			return errSocketCredentialChanged
		}
	}
	return nil
}

var errSocketCredentialChanged = errors.New("the token this document socket was admitted with has changed its scopes since")

var errSocketNotAdmitted = errors.New("the document socket has no recorded admission")

type admittedCredential struct {
	scopes   string
	readOnly bool
}

func admissionOf(page pageCaller) admittedCredential {
	scopes := slices.Clone(page.caller.Credential.Scopes)
	slices.Sort(scopes)
	return admittedCredential{scopes: strings.Join(scopes, " "), readOnly: page.caller.Credential.ReadOnly}
}

type socketAdmissionKey struct{}

type socketAdmissionRecord struct {
	admitted admittedCredential
	recorded chan struct{}
}

func recordSocketAdmission(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		record := &socketAdmissionRecord{recorded: make(chan struct{})}
		next(w, r.WithContext(context.WithValue(r.Context(), socketAdmissionKey{}, record)))
	}
}

func socketAdmissionRecorded(r *http.Request) <-chan struct{} {
	if record, ok := r.Context().Value(socketAdmissionKey{}).(*socketAdmissionRecord); ok {
		return record.recorded
	}
	return nil
}

func presentsAuthorization(r *http.Request) bool {
	_, present := auth.BearerToken(r)
	return present
}
