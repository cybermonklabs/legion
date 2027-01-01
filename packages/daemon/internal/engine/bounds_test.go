package engine_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/engine"
)

func TestEngineConfigurationKeepsItsCollectionsBounded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cfg  engine.Config
		want string
	}{
		{"workers", engine.Config{Workers: engine.Workers + 1}, "Workers"},
		{"queue", engine.Config{QueueBound: engine.QueueBound + 1}, "QueueBound"},
		{"handlers", engine.Config{Messages: make([]engine.MessageHandler, engine.MaxMessageHandlers+1)}, "MaxMessageHandlers"},
	} {
		if _, err := engine.New(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s over its bound: got %v, want refusal naming %s", tc.name, err, tc.want)
		}
	}
}
