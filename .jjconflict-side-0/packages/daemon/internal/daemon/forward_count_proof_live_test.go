//go:build e2e

package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func forwardCountProof(t *testing.T, natsURL string) liveProof {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	cfg.PostgresDSN = testdb.Database(t, "legion_forward_count")
	return newLiveProofWithConfig(t, cfg, false, true)
}
