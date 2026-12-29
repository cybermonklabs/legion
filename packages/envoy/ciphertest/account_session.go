package ciphertest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
)

type AccountSessionRig = accountsessiontest.Rig

func NewMergeBotAccountSessionRig(t testing.TB) *AccountSessionRig {
	return accountsessiontest.NewProcessRig(t, accountsessiontest.WriterAccount)
}
