//go:build !simparts

package sim

import "testing"

// TestSimulation is c-simulation: the model's runs replayed against the harness, and the harness's
// own driver under injected faults, each of its traces checked against the model's properties.
func TestSimulation(t *testing.T) {
	t.Run("quint", testSimulationQuint)
	t.Run("extensions", replayExtensions)
	t.Run("saved", testSimulationSaved)
	t.Run("sweep", testSimulationSweep)
	t.Run("random", testSimulationRandom)
}
