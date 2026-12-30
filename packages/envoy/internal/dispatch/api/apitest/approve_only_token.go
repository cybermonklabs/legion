//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func ApproveOnlyAnswer(jkt string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.Scope = ciphertoken.ScopeApprove
	return answer
}
