package documents

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) DocumentSocketStillResolves(r *http.Request) error {
	reader, decided := r.Context().Value(DocumentSocketReaderKey{}).(DocumentSocketReader)
	if _, presented := ciphertoken.Presented(r); presented {
		if err := s.BrokerTokenCheck(r); err != nil {
			return err
		}
		if !decided {
			return errSocketNotAdmitted
		}
		return nil
	} else if !core.PresentsAuthorization(r) {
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
