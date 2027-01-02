//go:build e2e

package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// setQuietTreeBound sets the quiet-tree detector's bound at a build that has the detector
// (config.StalledTreeNotice). Task E c-quiet-tree gate kit (INFRA-9487).
func setQuietTreeBound(t *testing.T, cfg *config.Config, bound time.Duration) {
	t.Helper()
	cfg.StalledTreeNotice = bound
	t.Logf("quiet-tree detector bound %s (config.StalledTreeNotice)", bound)
}
