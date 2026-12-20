package sim

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
)

// TestSimulation is c-simulation: the model's runs replayed against the harness, and the harness's
// own driver under injected faults, each of its traces checked against the model's properties.
func TestSimulation(t *testing.T) {
	t.Run("quint", func(t *testing.T) {
		db := openDatabase(t, time.Hour)
		replayQuint(t, db, modelreplay.RunOptions{Main: modelMain, Seed: "0x9156", Traces: 200, Samples: 200, Steps: 60})
	})
}
