package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	ProjectPrivacyStorePath = "store"
)

// PrivacyStoreOf is the store whose privacy state caller reads and acknowledges: the one
// DISPATCH_PRIVACY_STORES pairs with its issuer and subject, or under DISPATCH_ROLE_FRONT=enforce the
// one whose privacy-<store> role the role front gave it alone. It is "" for any other caller.
func (s *Server) PrivacyStoreOf(caller model.Actor) string {
	subject, proved := ServiceSubjectOf(caller)
	switch {
	case !proved:
		return ""
	case s.Deps.RoleFront.Enforced():
		return privacyStoreOfRoles(caller.Credential.Roles)
	}
	return s.Deps.PrivacyStores[subject]
}

const privacyStoreMessage = "only a listed privacy store can read privacy state or acknowledge for its own store"
