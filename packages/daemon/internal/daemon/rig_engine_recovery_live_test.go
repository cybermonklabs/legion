//go:build e2e

package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func init() { registerEngineContractCase("recovery", testEngineRecovery) }

func testEngineRecovery(t *testing.T) {
	// Each row must build from the same checkout, but it gets fresh processes and its own evidence.
	evidence := filepath.Dir(os.Getenv(liveDaemonLogEnv))
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"stop-epoch", testEngineStopEpoch},
		{"replay", testEngineReplay},
		{"request-answer", testEngineRequestAnswer},
		{"work-record", testEngineWorkRecord},
		{"finalized", testEngineFinalized},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := filepath.Join(evidence, row.name)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
			row.run(t)
		})
	}
}
