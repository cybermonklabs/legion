package gateway

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestDraftFromLostLeaseDoesNotCrossNewEpoch(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	p := c.prompt(sid, "draft", "draft-takeover")
	input := r.waitInput(sid, "draft-takeover")
	r.startTurn(sid, 1, input)
	old := r.driverEpoch(sid)
	const call = "t1s1_call"
	draft := func(text string, epoch int64) {
		r.g.ToolInput(sid, 1, 1, call, "fixture", json.RawMessage(text), epoch)
	}
	draftSeen := func(want string) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, n := range c.updates {
			if string(n.SessionId) != sid.String() || n.Update.ToolCallUpdate == nil {
				continue
			}
			raw, ok := n.Update.ToolCallUpdate.RawInput.Value()
			if ok && bytes.Equal(raw, []byte(want)) {
				if len(n.Meta[legionacp.KeySeq]) != 0 || len(n.Meta[legionacp.KeyDelta]) == 0 {
					t.Fatalf("draft got a committed cursor or no live metadata: %v", n.Meta)
				}
				return true
			}
		}
		return false
	}
	const first = `{"text":"original partial draft"}`
	draft(first, old)
	c.waitUntil("a tool draft before any text", func() bool { return draftSeen(first) })
	if len(c.texts(sid, "agent")) != 0 {
		t.Fatal("the first draft depended on initial text")
	}
	r.g.Delta(sid, 1, 1, false, "old visible prefix", old, true)
	c.waitUntil("the old lease's text prefix", func() bool { return slices.Contains(c.texts(sid, "agent"), "old visible prefix") })
	if err := r.log.Release(r.ctx, sid, old); err != nil {
		t.Fatal(err)
	}
	replacement, err := r.log.Acquire(r.ctx, sid, "replacement")
	if err != nil || replacement <= old {
		t.Fatalf("new lease = %d, old = %d: %v", replacement, old, err)
	}
	r.mu.Lock()
	r.epochs[sid] = replacement
	r.mu.Unlock()

	const current = `{"text":"replacement draft"}`
	draft(current, replacement)
	c.waitUntil("the replacement's tool-only draft", func() bool { return draftSeen(current) })
	const stale = `{"text":"stale draft"}`
	draft(stale, old)
	r.g.Delta(sid, 1, 1, false, "stale text", old, false)
	r.reply(sid, 1, 1, "full replacement reply")
	reply := r.waitEvent(sid, event.KindModelReply, nil)
	r.endTurn(sid, 1, event.CodeDone, input)
	_, end := p.wait(t)
	text := strings.Join(c.texts(sid, "agent"), "|")
	if draftSeen(stale) || strings.Contains(text, "stale text") {
		t.Fatalf("live updates from lost epoch %d reached epoch %d: %s", old, replacement, text)
	}
	if !strings.Contains(text, "full replacement reply") || end.Seq <= reply.Seq || reply.Epoch != replacement {
		t.Fatalf("the old lease hid the committed reply: reply=%+v end=%+v text=%q", reply, end, text)
	}
}
