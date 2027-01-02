package ciphertest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipherfake/accountsession"
)

type (
	AccountSessionRig    = accountsession.Rig
	AccountSessionTunnel = accountsession.Tunnel
)

const (
	AccountSessionWriterService = accountsession.WriterService
	AccountSessionWriterAccount = accountsession.WriterAccount
)

func NewAccountSessionRig(t testing.TB, account string) *AccountSessionRig {
	return accountsession.NewRig(t, account)
}

func NewProcessAccountSessionRig(t testing.TB, account string) *AccountSessionRig {
	return accountsession.NewProcessRig(t, account)
}
