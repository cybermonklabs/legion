package ciphertoken

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// consentedToken reports whether answer, whose project scope is oauthwire.ProjectScopeConsented,
// is a session's token: it names its person and the sign-in it was traded from (SignIn), no
// service, no cut and no read, and only reader-supported sign-in scopes (consentedScope). An
// answer of that project scope in any other shape is no session's token, since no broker mints
// one. One naming no sign-in is refused rather than read: its principal
// (oauthwire.ConsentedPrincipal, Caller.Principal) would name the person alone, and so would
// every other such answer of that person, which would make two sign-ins one principal.
func consentedToken(answer Introspection) bool {
	return answer.Person != "" && answer.SignIn != "" && answer.Service == "" && answer.AsOf == "" && consentedScope(answer.Scope)
}

// consentedReadScopes includes the next sign-in scopes before the broker's consent flow can grant
// them. A reader release must accept the word before a later writer starts issuing it.
var consentedReadScopes = append(slices.Clip(oauthwire.ConsentableScopes), oauthwire.ScopeIssueCreate, oauthwire.ScopeSettings)

// consentedScope reports whether scope holds only reader-supported sign-in words, with none
// named twice. The empty scope is an approval of none; read and approve are not sign-in scopes.
// The bitset avoids building a slice on every verification, including a cached introspection.
func consentedScope(scope string) bool {
	var seen uint64
	for word := range strings.FieldsSeq(scope) {
		at := slices.Index(consentedReadScopes, word)
		if at < 0 || at >= 64 || seen&(1<<at) != 0 {
			return false
		}
		seen |= 1 << at
	}
	return true
}
