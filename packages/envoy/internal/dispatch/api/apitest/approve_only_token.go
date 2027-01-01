//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

func ApproveOnlyAnswer(jkt string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.Scope = ciphertoken.ScopeApprove
	return answer
}
