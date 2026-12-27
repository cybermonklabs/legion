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

func IdentityPrincipal(subject string) string {
	if subject == "" {
		return ""
	}
	return principalIdentity + subject
}
