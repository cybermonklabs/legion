package requestkit

import (
	"context"
	"errors"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

func (s *Server) DecideServiceToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lists := s.ServiceSubjectLists(); !lists.AnySubject() && !lists[core.MountedServiceList(r.Context())].HeldWhenEmpty {
			handler(w, r)
			return
		}
		if token, present := auth.BearerToken(r); !present || !oidc.LooksLikeJWT(token) {
			handler(w, r)
			return
		}
		if presented, _ := s.CredentialOf(r); presented != core.CredentialServiceToken {
			handler(w, r)
			return
		}
		actor, human, err := s.OptionalActor(r)
		if errors.Is(err, core.ErrServiceTokenOffItsRoute) {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		decided := core.ResolvedCaller{Actor: actor, Human: human, Err: err}
		handler(w, r.WithContext(context.WithValue(r.Context(), core.ResolvedCallerKey{}, decided)))
	}
}
