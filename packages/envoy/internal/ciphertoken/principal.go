package ciphertoken

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	principalPerson    = "person:"
	principalConsented = "consented:"
	principalService   = "service:"
	principalIdentity  = "oidc:"
)

func (c Caller) Principal() string {
	return oauthwire.Principal(oauthwire.OnBehalfOf(c.Person, c.Service, c.Consented != nil, c.SignIn), c.ProjectScope, c.Projects, c.ReadOnly)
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
