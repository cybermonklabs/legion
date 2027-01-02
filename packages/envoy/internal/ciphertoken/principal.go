package ciphertoken

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	principalPerson    = "person:"
	principalConsented = "consented:"
	principalService   = "service:"
	principalIdentity  = "oidc:"
	principalNamed     = "named:"
	principalReadOnly  = "read:"
)

// Principal is who the caller's session is recorded and compared as. It counts the projects that the
// token lost (RefusedProjects), so that such a token stays who it was and never becomes the token of
// the same person that names none.
func (c Caller) Principal() string {
	if c.Person == "" && c.WorkloadPrincipal != "" {
		return c.WorkloadPrincipal
	}
	return oauthwire.Principal(oauthwire.OnBehalfOf(c.Person, c.Service, c.Consented != nil, c.SignIn), c.ProjectScope, c.NamedProjects(), c.ReadOnly)
}

// NamedProjects answers every project the token names, those among them included that Projects
// leaves out, since Dispatch refused them at the token's trade or when Cipher last asked.
func (c Caller) NamedProjects() []string {
	if c.IssuedProjects != nil {
		return c.IssuedProjects
	}
	return c.Projects
}

// RefusedProjects answers the projects of NamedProjects that Projects leaves out.
func (c Caller) RefusedProjects() []string {
	var refused []string
	for _, project := range c.NamedProjects() {
		if !slices.Contains(c.Projects, project) {
			refused = append(refused, project)
		}
	}
	return refused
}

func IdentityPrincipal(subject string) string {
	if subject == "" {
		return ""
	}
	return principalIdentity + subject
}

// TokenlessPrincipal reports whether principal is one that a request without a broker token gives:
// none, or the identity that it was verified as.
func TokenlessPrincipal(principal string) bool {
	return principal == "" || strings.HasPrefix(principal, principalIdentity)
}

func (c Caller) ActsForPersonOf(principal string) bool {
	if c.Person == "" || c.ProjectScope != ProjectScopePerson || c.Consented != nil || c.ReadOnly || c.ResultsOnly || c.ApproveOnly || c.Delegated {
		return false
	}
	person, named := personOf(principal)
	return named && person == c.Person
}

// PersonBehind answers the person behind principal, a text that Principal answers, whatever
// projects its token names, whichever sign-in it was consented from and whether it only reads; and
// "" for a principal of no person: a service's, a project's workload's, or one of no token.
func PersonBehind(principal string) string {
	principal = strings.TrimPrefix(principal, principalReadOnly)
	if rest, ok := strings.CutPrefix(principal, principalNamed); ok {
		// A project's key holds no colon, so the projects end at the first one.
		_, person, found := strings.Cut(rest, ":")
		if !found {
			return ""
		}
		principal = principalPerson + person
	}
	if person, named := personOf(principal); named {
		return person
	}
	return ""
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
