//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const OtherInterruptTestSession = "d903e748-7771-45f7-a83f-ed0246c7832a"

const InterruptTestPath = "/agents/" + InterruptTestSession + "/interrupts"

func WithdrawalListener(t *testing.T) *envoytest.Envoy {
	t.Helper()
	return NewQueueingListener(t, map[string]FakeSession{
		InterruptTestSession:      {Title: "stop target", Capabilities: []string{"steer"}},
		OtherInterruptTestSession: {Title: "other session", Capabilities: []string{"steer"}},
	}).Envoy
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
