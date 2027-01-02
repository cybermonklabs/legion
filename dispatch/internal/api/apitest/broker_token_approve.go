//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
)

func SignInApproveAnswer(jkt string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.Scope = model.ScopePerson + " " + cipheroauth.ScopeApprove
	return answer
}
