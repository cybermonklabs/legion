//go:build testhooks

package apitest

import (
	"testing"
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
