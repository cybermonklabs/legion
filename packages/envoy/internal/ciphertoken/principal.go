package ciphertoken

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	principalPerson    = "person:"
	principalConsented = "consented:"
	principalIdentity  = "oidc:"
)

// Principal is who the caller's session is recorded and compared as. An omitted project counts as a
// listed one, so that a token that lost its project stays who it was and never becomes the token of
// the same person that lists none.
func (c Caller) Principal() string {
	return oauthwire.Principal(oauthwire.OnBehalfOf(c.Person, c.Service, c.Consented != nil, c.SignIn), c.ProjectScope, withOmitted(c.Projects, c.OmittedProjects), c.ReadOnly)
}

func IdentityPrincipal(subject string) string {
	if subject == "" {
		return ""
	}
	return principalIdentity + subject
}

func (c Caller) ActsForPersonOf(principal string) bool {
	if c.Person == "" || c.ProjectScope != ProjectScopePerson || c.Consented != nil || c.ReadOnly || c.ResultsOnly || c.ApproveOnly || c.Delegated {
		return false
	}
	person, named := personOf(principal)
	return named && person == c.Person
}

func personOf(principal string) (string, bool) {
	var person string
	if rest, ok := strings.CutPrefix(principal, principalPerson); ok {
		person = rest
	} else if rest, ok := strings.CutPrefix(principal, principalConsented); ok {
		at := strings.LastIndexByte(rest, ':')
		if at < 0 {
			return "", false
		}
		person = rest[:at]
	}
	return person, person != "" && !strings.Contains(person, ":")
}
