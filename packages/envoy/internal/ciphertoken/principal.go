package ciphertoken

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	principalPerson   = "person:"
	principalNamed    = "named:"
	principalService  = "service:"
	principalIdentity = "oidc:"
	principalReadOnly = "read:"
)

// Principal is the principal c acts for, in the form this file's comment spells. A Caller names a
// person or a service, never both and never neither, and the verifier answers a person beside the
// project scope named or person alone, so every Caller has one form; a person beside any other
// scope is read as an entry's, never as the person's own. A consented token, which is a person's
// Dispatch sign-in and carries the person scope (shapeOf), is read before that scope, so it is a
// sign-in's principal and never its person's own.
func (c Caller) Principal() string {
	var principal string
	switch {
	case c.Person == "":
		principal = principalService + c.Service
	case c.Consented != nil:
		principal = oauthwire.ConsentedPrincipal(c.Person, c.SignIn)
	case c.ProjectScope == ProjectScopePerson:
		principal = principalPerson + c.Person
	default:
		principal = principalNamed + strings.Join(c.Projects, ",") + ":" + c.Person
	}
	if c.ReadOnly {
		return principalReadOnly + principal
	}
	return principal
}

// IdentityPrincipal is the principal of a verified identity token naming subject (the form
// oidc:<subject>), and none for an empty subject.
func IdentityPrincipal(subject string) string {
	if subject == "" {
		return ""
	}
	return principalIdentity + subject
}
