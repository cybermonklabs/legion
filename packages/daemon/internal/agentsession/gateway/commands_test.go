package gateway

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *rig) serveRelay() net.Addr {
	r.t.Helper()
	return r.listen([]access.Caller{
		{Actor: event.Service("relay"), Token: []byte("relay-token"), Grant: dispatchGrant},
		{Actor: event.Service("forger"), Token: []byte("forger-token")},
		{Actor: event.Service("narrow"), Token: []byte("narrow-token"), Grant: access.Grant{Endpoint: access.EndpointListener, Actors: []string{"session:*"}}},
	})
}

func forgedSlashCommands(t *testing.T, r *rig, addr net.Addr, sid uuid.UUID) {
	t.Helper()
	before := r.count(sid, event.KindCompactRequested)
	for _, tc := range []struct {
		token, caller, target, why string
	}{
		{"forger-token", "service:forger", "person:carol@example.com", "it holds no acts_for grant on the listener endpoint"},
		{"forger-token", "service:forger", "person:alice@example.com", "it holds no acts_for grant on the listener endpoint"},
		{"narrow-token", "service:narrow", "person:carol@example.com", "its acts_for grant on the listener endpoint covers only session:*"},
	} {
		c := r.connectPlain(addr, tc.token)
		meta := requestMeta(t, map[string]any{legionacp.KeyActingFor: tc.target})
		want := tc.caller + " may not set " + legionacp.KeyActingFor + " to " + tc.target + ": " + tc.why
		for _, command := range []string{"/compact", "/state", "/history 1 10"} {
			_, err := c.command(sid, command, meta)
			if code, data := errorData(t, err); code != -32600 || data.Code != legionacp.ErrForbidden || data.Detail != want {
				t.Fatalf("%s's %s as %s answered %d %+v, want forbidden with %q", tc.caller, command, tc.target, code, data, want)
			}
		}
		if got := c.notifications(); len(got) != 0 {
			t.Fatalf("%s acting for %s got %d session updates", tc.caller, tc.target, len(got))
		}
	}
	if n := r.count(sid, event.KindCompactRequested); n != before {
		t.Fatalf("forged /compact requests committed %d compaction requests", n-before)
	}
}

func (r *rig) connectPlain(addr net.Addr, token string) *client {
	r.t.Helper()
	c := r.dial(addr)
	c.token = token
	c.initializePlain()
	return c
}

func (c *client) command(sid uuid.UUID, text string, meta acp.Meta) (acp.PromptResponse, error) {
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	return c.conn.Prompt(ctx, acp.PromptRequest{SessionId: acp.SessionId(sid.String()), Prompt: []acp.ContentBlock{acp.TextBlock(text)}, Meta: meta})
}

func (c *client) startCommand(sid uuid.UUID, text string, meta acp.Meta) *prompt {
	p := &prompt{done: make(chan struct{})}
	go func() {
		defer close(p.done)
		p.resp, p.err = c.command(sid, text, meta)
	}()
	return p
}

func (p *prompt) endTurn(t *testing.T, what string) {
	t.Helper()
	testwait.Eventually(t, what+" to answer", p.answered)
	if p.err != nil || p.resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("%s answered %v (%v), want end_turn", what, p.resp.StopReason, p.err)
	}
}

func (r *rig) count(sid uuid.UUID, kind event.Kind) int {
	r.t.Helper()
	evs, err := r.log.Range(r.ctx, sid, 1, 1<<40)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

func (r *rig) streamsOf(sid uuid.UUID) int {
	r.g.mu.Lock()
	defer r.g.mu.Unlock()
	return len(r.g.streams[sid])
}

func (c *client) agentText(sid uuid.UUID) string { return strings.Join(c.texts(sid, "agent"), "") }

func (r *rig) turn(sid uuid.UUID, owner *client, turn int, text string) {
	r.t.Helper()
	p := owner.prompt(sid, "turn "+text, "turn-"+text)
	seq := r.waitInput(sid, "turn-"+text)
	r.startTurn(sid, turn, seq)
	r.reply(sid, turn, 1, text)
	r.endTurn(sid, turn, event.CodeDone, seq)
	p.wait(r.t)
}

func TestSlashCommandsReadBeforeTheyStream(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", StdioActor: event.Person("alice@example.com")}, sessionlog.Config{Operators: []string{"carol@example.com"}}, nil)
	owner := r.dialStdio()
	owner.initializePlain()
	root := owner.newSession()
	child, err := r.log.Create(r.ctx, event.Person("alice@example.com"), sessionlog.SessionSpec{Parent: &root, Key: "commands-child"})
	if err != nil {
		t.Fatal(err)
	}
	relays := r.serveRelay()
	relay := r.connectPlain(relays, "relay-token")
	forgedSlashCommands(t, r, relays, root)
	asRoot := requestMeta(t, map[string]any{legionacp.KeyActingFor: "session:" + root.String()})
	for _, target := range []struct {
		relation string
		sid      uuid.UUID
	}{{"self", root}, {"ancestor", child}} {
		for _, command := range []string{"/compact", "/state", "/history 1 10"} {
			_, err := relay.command(target.sid, command, asRoot)
			requireRefusal(t, err, -32600, "forbidden", target.sid.String())
		}
		if n := r.count(target.sid, event.KindCompactRequested); n != 0 {
			t.Fatalf("the %s's refused /compact committed %d compaction requests", target.relation, n)
		}
		if n := r.streamsOf(target.sid); n > 1 {
			t.Fatalf("the %s's refused commands left %d streams of session %s, want only the owner's", target.relation, n, target.sid)
		}
	}
	r.turn(root, owner, 1, "seen by the owner")
	if text := owner.agentText(root); !strings.Contains(text, "seen by the owner") {
		t.Fatalf("the owner's transcript is %q", text)
	}
	if got := relay.notifications(); len(got) != 0 {
		t.Fatalf("a relay refused Read got %d session updates: %+v", len(got), got)
	}

	for _, command := range []string{"/state", "/history 1 10"} {
		p := owner.startCommand(root, command, nil)
		p.endTurn(t, "the owner's "+command)
	}
	if text := owner.agentText(root); !strings.Contains(text, `"sessionId": "`+root.String()+`"`) || !strings.Contains(text, `"events": [`) {
		t.Fatalf("the owner's /state and /history showed %q", text)
	}
	compacted := owner.startCommand(root, "/compact soft", nil)
	request := r.waitEvent(root, event.KindCompactRequested, nil)
	if request.Actor.String() != "person:alice@example.com" || request.Actor.Via != "" {
		t.Fatalf("the owner's /compact was committed by %s via %q", request.Actor, request.Actor.Via)
	}
	checkpoint := r.write(root, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: request.Seq - 1, WindowItems: []event.Item{event.Text(event.RoleUser, "summary")},
	}))[0]
	compacted.endTurn(t, "the owner's /compact")
	var outcome compactOutcome
	if err := json.Unmarshal([]byte(owner.texts(root, "agent")[len(owner.texts(root, "agent"))-1]), &outcome); err != nil ||
		outcome != (compactOutcome{Seq: checkpoint, Kind: string(event.KindCheckpoint), Method: string(event.MethodSoft)}) {
		t.Fatalf("the owner's /compact answered %+v (%v), want the checkpoint at seq %d", outcome, err, checkpoint)
	}

	asCarol := requestMeta(t, map[string]any{legionacp.KeyActingFor: "person:carol@example.com"})
	operator := relay.startCommand(root, "/compact", asCarol)
	relayed := r.waitEvent(root, event.KindCompactRequested, func(ev event.Event) bool { return ev.Seq > request.Seq })
	if relayed.Actor.String() != "person:carol@example.com" || relayed.Actor.Via != "relay" {
		t.Fatalf("the operator's /compact was committed by %s via %q, want Carol via relay", relayed.Actor, relayed.Actor.Via)
	}
	failed := r.write(root, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{
		Order: []event.Method{event.MethodSoft}, Attempts: []event.Attempt{{Method: event.MethodSoft, Reason: "no summary"}}, Reason: "no method of the order produced a checkpoint",
	}))[0]
	operator.endTurn(t, "the operator's /compact")
	if text := relay.agentText(root); !strings.Contains(text, `"seq": `) || !strings.Contains(text, `"reason": "soft: no summary"`) {
		t.Fatalf("the operator's /compact showed %q, want the failure at seq %d", text, failed)
	}
	for _, command := range []string{"/state", "/history 1 10"} {
		if resp, err := relay.command(root, command, asCarol); err != nil || resp.StopReason != acp.StopReasonEndTurn {
			t.Fatalf("the operator's %s answered %v (%v)", command, resp.StopReason, err)
		}
	}
	r.turn(root, owner, 2, "seen by the operator")
	relay.waitUntil("the operator's transcript", func() bool { return strings.Contains(relay.agentText(root), "seen by the operator") })
}

func TestCompactAnswersASetAsideSession(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", StdioActor: event.Person(testOwner)}, sessionlog.Config{}, nil)
	c := r.dialStdio()
	c.initializePlain()
	sid := c.newSession()
	p := c.startCommand(sid, "/compact", nil)
	request := r.waitEvent(sid, event.KindCompactRequested, nil)
	const why = "a driver failed this compaction three times"
	for i := range 3 {
		epoch, err := r.log.Acquire(r.ctx, sid, "driver")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.log.RecordSessionFault(r.ctx, sid, epoch, request.Seq, request.Seq, false, why); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := r.log.Release(r.ctx, sid, epoch); err != nil {
				t.Fatal(err)
			}
		}
	}
	testwait.Eventually(t, "the pending /compact to answer", p.answered)
	if _, data := errorData(t, p.err); data.Code != legionacp.ErrSessionQuarantined || data.Detail != why {
		t.Fatalf("the pending /compact answered %+v, want %s with %q", data, legionacp.ErrSessionQuarantined, why)
	}
	_, err := c.command(sid, "/compact", nil)
	if _, data := errorData(t, err); data.Code != legionacp.ErrSessionQuarantined {
		t.Fatalf("a /compact of a set-aside session answered %+v, want %s", data, legionacp.ErrSessionQuarantined)
	}
	if n := r.count(sid, event.KindCompactRequested); n != 1 {
		t.Fatalf("the log holds %d compaction requests, want only the first", n)
	}
}

func TestTheOpenCheckpointEndsNoCompaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind event.Kind
		body string
		want bool
	}{
		{event.KindCheckpoint, `{"method":"open","covers_to_seq":0}`, false},
		{event.KindCheckpoint, `{"method":"soft","covers_to_seq":3}`, true},
		{event.KindCompactionFailed, `{"order":[],"attempts":[],"reason":"nothing_to_compact"}`, true},
		{event.KindSessionEnded, `{"code":"closed"}`, true},
		{event.KindTurnEnded, `{"code":"done","turn":1}`, false},
	} {
		if got := compactionOutcome(event.Event{Kind: tc.kind, Body: []byte(tc.body)}); got != tc.want {
			t.Errorf("%s %s ends a compaction: %v, want %v", tc.kind, tc.body, got, tc.want)
		}
	}
}
