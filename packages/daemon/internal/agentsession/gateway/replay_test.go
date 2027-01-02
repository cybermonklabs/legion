package gateway

import (
	"fmt"
	"slices"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestALoadAfterSeqShowsTheCheckpointItMissed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	writer := r.dialStdio()
	writer.initialize()
	sid := writer.newSession()
	p := writer.prompt(sid, "question", "d-1")
	in := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, in)
	r.reply(sid, 1, 1, "answer")
	seen := r.endTurn(sid, 1, event.CodeDone, in)
	p.wait(t)
	cp := r.write(sid, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: seen, WindowItems: []event.Item{event.Text(event.RoleUser, "summary of the exchange")},
	}))[0]

	for name, caps := range map[string]*acp.ClientSessionCapabilities{
		"compaction": {Compaction: &acp.CompactionCapabilities{}},
		"plain":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			c := r.dialStdio()
			c.initializeWith(acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber, ClientCapabilities: acp.ClientCapabilities{Session: caps}})
			req := acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}
			if err := req.Meta.Set(legionacp.KeyAfterSeq, seen); err != nil {
				t.Fatal(err)
			}
			if _, err := c.conn.LoadSession(c.ctx, req); err != nil {
				t.Fatal(err)
			}
			var entities []acp.CompactionId
			for _, n := range c.notifications() {
				if u := n.Update.CompactionUpdate; u != nil {
					entities = append(entities, u.CompactionId)
				}
			}
			want := []acp.CompactionId{acp.CompactionId(fmt.Sprintf("ckpt-%d", cp))}
			if caps == nil {
				want = nil
			}
			if !slices.Equal(entities, want) {
				t.Fatalf("a load after seq %d sent the compaction entities %q, want %q", seen, entities, want)
			}
			if got := c.texts(sid, "user"); len(got) != 0 {
				t.Fatalf("a load after seq %d replayed the user text %q, want none: the client saw what the checkpoint covers", seen, got)
			}
		})
	}
}
