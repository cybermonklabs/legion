//go:build !linux && e2e

package daemon

import (
	"os"
	"testing"
)

func runOwnedOmpProof(t *testing.T, proof func(string)) {
	t.Helper()
	proof("")
}

func takeDownOmpHome(t *testing.T, home string) {
	t.Helper()
	if err := os.RemoveAll(home); err != nil {
		t.Errorf("remove the run's Oh My Pi home %s: %v", home, err)
	}
}

// The managed rig's separate process sweep is Linux-only.
func stopOmpHomeProcesses(_ *testing.T, _ string) {}
