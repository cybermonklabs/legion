//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (c *SocketClient) AgentFrame(t *testing.T, sub, event string) string {
	t.Helper()
	frame := c.Next(t, "the "+event+" of "+sub)
	agent, ok := frame.(core.LiveAgentFrame)
	if !ok || agent.Sub != sub || agent.Event != event {
		t.Fatalf("frame = %+v, want the %s of %s", frame, event, sub)
	}
	return string(agent.Data)
}

func (c *SocketClient) EndedAs(t *testing.T, sub string) string {
	t.Helper()
	return EndedReasonOf(t, c.Next(t, "the end of "+sub), sub)
}

func (c *SocketClient) SubscribeAgent(t *testing.T, sub, session string) {
	t.Helper()
	c.Send(t, LiveSubscribe(sub, AgentView(session), ""))
}
