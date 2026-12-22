package ciphertest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/accountsession/accountsessiontest"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

// AccountSessionRig lets tests in other modules use the broker's process fixture.
type AccountSessionRig = accountsessiontest.Rig

func NewMergeBotAccountSessionRig(t testing.TB) *AccountSessionRig {
	return accountsessiontest.NewProcessRig(t, brokertokens.Account)
}
