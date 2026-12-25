package ciphertest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

type AccountSessionRig = accountsessiontest.Rig

func NewMergeBotAccountSessionRig(t testing.TB) *AccountSessionRig {
	return accountsessiontest.NewProcessRig(t, brokertokens.Account)
}
