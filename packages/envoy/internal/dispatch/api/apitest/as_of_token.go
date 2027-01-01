//go:build testhooks

package apitest

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

func CutTokenAnswer(t *testing.T, jkt string, cut asof.Cut) ciphertoken.Introspection {
	t.Helper()
	answer := ciphertokentest.NarrowedAnswers(t, jkt, BrokerTestSession, time.Now().Add(time.Hour).Unix())["machine-login-with-a-cut"]
	if answer.AsOf == "" {
		t.Fatal("the golden machine-login-with-a-cut answer names no cut")
	}
	answer.AsOf = cut.String()
	answer.Person = BrokerTestPerson
	return answer
}

const MalformedAsOf = "yesterday"
