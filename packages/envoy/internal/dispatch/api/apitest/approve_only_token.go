//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
)

func ApproveOnlyAnswer(jkt string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.Scope = cipheroauth.ScopeApprove
	return answer
}
