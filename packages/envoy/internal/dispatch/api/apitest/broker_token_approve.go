//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SignInApproveAnswer(jkt string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.Scope = model.ScopePerson + " " + ciphertoken.ScopeApprove
	return answer
}
