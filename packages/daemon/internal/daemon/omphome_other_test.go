//go:build !linux && e2e

package daemon

import (
	"os"
	"testing"
)

func runOwnedOmpProof(t *testing.T, _ func(*testing.T) []string, proof func(string)) {
	t.Helper()
	proof("")
}

func takeDownOmpHome(t *testing.T, home string) {
	t.Helper()
	if err := os.RemoveAll(home); err != nil {
		t.Errorf("remove the run's Oh My Pi home %s: %v", home, err)
	}
}
