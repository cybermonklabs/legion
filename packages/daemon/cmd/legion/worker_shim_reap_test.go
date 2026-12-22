package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The shim's configuration as `legion worker-shim` builds it from its flags carries what
// internal/shim's call-graph walk takes as given (TestEveryChildTheShimWaitsForStartsThroughItsGuard):
// --reap-orphans sets Config.ReapOrphans, which the controller pod's single-role launcher passes
// (internal/launcher's reapingShim). Without the flag it is not set.
func TestTheWorkerShimReapsOrphansOnlyWhenTold(t *testing.T) {
	t.Parallel()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("boot-token-for-the-pane"), 0o600); err != nil {
		t.Fatal(err)
	}
	given := workerShimFlags{connect: "unix:///run/legion/stream", bootTokenFile: token}
	set := map[string]bool{"connect": true, "boot-token-file": true}

	cfg, err := workerShimConfig(set, given, []string{"omp"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReapOrphans {
		t.Error("without --reap-orphans the shim reaps orphans, want it not to")
	}

	given.reapOrphans = true
	set[shimwire.ReapOrphansFlag] = true
	if cfg, err = workerShimConfig(set, given, []string{"omp"}); err != nil {
		t.Fatal(err)
	}
	if !cfg.ReapOrphans {
		t.Error("--reap-orphans does not set Config.ReapOrphans")
	}
}
