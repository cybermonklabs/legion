package ciphertokentest

import (
	"crypto/ecdsa"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	internal "github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
)

type (
	StubBroker = internal.StubBroker
	Caller     = internal.Caller
)

func NewStubBroker(t testing.TB) *StubBroker { return internal.NewStubBroker(t) }

func NewCaller(t testing.TB) *Caller { return internal.NewCaller(t) }

func NewCallerWith(t testing.TB, key *ecdsa.PrivateKey) *Caller {
	return internal.NewCallerWith(t, key)
}

func NarrowedAnswers(t testing.TB, jkt, session string, exp int64) map[string]ciphertoken.Introspection {
	return internal.NarrowedAnswers(t, jkt, session, exp)
}
