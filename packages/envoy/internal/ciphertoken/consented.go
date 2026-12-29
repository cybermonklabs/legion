package ciphertoken

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func consentedToken(answer Introspection) bool {
	return answer.Person != "" && answer.SignIn != "" && answer.Service == "" && answer.AsOf == "" && consentedScope(answer.Scope)
}

var consentedReadScopes = append(slices.Clip(oauthwire.ConsentableScopes), oauthwire.ScopeSettings)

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
