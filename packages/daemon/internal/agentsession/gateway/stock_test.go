package gateway

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestStockClientSessions(t *testing.T) {
	t.Parallel()
	const operator = "operator@example.com"
	cwd := t.TempDir()
	r := newRigWith(t, Options{Agent: "default", Executor: "local", LocalWorkdir: cwd, StdioActor: event.Person(testOwner)}, sessionlog.Config{Operators: []string{operator}}, nil)
	c := r.dialStdio()
	caps := c.initializePlain().AgentCapabilities.SessionCapabilities
	if caps.List == nil || caps.Resume == nil {
		t.Fatalf("stock sessions are not advertised: %+v", caps)
	}
	create := func(owner event.Actor, spec sessionlog.SessionSpec) uuid.UUID {
		t.Helper()
		sid, err := r.log.Create(r.ctx, owner, spec)
		if err != nil {
			t.Fatal(err)
		}
		return sid
	}
	other := create(event.Person("other@example.com"), sessionlog.SessionSpec{Agent: "default", Workspace: &event.WorkspaceRef{ExecutorID: "local", Dir: t.TempDir()}})
	owner := event.Person(testOwner)
	create(owner, sessionlog.SessionSpec{Agent: "default"})
	first, err := c.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	sid := uuid.MustParse(string(first.SessionId))
	child := create(event.SessionActor(sid), sessionlog.SessionSpec{Agent: "default", Parent: &sid, Workspace: &event.WorkspaceRef{ExecutorID: "local", Dir: cwd}})
	if _, err := io.WriteString(c.wire, "{\"jsonrpc\":\"2.0\",\"id\":null,\"error\":{\"code\":-32601,\"message\":\"No such notification\"}}\n"); err != nil {
		t.Fatal(err)
	}
	p := c.prompt(sid, "first\ninput", "stock-title")
	seq := r.waitInput(sid, "stock-title")
	r.startTurn(sid, 1, seq)
	r.reply(sid, 1, 1, "before resume")
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)
	if strings.Contains(r.logs.String(), `"level":"ERROR"`) {
		t.Fatalf("a stray response caused an error: %s", r.logs.String())
	}
	if len(c.turnEnds()) != 0 {
		t.Fatal("plain client received an unsolicited Legion turn end")
	}
	page, err := c.conn.ListSessions(r.ctx, acp.ListSessionsRequest{})
	if err != nil || len(page.Sessions) != 1 || page.Sessions[0].SessionId != first.SessionId || page.Sessions[0].Title == nil || *page.Sessions[0].Title != "first input" || page.Sessions[0].Cwd != cwd {
		t.Fatalf("owner list = %+v, %v; want only %s, titled first input", page, err, sid)
	}

	for i := range 51 {
		create(owner, sessionlog.SessionSpec{Agent: "default", Key: fmt.Sprint(i), Workspace: &event.WorkspaceRef{ExecutorID: "local", Dir: cwd}})
	}
	addr := r.listen([]access.Caller{{Actor: event.Person(operator), Token: []byte(testToken)}})
	op := r.dial(addr)
	op.token = testToken
	op.initializePlain()
	opList, err := op.conn.ListSessions(r.ctx, acp.ListSessionsRequest{Cwd: acp.Ptr(cwd)})
	if err != nil || len(opList.Sessions) != 50 || opList.NextCursor == nil {
		t.Fatalf("first page size %d, cursor %v, error %v", len(opList.Sessions), opList.NextCursor, err)
	}
	opTail, err := op.conn.ListSessions(r.ctx, acp.ListSessionsRequest{Cwd: acp.Ptr(cwd), Cursor: opList.NextCursor})
	if err != nil || len(opTail.Sessions) != 2 || opTail.NextCursor != nil {
		t.Fatalf("last page size %d, cursor %v, error %v", len(opTail.Sessions), opTail.NextCursor, err)
	}
	seen := map[acp.SessionId]bool{}
	for _, info := range append(opList.Sessions, opTail.Sessions...) {
		if seen[info.SessionId] || info.SessionId == acp.SessionId(other.String()) || info.SessionId == acp.SessionId(child.String()) {
			t.Fatalf("duplicate or out-of-scope session %s in cwd list", info.SessionId)
		}
		seen[info.SessionId] = true
	}
	all, err := op.conn.ListSessions(r.ctx, acp.ListSessionsRequest{Cwd: acp.Ptr(page.Sessions[0].Cwd + "/absent")})
	if err != nil || len(all.Sessions) != 0 {
		t.Fatalf("unrelated cwd list = %+v, %v", all, err)
	}
	for _, id := range []uuid.UUID{other, child} {
		if _, err := c.conn.ResumeSession(r.ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(id.String()), Cwd: cwd}); err == nil {
			t.Fatalf("stock client resumed hidden session %s", id)
		}
	}

	second := r.dialStdio()
	second.initializePlain()
	if _, err := second.conn.ResumeSession(r.ctx, acp.ResumeSessionRequest{SessionId: first.SessionId, Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	p = c.prompt(sid, "second input", "live-after-resume")
	seq = r.waitInput(sid, "live-after-resume")
	r.startTurn(sid, 2, seq)
	r.reply(sid, 2, 1, "after resume")
	r.endTurn(sid, 2, event.CodeDone, seq)
	p.wait(t)
	second.waitUntil("the live reply", func() bool { return slices.Contains(second.texts(sid, "agent"), "after resume") })
	if got := second.texts(sid, "agent"); !slices.Equal(got, []string{"after resume"}) {
		t.Fatalf("resume replayed history: %q", got)
	}
}
