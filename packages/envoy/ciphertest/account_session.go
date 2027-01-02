package ciphertest

import (
	"testing"

	"github.com/sjawhar/envoy/cipherfake/accountsession"
)

type AccountSessionRig = accountsession.Rig

const AccountSessionWriterAccount = accountsession.WriterAccount

func NewProcessAccountSessionRig(t testing.TB, account string) *AccountSessionRig {
	return accountsession.NewProcessRig(t, account)
}
