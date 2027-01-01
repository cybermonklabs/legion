//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SignInApproveAnswer(jkt string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.Scope = model.ScopePerson + " " + cipheroauth.ScopeApprove
	return answer
}
