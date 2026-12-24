package ciphertoken

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	principalPerson    = "person:"
	principalNamed     = "named:"
	principalConsented = "consented:"
	principalService   = "service:"
	principalIdentity  = "oidc:"
	principalReadOnly  = "read:"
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
	} else if rest, ok := strings.CutPrefix(principal, principalNamed); ok {
		var projects bool
		if _, person, projects = strings.Cut(rest, ":"); !projects {
			return "", false
		}
	} else if rest, ok := strings.CutPrefix(principal, principalConsented); ok {
		at := strings.LastIndexByte(rest, ':')
		if at < 0 {
			return "", false
		}
		person = rest[:at]
	}
	return person, person != "" && !strings.Contains(person, ":")
}
