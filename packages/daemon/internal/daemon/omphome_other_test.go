//go:build !linux && e2e

// takeDownOmpHome where the live proofs cannot run. The Linux counterpart waits
// for processes under the proof's home and their descendants before removing it.
// It needs Linux's /proc and pidfds; neither is available here. The live proofs
// also run only on Linux. This file lets the package build for macOS vet.
package daemon

import (
	"os"
	"testing"
)

func takeDownOmpHome(t *testing.T, home string) {
	t.Helper()
	if err := os.RemoveAll(home); err != nil {
		t.Errorf("remove the run's Oh My Pi home %s: %v", home, err)
	}
}
