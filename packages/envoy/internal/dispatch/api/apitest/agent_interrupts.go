//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

const InterruptTestPath = "/agents/" + InterruptTestSession + "/interrupts"

const (
	SettingsTestPath = "/agents/" + InterruptTestSession + "/settings"
	RewindsTestPath  = "/agents/" + InterruptTestSession + "/rewinds"
)

func SetStopped(t *testing.T, stream *agentstream.Memory, session string, ids ...string) {
	t.Helper()
	if ids == nil {
		ids = []string{}
	}
	body, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": ids})
	if err != nil {
		t.Fatal(err)
	}
	stream.SetInterrupt(session, body)
}
