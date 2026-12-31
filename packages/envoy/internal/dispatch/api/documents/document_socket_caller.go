package documents

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) DocumentSocketStillResolves(r *http.Request) error {
	reader, decided := r.Context().Value(DocumentSocketReaderKey{}).(DocumentSocketReader)
	switch _, presented := ciphertoken.Presented(r); {
	case presented:
		if err := s.BrokerTokenCheck(r); err != nil {
			return err
		}
	case !core.PresentsAuthorization(r):
		_, err := s.SignInLogin(r)
		return err
	default:
		resolved, err := s.PageCallerOf(core.WithoutResolvedCaller(r))
		if err != nil {
			return err
		}
		if decided && admissionOf(resolved) != reader.admitted {
			return errSocketCredentialChanged
		}
	}
	if !decided {
		return errSocketNotAdmitted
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
