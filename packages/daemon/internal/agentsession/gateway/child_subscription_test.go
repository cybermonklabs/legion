package gateway

import (
	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"testing"
)

func TestDirectChildPromptThenParentAttach(t *testing.T) {
	r := newRig(t)
	c := r.dialStdio()
	init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	init.ClientCapabilities.Subagents = &acp.SubagentCapabilities{}
	c.initializeWith(init)
	parent := c.newSession()
	child, err := r.log.Create(r.ctx, event.SessionActor(parent), sessionlog.SessionSpec{Agent: "default", Parent: &parent})
	if err != nil {
		t.Fatal(err)
	}
	p := c.prompt(child, "direct child prompt", "direct-child-prompt")
	seq := r.waitInput(child, "direct-child-prompt")
	r.startTurn(child, 1, seq)
	r.reply(child, 1, 1, "direct before parent attach")
	c.waitUntil("direct child reply before attach", func() bool { return len(c.texts(child, "agent")) == 1 })
	if _, err := c.conn.ResumeSession(r.ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(parent.String()), Cwd: "/work"}); err != nil {
		t.Fatal(err)
	}
	r.endTurn(child, 1, event.CodeDone, seq)
	p.wait(t)
	for _, n := range c.notifications() {
		u := n.Update.SubagentUpdate
		if n.SessionId != acp.SessionId(parent.String()) || u == nil || u.SessionId != acp.SessionId(child.String()) {
			continue
		}
		if state, ok := u.State.Value(); ok && state.Idle != nil {
			return
		}
	}
	t.Fatal("direct child stream did not publish idle state under its authorized parent after attachment")
}
