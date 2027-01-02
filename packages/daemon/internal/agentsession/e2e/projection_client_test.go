package e2e

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type stockCaps struct{ compaction, notices, subagents bool }

type stockClient struct {
	*client
	frames *frameMeter
}

type frameMeter struct {
	r       io.Reader
	mu      sync.Mutex
	current int
	largest int
}

func (m *frameMeter) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range p[:n] {
		if b == '\n' {
			m.largest, m.current = max(m.largest, m.current), 0
		} else {
			m.current++
		}
	}
	return n, err
}

func (m *frameMeter) biggest() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return max(m.largest, m.current)
}

func (r *rig) dialStock(t *testing.T, caps stockCaps) stockClient {
	t.Helper()
	nc, err := net.DialTimeout("tcp", r.gatewayAddr, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	meter := &frameMeter{r: nc}
	c := &client{ctx: r.ctx, nc: nc}
	c.conn = acp.NewClientSideConnection(c, nc, meter)
	c.conn.SetLogger(slog.New(slog.DiscardHandler))
	t.Cleanup(c.close)
	init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if caps.compaction || caps.notices {
		init.ClientCapabilities.Session = &acp.ClientSessionCapabilities{}
	}
	if caps.compaction {
		init.ClientCapabilities.Session.Compaction = &acp.CompactionCapabilities{}
	}
	if caps.notices {
		init.ClientCapabilities.Session.Notices = &acp.NoticeCapabilities{}
	}
	if caps.subagents {
		init.ClientCapabilities.Subagents = &acp.SubagentCapabilities{}
	}
	if _, err := c.conn.Initialize(r.ctx, init); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	auth := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken}
	if err := auth.Meta.Set(legionacp.KeyToken, r.callerTokens["owner"]); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conn.Authenticate(r.ctx, auth); err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	return stockClient{client: c, frames: meter}
}

func (r *rig) stockSession(t *testing.T, c stockClient) uuid.UUID {
	t.Helper()
	resp, err := c.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatalf("session/new: %v", err)
	}
	sid := uuid.MustParse(string(resp.SessionId))
	r.mu.Lock()
	r.sessions = append(r.sessions, sid)
	r.mu.Unlock()
	return sid
}

func (r *rig) stockLoad(t *testing.T, caps stockCaps, sid uuid.UUID) stockClient {
	t.Helper()
	c := r.dialStock(t, caps)
	c.load(t, sid, r.workDir)
	return c
}

func (r *rig) legionInput(t *testing.T, sid uuid.UUID, actor event.Actor, source event.Source, deliveryID, text string) int64 {
	t.Helper()
	ev := auditEvent(t, event.KindInput, event.Input{DeliveryID: deliveryID, Source: source, Items: []event.Item{event.Text(event.RoleUser, text)}})
	seq, _, err := r.log.AppendInput(r.ctx, sid, actor, ev, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatalf("append the %s input: %v", source, err)
	}
	return seq
}

func (r *rig) writeFixture(t *testing.T, sid uuid.UUID, evs ...event.Event) []int64 {
	t.Helper()
	testwait.Eventually(t, "the session's lease to go idle", func() bool { return r.auditHead(sid).LeaseOwner == "" })
	epoch := testwait.Until(t, "the fixture's lease", func() (int64, bool) {
		epoch, err := r.log.Acquire(r.ctx, sid, "projection-fixture")
		return epoch, err == nil
	})
	seqs, err := r.log.Write(r.ctx, sid, epoch, evs...)
	if err != nil {
		t.Fatalf("write the fixture: %v", err)
	}
	if err := r.log.Release(r.ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	return seqs
}

func notificationsOf(c *client, sid uuid.UUID) []acp.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sid == uuid.Nil {
		return slices.Clone(c.updates)
	}
	var out []acp.SessionNotification
	for _, n := range c.updates {
		if string(n.SessionId) == sid.String() {
			out = append(out, n)
		}
	}
	return out
}

func announcedFirst(t *testing.T, c *client, parent, child uuid.UUID) {
	t.Helper()
	announced, named := -1, -1
	for i, n := range notificationsOf(c, uuid.Nil) {
		if u := n.Update.SubagentUpdate; u != nil && string(n.SessionId) == parent.String() && string(u.SessionId) == child.String() {
			if announced < 0 {
				caps, capped := u.Capabilities.Value()
				title, titled := u.Title.Value()
				if !capped || caps.Cancel == nil || !titled || title == "" {
					t.Fatalf("the first subagent_update for %s is %+v, want its title and the cancel capability", child, u)
				}
				announced = i
			}
			continue
		}
		raw, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		if named < 0 && strings.Contains(string(raw), child.String()) {
			named = i
		}
	}
	if announced < 0 || named < 0 || announced > named {
		t.Fatalf("subagent_update for %s at %d, the first other update naming it at %d; want the announcement first", child, announced, named)
	}
}

func sessionMessages(c *client, sid, sender uuid.UUID) []string {
	var ids []acp.MessageId
	texts := map[acp.MessageId]*strings.Builder{}
	for _, n := range notificationsOf(c, sid) {
		if m := n.Update.SessionMessage; m != nil {
			if from, ok := m.SenderSessionId.Value(); ok && string(from) == sender.String() {
				ids = append(ids, m.MessageId)
				if texts[m.MessageId] == nil {
					texts[m.MessageId] = &strings.Builder{}
				}
			}
		}
		if m := n.Update.SessionMessageChunk; m != nil && texts[m.MessageId] != nil && m.Content.Text != nil {
			texts[m.MessageId].WriteString(m.Content.Text.Text)
		}
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, texts[id].String())
	}
	return out
}

func userMessage(c *client, sid uuid.UUID, id string) ([]acp.SessionNotification, string) {
	var chunks []acp.SessionNotification
	var text strings.Builder
	for _, n := range notificationsOf(c, sid) {
		if u := n.Update.UserMessageChunk; u != nil && u.MessageId != nil && string(*u.MessageId) == id && u.Content.Text != nil {
			chunks = append(chunks, n)
			text.WriteString(u.Content.Text.Text)
		}
	}
	return chunks, text.String()
}

func compactionUpdates(ns []acp.SessionNotification) []acp.SessionCompactionUpdate {
	var out []acp.SessionCompactionUpdate
	for _, n := range ns {
		if u := n.Update.CompactionUpdate; u != nil {
			out = append(out, *u)
		}
	}
	return out
}

func compactReply(t *testing.T, c *client, sid uuid.UUID) (seq int64, kind, reason string) {
	t.Helper()
	var reply struct {
		Seq    int64  `json:"seq"`
		Kind   string `json:"kind"`
		Reason string `json:"reason"`
	}
	ns := notificationsOf(c, sid)
	for i := len(ns) - 1; i >= 0; i-- {
		if u := ns[i].Update.AgentMessageChunk; u != nil && u.Content.Text != nil && strings.HasPrefix(u.Content.Text.Text, "{") {
			if err := json.Unmarshal([]byte(u.Content.Text.Text), &reply); err != nil || reply.Kind == "" {
				t.Fatalf("the /compact reply %q is not its outcome (%v)", u.Content.Text.Text, err)
			}
			return reply.Seq, reply.Kind, reply.Reason
		}
	}
	t.Fatal("no /compact reply reached the client")
	return 0, "", ""
}

func slash(t *testing.T, c stockClient, sid uuid.UUID, text string) acp.PromptResponse {
	t.Helper()
	p := c.prompt(sid, text, "")
	select {
	case <-p.done:
	case <-time.After(time.Minute):
		t.Fatalf("%s got no answer", text)
	}
	if p.err != nil {
		t.Fatalf("%s: %v", text, p.err)
	}
	return p.resp
}
