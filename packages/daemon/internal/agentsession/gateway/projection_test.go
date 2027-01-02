package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestStockClientProjection(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	plain := r.dialStdio()
	plain.initializePlain()
	sid := plain.newSession()
	rich := r.dialStdio()
	rich.initializeWith(acp.InitializeRequest{
		ProtocolVersion:    acp.ProtocolVersionNumber,
		ClientCapabilities: acp.ClientCapabilities{Session: &acp.ClientSessionCapabilities{Notices: &acp.NoticeCapabilities{}}},
	})
	if _, err := rich.conn.ResumeSession(r.ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"}); err != nil {
		t.Fatal(err)
	}
	in := event.Input{DeliveryID: "projection-1", Source: event.SourceDispatch, Wake: true, Items: []event.Item{{
		Type: event.ItemMessage, Role: event.RoleUser, Content: event.Parts{{Type: "input_text", Text: "from Dispatch"}},
	}}}
	seq, _, err := r.log.AppendInput(r.ctx, sid, event.Service("dispatch"), mustEvent(t, event.KindInput, event.AuthorGateway, in), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	r.startTurn(sid, 1, seq)
	text := strings.Repeat("旅", 52000)
	r.reply(sid, 1, 1, text)
	r.endTurn(sid, 1, event.TurnCode("cost_limit"), seq)
	const warning = "Turn ended: cost_limit"
	plain.waitUntil("the plain warning", func() bool { return strings.Contains(strings.Join(plain.texts(sid, "agent"), ""), warning) })
	rich.waitUntil("the negotiated notice", func() bool {
		for _, n := range rich.notifications() {
			if n.Update.Notice != nil && n.Update.Notice.Title == warning {
				return true
			}
		}
		return false
	})
	if got := strings.Join(plain.texts(sid, "user"), ""); got != "[Dispatch message from service:dispatch]\nfrom Dispatch" {
		t.Fatalf("projected input = %q", got)
	}
	if got := strings.Join(plain.texts(sid, "agent"), ""); got != text+warning {
		t.Fatalf("projected message changed (%d bytes, want %d)", len(got), len(text)+len(warning))
	}
	for _, piece := range plain.texts(sid, "agent") {
		if len(piece) > 64<<10 {
			t.Fatalf("agent chunk has %d bytes, exceeds 64 KiB", len(piece))
		}
	}
	for _, n := range plain.notifications() {
		if n.Update.Notice != nil {
			t.Fatal("plain client received an unadvertised notice")
		}
	}
}

func TestCheckpointProjectionHonorsCapability(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	w := r.dialStdio()
	w.initializePlain()
	sid := w.newSession()
	req := acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"}
	for _, method := range []event.Method{event.MethodOpen, event.MethodSoft} {
		cp := event.Checkpoint{Method: method}
		if method == event.MethodSoft {
			cp.WindowItems = []event.Item{event.Text(event.RoleUser, "summary of the old context")}
		}
		seq := r.write(sid, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, cp))[0]
		for _, advertised := range []bool{false, true} {
			c := r.dialStdio()
			init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
			if advertised {
				init.ClientCapabilities.Session = &acp.ClientSessionCapabilities{Compaction: &acp.CompactionCapabilities{}}
			}
			c.initializeWith(init)
			if _, err := c.conn.LoadSession(r.ctx, req); err != nil {
				t.Fatal(err)
			}
			var updates []*acp.SessionCompactionUpdate
			for _, n := range c.notifications() {
				if u := n.Update.CompactionUpdate; u != nil {
					updates = append(updates, u)
				}
			}
			if !advertised || method == event.MethodOpen {
				if len(updates) != 0 {
					t.Fatalf("unexpected compaction entity on %s checkpoint (capability=%v)", method, advertised)
				}
				continue
			}
			if len(updates) != 1 || updates[0].CompactionId != acp.CompactionId(fmt.Sprintf("ckpt-%d", seq)) || updates[0].Status != acp.CompactionStatusCompleted {
				t.Fatalf("rich load did not get exactly one completed compaction: %+v", updates)
			}
			summary, _ := updates[0].Summary.Value()
			if len(summary) != 1 || summary[0].Text == nil || summary[0].Text.Text != "summary of the old context" {
				t.Fatalf("rich load got the wrong compaction summary: %+v", summary)
			}
		}
	}
}

func TestLongToolOutputUsesBoundedFrames(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initializePlain()
	sid := c.newSession()
	p := c.prompt(sid, "print a long line", "stock-long-tool")
	seq := r.waitInput(sid, "stock-long-tool")
	r.startTurn(sid, 1, seq)
	const call = "long-tool"
	r.write(sid, mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: call, Name: "history", Placement: event.PlacementDriver}))
	r.write(sid, mustEvent(t, event.KindToolStarted, event.AuthorDriver, event.ToolStarted{CallID: call}))
	text := strings.Repeat("<", 1<<20)
	r.write(sid, mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{
		CallID: call, Status: event.StatusOK, Result: event.CallToolResult{Content: []event.Content{{Type: "text", Text: text}}},
	}))
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)
	id := acp.MessageId("tool-output-" + call)
	var got strings.Builder
	complete := false
	for _, n := range c.notifications() {
		frame, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		if len(frame) > 64<<10+2048 {
			t.Fatalf("encoded tool frame has %d bytes, exceeds 64 KiB plus its envelope", len(frame))
		}
		if u := n.Update.AgentMessageChunk; u != nil && u.MessageId != nil && *u.MessageId == id {
			got.WriteString(u.Content.Text.Text)
		}
		if u := n.Update.ToolCallUpdate; u != nil {
			status, _ := u.Status.Value()
			complete = complete || u.ToolCallId == call && status == acp.ToolCallStatusCompleted
		}
	}
	if got.String() != text || !complete {
		t.Fatalf("received %d of %d output bytes and completed=%t", got.Len(), len(text), complete)
	}
}

func TestBudgetNeedsPrice(t *testing.T) {
	r := newRigWith(t, Options{
		StdioActor: event.Service("dispatch"),
		BudgetLimit: func(key string) float64 {
			if key == "tree:test" {
				return 50
			}
			return 0
		},
		Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{
			"fake": {API: agentloop.OpenAIResponses, Models: map[string]agentdef.ModelEntry{
				"priced": {Price: agentloop.Price{Input: 1, Output: 1}},
			}},
		}},
	}, sessionlog.Config{}, nil)
	c := r.dialStdio()
	c.initialize()
	newSession := func(models, key string) error {
		_, err := c.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: "/work", Meta: requestMeta(t, map[string]any{
			legionacp.KeyBudgetKey:       key,
			legionacp.KeyAgentDefinition: legionacp.AgentDefinition{Name: "writer", Body: "---\nmodel: " + models + "\n---\nWrite."},
		})})
		return err
	}
	bad := newSession("[fake/priced, fake/unpriced]", "tree:test")
	if bad == nil {
		t.Fatal("budgeted unpriced fallback was admitted")
	}
	if code, data := errorData(t, bad); code != -32602 || !strings.Contains(data.Detail, "fake/unpriced") {
		t.Fatalf("budgeted unpriced fallback: got code %d, data %+v", code, data)
	}
	if err := newSession("fake/priced", "tree:test"); err != nil {
		t.Fatalf("priced definition: %v", err)
	}
	if err := newSession("fake/unpriced", ""); err != nil {
		t.Fatalf("unbudgeted definition: %v", err)
	}
}

func TestSplitWaitReachesACP(t *testing.T) {
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	in := event.Input{DeliveryID: "wait-projection", Source: event.SourceACP, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, "wait for capacity")}}
	seq, _, err := r.log.AppendInput(r.ctx, sid, event.Person(testOwner),
		mustEvent(t, event.KindInput, event.AuthorGateway, in), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	r.startTurn(sid, 1, seq)
	epoch := r.epochs[sid]
	until := time.Now().Add(2 * time.Second)
	for _, reason := range []string{"pacer", "rate_limited"} {
		if err := r.log.NotifyWait(r.ctx, sid, epoch, sessionlog.WaitNotice{Turn: 1, Until: until, Reason: reason}); err != nil {
			t.Fatal(err)
		}
		c.waitUntil(reason+" wait", func() bool {
			for _, n := range c.notifications() {
				var w legionacp.Wait
				if n.SessionId == acp.SessionId(sid.String()) && n.Meta.Get(legionacp.KeyWait, &w) == nil &&
					w.Turn == 1 && w.Reason == reason && w.Until.Equal(until) {
					return true
				}
			}
			return false
		})
	}
}
