package ciphertoken_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func TestTheLegionDaemonSessionPrefixIsCiphers(t *testing.T) {
	if got, want := contracts.LegionDaemonSessionPrefix, ciphertoken.LegionDaemonSessionPrefix; got != want {
		t.Fatalf("Dispatch's daemon session prefix = %q, want the broker's %q", got, want)
	}
}
