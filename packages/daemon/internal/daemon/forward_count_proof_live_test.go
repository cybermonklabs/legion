//go:build e2e

package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// forwardCountProof is one project's liveProof over the run's shared broker, with a store of that
// project's own. `workflowNATS` made ENVOY_NOTIFICATIONS when the run started, and
// startScratchDispatchOn reconciles it through testnatsstream.Provision before Dispatch starts,
// so this makes no stream of its own.
//
// Each daemon needs a separate store. A shared store lets one daemon see another's claims or
// mark its intake facts applied before the right daemon sees them.
func forwardCountProof(t *testing.T, natsURL string) liveProof {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	cfg.PostgresDSN = testdb.Database(t, "legion_forward_count")
	return newLiveProofWithConfig(t, cfg, false, true)
}
