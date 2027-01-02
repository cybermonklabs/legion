package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func floorRig(t *testing.T) *pauseDaemonRig {
	t.Helper()
	return newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.WorkerWakesPerMinute = 0
	})
}
