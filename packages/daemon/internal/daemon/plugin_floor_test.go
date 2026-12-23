package daemon

// A task that needs a newer plugin than a session runs carries its floor
// (record.SuperviseRequest.MinPluginContract) from the outbox row to the claim. These tests boot the
// whole daemon over the pause rig (pause_rig_test.go): real supervision, outbox and API over a real
// Postgres, with the runtime faked.

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// floorRig is a pause rig whose Kubernetes daemon can install its plugin pair into a launch.
func floorRig(t *testing.T) *pauseDaemonRig {
	t.Helper()
	return newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
		cfg.WorkerWakesPerMinute = 0
	})
}
