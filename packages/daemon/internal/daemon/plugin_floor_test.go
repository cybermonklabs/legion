package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
)

func floorRig(t *testing.T) *pauseDaemonRig {
	t.Helper()
	return newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
		cfg.WorkerWakesPerMinute = 0
	})
}
