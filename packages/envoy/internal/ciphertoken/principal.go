package ciphertoken

import "github.com/sjawhar/envoy/internal/cipher/oauthwire"

const principalIdentity = "oidc:"

func (c Caller) Principal() string {
	return oauthwire.Principal(oauthwire.OnBehalfOf(c.Person, c.Service, c.Consented != nil, c.SignIn), c.ProjectScope, c.Projects, c.ReadOnly)
}

func IdentityPrincipal(subject string) string {
	if subject == "" {
		return ""
	}
	return principalIdentity + subject
}
