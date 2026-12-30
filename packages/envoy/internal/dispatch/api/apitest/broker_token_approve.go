//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SignInApproveAnswer(jkt string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.Scope = model.ScopePerson + " " + ciphertoken.ScopeApprove
	return answer
}
