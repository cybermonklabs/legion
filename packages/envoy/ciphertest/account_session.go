package ciphertest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient/accountsessiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/brokertokens"
)

type AccountSessionRig = accountsessiontest.Rig

func NewMergeBotAccountSessionRig(t testing.TB) *AccountSessionRig {
	return accountsessiontest.NewProcessRig(t, brokertokens.Account)
}
