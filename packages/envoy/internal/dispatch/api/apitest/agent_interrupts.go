//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

const InterruptTestPath = "/agents/" + InterruptTestSession + "/interrupts"

const AgentTestPath = "/agents/" + InterruptTestSession

const RewindsTestPath = "/agents/" + InterruptTestSession + "/rewinds"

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

type InterruptSource struct {
	agentstream.Source
	Answer func(send, reply context.Context, session, turn string) (agentstream.Frame, error)
}

func (s InterruptSource) Interrupt(send, reply context.Context, session, turn, _ string) (agentstream.Frame, error) {
	return s.Answer(send, reply, session, turn)
}
