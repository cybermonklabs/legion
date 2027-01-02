package gateway

import (
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// session/list and session/resume read and open what the connection's own caller may read. A
// service that may relay a person's request elsewhere names no other identity here, because
// these two methods need no session id and would hand it sessions it never saw.
func TestListAndResumeTakeNoRelayedActor(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", Executor: "local"}, sessionlog.Config{}, nil)
	addr := r.serveActors()
	alice := r.connectActor(addr, "alice-token")
	dispatch := r.connectActor(addr, "dispatch-token")
	sid := alice.newSession()

	relayed := requestMeta(t, map[string]any{legionacp.KeyActingFor: aliceActor})
	_, err := dispatch.conn.ListSessions(dispatch.ctx, acp.ListSessionsRequest{Meta: relayed})
	if code, data := errorData(t, err); code != -32602 || !strings.Contains(data.Detail, legionacp.KeyActingFor) {
		t.Fatalf("session/list acting for Alice answered %d %q, want -32602 naming %s", code, data.Detail, legionacp.KeyActingFor)
	}
	_, err = dispatch.conn.ResumeSession(dispatch.ctx, acp.ResumeSessionRequest{
		SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}, Meta: relayed,
	})
	if code, data := errorData(t, err); code != -32602 || !strings.Contains(data.Detail, legionacp.KeyActingFor) {
		t.Fatalf("session/resume acting for Alice answered %d %q, want -32602 naming %s", code, data.Detail, legionacp.KeyActingFor)
	}

	own, err := dispatch.conn.ListSessions(dispatch.ctx, acp.ListSessionsRequest{})
	if err != nil || len(own.Sessions) != 0 {
		t.Fatalf("the service's own session/list answered %+v, %v; want no session of Alice's", own.Sessions, err)
	}
	_, err = dispatch.conn.ResumeSession(dispatch.ctx, acp.ResumeSessionRequest{
		SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{},
	})
	requireRefusal(t, err, -32600, "forbidden", sid.String())
	hers, err := alice.conn.ListSessions(alice.ctx, acp.ListSessionsRequest{})
	if err != nil || len(hers.Sessions) != 1 || string(hers.Sessions[0].SessionId) != sid.String() {
		t.Fatalf("Alice's session/list answered %+v, %v; want her own session %s", hers.Sessions, err, sid)
	}
}

// A resumed session replays nothing and streams what is committed after the answer. A child is
// no session a client opens, and a listing names neither the child nor a session with no
// workspace.
func TestResumeStreamsAfterItsAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first := r.dialTCP()
	first.initialize()
	sid := first.newSession()
	p := first.prompt(sid, "the first prompt", "opening")
	seq := r.waitInput(sid, "opening")
	r.startTurn(sid, 1, seq)
	r.reply(sid, 1, 1, "before the resume")
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)

	second := r.dialTCP()
	caps := second.initialize().AgentCapabilities.SessionCapabilities
	if caps.List == nil || caps.Resume == nil {
		t.Fatalf("initialize advertised session capabilities %+v, want list and resume", caps)
	}
	if _, err := second.conn.ResumeSession(second.ctx, acp.ResumeSessionRequest{
		SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{},
	}); err != nil {
		t.Fatalf("session/resume: %v", err)
	}
	if texts := second.texts(sid, "agent"); len(texts) != 0 {
		t.Fatalf("session/resume replayed %v, want nothing", texts)
	}
	p = first.prompt(sid, "the second prompt", "after-resume")
	next := r.waitInput(sid, "after-resume")
	r.startTurn(sid, 2, next)
	r.reply(sid, 2, 1, "after the resume")
	r.endTurn(sid, 2, event.CodeDone, next)
	p.wait(t)
	second.waitUntil("the text committed after its resume", func() bool {
		return slicesContains(second.texts(sid, "agent"), "after the resume")
	})
	if texts := second.texts(sid, "agent"); slicesContains(texts, "before the resume") {
		t.Fatalf("the resumed connection got %v, want nothing committed before the head it resumed at", texts)
	}

	child, err := r.log.Create(r.ctx, event.SessionActor(sid), sessionlog.SessionSpec{
		Parent: &sid, Root: sid, Key: "child", Agent: "default", Depth: 1,
		Workspace: &event.WorkspaceRef{ExecutorID: "local", Dir: "/work"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = second.conn.ResumeSession(second.ctx, acp.ResumeSessionRequest{
		SessionId: acp.SessionId(child.String()), Cwd: "/work", McpServers: []acp.McpServer{},
	})
	if code, data := errorData(t, err); code != -32602 || !strings.Contains(data.Detail, sid.String()) {
		t.Fatalf("session/resume of the child %s answered %d %q, want -32602 naming its parent", child, code, data.Detail)
	}
	listed, err := second.conn.ListSessions(second.ctx, acp.ListSessionsRequest{Cwd: acp.Ptr("/work")})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Sessions) != 1 || string(listed.Sessions[0].SessionId) != sid.String() {
		t.Fatalf("session/list answered %+v, want the root %s alone, never the child %s", listed.Sessions, sid, child)
	}
	entry := listed.Sessions[0]
	var agent, state string
	if err := entry.Meta.Get(legionacp.KeyAgent, &agent); err != nil {
		t.Fatal(err)
	}
	if err := entry.Meta.Get(legionacp.KeyState, &state); err != nil {
		t.Fatal(err)
	}
	if agent != "default" || state != string(sessionlog.StateOpen) || entry.Title == nil || *entry.Title != "the first prompt" {
		t.Fatalf("the entry names agent %q, state %q, title %v; want default, open and the first prompt", agent, state, entry.Title)
	}
	if _, err := second.conn.ListSessions(second.ctx, acp.ListSessionsRequest{Cursor: acp.Ptr("not-a-cursor")}); err == nil {
		t.Fatal("session/list took a cursor this harness never gave")
	}
}

func TestAStockResumeListsTheCommands(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	owner := r.dialTCP()
	owner.initializePlain()
	sid := owner.newSession()
	stock := r.dialTCP()
	stock.initializePlain()
	if _, err := stock.conn.ResumeSession(stock.ctx, acp.ResumeSessionRequest{
		SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{},
	}); err != nil {
		t.Fatalf("session/resume: %v", err)
	}
	stock.waitUntil("available_commands_update after session/resume", func() bool {
		for _, n := range stock.notifications() {
			if u := n.Update.AvailableCommandsUpdate; u != nil && string(n.SessionId) == sid.String() && len(u.AvailableCommands) == 3 {
				return true
			}
		}
		return false
	})
}

func slicesContains(texts []string, want string) bool {
	for _, text := range texts {
		if strings.Contains(text, want) {
			return true
		}
	}
	return false
}

func TestNewSessionRefusesACwdTheExecutorDoesNotHold(t *testing.T) {
	t.Parallel()
	missing := "/work/missing"
	r := newRigWith(t, Options{
		Agent: "default", Executor: "local", StdioActor: event.Person(testOwner),
		DirectoryExists: func(dir string) (bool, error) { return dir != missing, nil },
	}, sessionlog.Config{}, nil)
	c := r.dialStdio()
	c.initialize()
	_, err := c.conn.NewSession(c.ctx, acp.NewSessionRequest{Cwd: missing, McpServers: []acp.McpServer{}})
	if code, data := errorData(t, err); code != -32602 || !strings.Contains(data.Detail, missing) {
		t.Fatalf("a session/new whose cwd is no directory answered %d %q, want -32602 naming %s", code, data.Detail, missing)
	}
	if sid := c.newSession(); sid == uuid.Nil {
		t.Fatal("a session/new whose cwd exists created no session")
	}
}
