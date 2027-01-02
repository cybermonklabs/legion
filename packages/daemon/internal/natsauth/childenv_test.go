package natsauth_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestChildrenLoseBothSeedVariables(t *testing.T) {
	got := runtime.WithoutNATSSeeds([]string{natsauth.SeedVariable + "=a", natsauth.DaemonSeedVariable + "=b", "KEEP=c"})
	if len(got) != 1 || got[0] != "KEEP=c" {
		t.Fatalf("WithoutNATSSeeds kept %q, want only KEEP=c", got)
	}
}
