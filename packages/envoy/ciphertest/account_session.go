package ciphertest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient/accountsessiontest"
)

type (
	AccountSessionRig    = accountsessiontest.Rig
	AccountSessionTunnel = accountsessiontest.Tunnel
)

const (
	AccountSessionWriterService = accountsessiontest.WriterService
	AccountSessionWriterAccount = accountsessiontest.WriterAccount
)

func NewAccountSessionRig(t testing.TB, account string) *AccountSessionRig {
	return accountsessiontest.NewRig(t, account)
}

func NewProcessAccountSessionRig(t testing.TB, account string) *AccountSessionRig {
	return accountsessiontest.NewProcessRig(t, account)
}
