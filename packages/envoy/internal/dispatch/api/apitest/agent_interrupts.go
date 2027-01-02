//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const OtherInterruptTestSession = "d903e748-7771-45f7-a83f-ed0246c7832a"

const InterruptTestPath = "/agents/" + InterruptTestSession + "/interrupts"

const AgentTestPath = "/agents/" + InterruptTestSession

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

// RefuseKeptWithdrawals makes the database refuse each save of a Stop's withdrawals on its
// Idempotency-Key, while every other write of the key lands.
func RefuseKeptWithdrawals(t *testing.T, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "a key that keeps no withdrawal", `
		create function refuse_kept_withdrawals() returns trigger language plpgsql as 'begin raise exception ''this key keeps nothing''; end';
		create trigger refuse_kept_withdrawals before update of recovery on request_keys for each row
			when (new.recovery ? 'withdrawn' and not coalesce(old.recovery ? 'withdrawn', false)) execute function refuse_kept_withdrawals()`)
}

type InterruptSource struct {
	agentstream.Source
	Answer func(send, reply context.Context, session, turn string) (agentstream.Frame, error)
}

func (s InterruptSource) Interrupt(send, reply context.Context, session, turn, _ string) (agentstream.Frame, error) {
	return s.Answer(send, reply, session, turn)
}
