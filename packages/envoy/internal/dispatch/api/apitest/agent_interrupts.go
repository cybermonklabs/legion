//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

const OtherInterruptTestSession = "d903e748-7771-45f7-a83f-ed0246c7832a"

const InterruptTestPath = "/agents/" + InterruptTestSession + "/interrupts"

func WithdrawalListenerURL(t *testing.T) string {
	t.Helper()
	return NewQueueingListener(t, map[string]FakeSession{
		InterruptTestSession:      {Title: "stop target", Capabilities: []string{"steer"}},
		OtherInterruptTestSession: {Title: "other session", Capabilities: []string{"steer"}},
	}).Url
}

type InterruptSource struct {
	agentstream.Source
	Answer func(send, reply context.Context, session, turn string) (agentstream.Frame, error)
}

func (s InterruptSource) Interrupt(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
	return s.Answer(send, reply, session, turn)
}
