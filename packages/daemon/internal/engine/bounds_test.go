package engine_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
)

// Configuration cannot make the engine's worker, queue, handler or owner maps exceed their
// declared limits. The error names the bound that was exceeded.
func TestEngineConfigurationKeepsItsCollectionsBounded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cfg  engine.Config
		want string
	}{
		{"workers", engine.Config{Workers: engine.Workers + 1}, "Workers"},
		{"queue", engine.Config{QueueBound: engine.QueueBound + 1}, "QueueBound"},
		{"handlers", engine.Config{Messages: make([]engine.MessageHandler, engine.PumpBatch+1)}, "PumpBatch"},
	} {
		if _, err := engine.New(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s over its bound: got %v, want refusal naming %s", tc.name, err, tc.want)
		}
	}
	if _, err := engine.NewOwners(make([]engine.Kind, engine.QueueBound+1), nil); err == nil || !strings.Contains(err.Error(), "QueueBound") {
		t.Errorf("vocabulary over its bound: got %v, want refusal naming QueueBound", err)
	}
	if _, err := engine.NewOwners(nil, make([]engine.Owned, engine.QueueBound+1)); err == nil || !strings.Contains(err.Error(), "QueueBound") {
		t.Errorf("owner rows over their bound: got %v, want refusal naming QueueBound", err)
	}
}
