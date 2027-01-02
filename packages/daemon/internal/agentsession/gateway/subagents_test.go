package gateway

import (
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestSubagentsStayWithTheirAuthorizedParent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const otherOwner = "other@example.com"
	owner := event.Person(testOwner)
	create := func(who event.Actor, parent *uuid.UUID) uuid.UUID {
		t.Helper()
		sid, err := r.log.Create(r.ctx, who, sessionlog.SessionSpec{Agent: "default", Parent: parent})
		if err != nil {
			t.Fatal(err)
		}
		return sid
	}
	parent := create(owner, nil)
	otherParent := create(owner, nil)
	foreignParent := create(event.Person(otherOwner), nil)
	otherChild := create(event.SessionActor(otherParent), &otherParent)
	foreignChild := create(event.SessionActor(foreignParent), &foreignParent)

	addr := r.listen([]access.Caller{
		{Actor: owner, Token: []byte("parent-owner-token")},
		{Actor: event.Person(otherOwner), Token: []byte("foreign-owner-token")},
	})
	connect := func(token string, rich bool) *client {
		t.Helper()
		c := r.dial(addr)
		c.token = token
		req := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
		if rich {
			req.ClientCapabilities.Subagents = &acp.SubagentCapabilities{}
		}
		c.initializeWith(req)
		return c
	}
	rich := connect("parent-owner-token", true)
	other := connect("parent-owner-token", true)
	plain := connect("parent-owner-token", false)
	foreign := connect("foreign-owner-token", true)
	load := func(c *client, sid uuid.UUID) error {
		_, err := c.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"})
		return err
	}
	for _, c := range []*client{rich, plain} {
		if err := load(c, parent); err != nil {
			t.Fatal(err)
		}
	}
	if err := load(foreign, parent); err == nil {
		t.Fatal("foreign actor loaded the parent")
	}
	if err := load(foreign, foreignParent); err != nil {
		t.Fatal(err)
	}
	if err := load(other, otherParent); err != nil {
		t.Fatal(err)
	}
	r.reply(otherChild, 1, 1, "a child of a different parent under the same owner")
	r.reply(foreignChild, 1, 1, "a child of a different owner")
	other.waitUntil("the other parent's own child", func() bool { return len(other.texts(otherChild, "agent")) > 0 })
	foreign.waitUntil("the foreign parent's own child", func() bool { return len(foreign.texts(foreignChild, "agent")) > 0 })

	const call = "t1s1_task"
	p := rich.prompt(parent, "start the task", "rich-parent")
	input := r.waitInput(parent, "rich-parent")
	r.startTurn(parent, 1, input)
	r.write(parent, mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: call, Name: "task", Placement: event.PlacementDriver}))
	r.write(parent, mustEvent(t, event.KindToolStarted, event.AuthorDriver, event.ToolStarted{CallID: call}))
	child, err := r.log.CreateTaskChild(r.ctx, sessionlog.SessionSpec{Agent: "default", Parent: &parent, Key: call}, r.epochs[parent], "a child task")
	if err != nil {
		t.Fatal(err)
	}
	appendInput := func(sid uuid.UUID, who event.Actor, in event.Input) int64 {
		t.Helper()
		seq, _, err := r.log.AppendInput(r.ctx, sid, who, mustEvent(t, event.KindInput, event.AuthorDriver, in), sessionlog.AppendOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	childInput := r.waitInput(child, "task:"+child.String())
	r.startTurn(child, 1, childInput)
	r.reply(child, 1, 1, "a child reply before attachment")
	r.write(parent, mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: call, Status: event.StatusOK}))
	rich.waitUntil("the child reply", func() bool { return len(rich.texts(child, "agent")) > 0 })
	r.reply(child, 1, 2, "a live child reply")
	r.endTurn(child, 1, event.CodeDone, childInput)
	r.write(child, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
	end := appendInput(parent, event.SessionActor(child), event.Input{DeliveryID: event.ChildEndDeliveryID(child), Source: event.SourceChildEnd, Wake: true, Items: []event.Item{event.Text(event.RoleUser, "child done")}})
	// A legacy row can still name a different parent's child. Exercise projection
	// directly now that the transactional admission path refuses such rows.
	r.g.mu.Lock()
	var attached []*stream
	for s := range r.g.streams[parent] {
		attached = append(attached, s)
	}
	r.g.mu.Unlock()
	legacy := event.Event{Actor: event.SessionActor(otherChild)}
	for _, s := range attached {
		if _, err := s.c.inputProjection(r.ctx, parent, owner, legacy, event.Input{Source: event.SourceChildEnd}); err != nil {
			t.Fatal(err)
		}
	}
	r.reply(parent, 1, 2, "parent after the child")
	r.endTurn(parent, 1, event.CodeDone, input, end)
	p.wait(t)
	plain.waitUntil("the plain child summary", func() bool { return strings.Contains(strings.Join(plain.texts(parent, "user"), ""), "child done") })
	rich.waitUntil("the live child reply and result", func() bool {
		for _, n := range rich.notifications() {
			u := n.Update.SubagentUpdate
			if u == nil || u.SessionId != acp.SessionId(child.String()) {
				continue
			}
			if st, ok := u.State.Value(); ok && st.Idle != nil {
				return len(rich.texts(child, "agent")) == 2 && len(rich.texts(parent, "agent")) > 0
			}
		}
		return false
	})

	seen, running, idle, result := false, false, false, false
	for _, n := range rich.notifications() {
		if n.SessionId == acp.SessionId(otherChild.String()) || n.SessionId == acp.SessionId(foreignChild.String()) {
			t.Fatal("leaked a child stream of a different parent")
		}
		if u := n.Update.SubagentUpdate; u != nil {
			if n.SessionId != acp.SessionId(parent.String()) || u.SessionId != acp.SessionId(child.String()) {
				t.Fatal("announced a child of a different parent")
			}
			seen = true
			if state, ok := u.State.Value(); ok {
				running = running || state.Running != nil
				idle = idle || state.Idle != nil && state.Idle.EndTurn != nil
			}
		}
		if n.SessionId == acp.SessionId(child.String()) && !seen {
			t.Fatal("child update preceded its parent announcement")
		}
		if u := n.Update.SessionMessage; u != nil {
			if sender, ok := u.SenderSessionId.Value(); ok && sender == acp.SessionId(child.String()) {
				if !seen {
					t.Fatal("child result preceded its parent announcement")
				}
				result = true
			}
		}
	}
	if !seen || !running || !idle || !result {
		t.Fatalf("missing child announcement, activity or result: announced=%t running=%t idle=%t result=%t", seen, running, idle, result)
	}
	for _, c := range []*client{plain, foreign} {
		for _, n := range c.notifications() {
			if n.SessionId == acp.SessionId(child.String()) || n.Update.SubagentUpdate != nil && n.Update.SubagentUpdate.SessionId == acp.SessionId(child.String()) {
				t.Fatal("leaked child updates to a plain or unauthorized connection")
			}
		}
	}
	if err := load(rich, child); err == nil {
		t.Fatal("direct load of a subagent succeeded")
	}
}
