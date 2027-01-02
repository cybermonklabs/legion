//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SignInApproveAnswer(jkt string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.Scope = model.ScopePerson + " " + cipheroauth.ScopeApprove
	return answer
}
