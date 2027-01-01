package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

const DocumentSocketPattern = accesslog.DocumentSocketRoute

const DocSocketCredentialRefusal = "the document socket takes a sign-in, a personal token with person, or a broker-issued DPoP token: nothing ran"

func (s *Server) refuseDocumentSocketCredential(next http.HandlerFunc) http.HandlerFunc {
	rule := DeclaredSocket(DocumentSocketPattern).Caller
	admit := func(w http.ResponseWriter, r *http.Request) {
		var caller ResolvedCaller
		if _, presented := ciphertoken.Presented(r); presented {
			actor, human, err := s.OptionalActor(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			caller = ResolvedCaller{Actor: actor, Human: human}
		} else {
			page, err := s.PageCallerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			caller = ResolvedCaller{Actor: page.Caller, Human: page.Human}
		}
		next(w, AdmitCaller(r, caller))
	}
	broker := s.RefuseLimitedToken(SocketRoute(DocumentSocketPattern), admit)
	present := SocketRoute(DocumentSocketPattern)
	present.Read = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}
	personal := s.RefuseLimitedToken(present, admit)
	return func(w http.ResponseWriter, r *http.Request) {
		kind, _ := PresentedCredential(&s.Deps, r)
		switch kind {
		case CredentialBrokerToken:
			broker(w, r)
		case CredentialPersonalToken:
			personal(w, r)
		case credentialSharedToken, CredentialServiceToken:
			AuthTimeOf(r.Context()).Name(kind, nil, r)
			s.RefuseCaller(w, r, rule)
		default:
			admit(w, r)
		}
	}
}
