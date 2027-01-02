package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stockBound = 60 * time.Second

var stockDelivery = regexp.MustCompile(`^acp:([0-9a-f-]{36}):(.+)$`)

func TestStockClientSessions(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]func(t *testing.T){
		"toad_profile":   stockToadProfile,
		"default_agent":  stockDefaultAgent,
		"picker_profile": stockPickerProfile,
		"steer_profile":  stockSteerProfile,
		"mcp_servers":    stockMCPServers,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t)
		})
	}
}

func stockToadProfile(t *testing.T) {
	r := newRig(t, together)
	s := r.stockStdio("--agent", "worker")
	caps := s.initialize(t, nil).AgentCapabilities.SessionCapabilities
	if caps.List == nil || caps.Resume == nil {
		t.Fatalf("initialize advertised the session capabilities %+v, want list and resume", caps)
	}
	cwd := t.TempDir()
	sid := s.newSession(t, r, cwd, nil)
	if agent := stockHead(t, r, sid).Spec.Agent; agent != "worker" {
		t.Fatalf("a session/new with no agent key runs %q, want the default agent worker", agent)
	}

	const first, second, third = "e2e-stock-toad: print the directory, then wait at the gate.", "A second message while the turn runs.", "A third message after the stray replies."
	gate := filepath.Join(cwd, "e2e-stock-toad-go")
	p1 := s.prompt(sid, first, "")
	pwdCall := stockCall(t, r, sid, `"pwd"`)
	gateCall := stockCall(t, r, sid, "e2e-stock-toad-go")
	stockWait(t, r, sid, "the gate tool to start, the tool that waits for "+gate, event.KindToolStarted, func(ev event.Event) bool {
		return decode[event.ToolStarted](t, ev).CallID == gateCall
	})
	p2 := s.prompt(sid, second, "")
	testwait.WithinPolling(t, stockBound, testwait.Poll, "the second prompt's input to commit", func() bool {
		return len(ofKind(r.events(sid), event.KindInput)) == 2
	})
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	end1, end2 := p1.wait(t, stockBound), p2.wait(t, stockBound)
	if p1.stopReason(t) != acp.StopReasonEndTurn || p2.stopReason(t) != acp.StopReasonEndTurn || end1.Turn != 1 || end2.Turn != 1 {
		t.Fatalf("the prompts ended %s turn %d and %s turn %d, want end_turn in turn 1 for both", p1.stopReason(t), end1.Turn, p2.stopReason(t), end2.Turn)
	}

	evs := r.events(sid)
	_, pwd, ok := resultOf(t, evs, pwdCall)
	want, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := strings.Cut(strings.TrimSpace(resultText(pwd)), "\n"); !ok || got != want {
		t.Fatalf("pwd printed %q, want the session/new cwd %s", resultText(pwd), want)
	}
	inputs := ofKind(evs, event.KindInput)
	ids := []string{s.promptID(t, first), s.promptID(t, second)}
	if len(inputs) != 2 {
		t.Fatalf("the log holds %d inputs, want 2", len(inputs))
	}
	var conn string
	var seqs []int64
	for i, ev := range inputs {
		m := stockDelivery.FindStringSubmatch(decode[event.Input](t, ev).DeliveryID)
		if m == nil || m[2] != ids[i] || (conn != "" && m[1] != conn) {
			t.Fatalf("input %d has delivery id %q, want acp:<one connection>:%s", i+1, decode[event.Input](t, ev).DeliveryID, ids[i])
		}
		conn = m[1]
		seqs = append(seqs, ev.Seq)
	}
	if n := len(ofKind(evs, event.KindTurnStarted)); n != 1 {
		t.Fatalf("the prompts started %d turns, want 1", n)
	}
	if ended := r.waitTurnEnd(sid, 1); !slices.Contains(ended.InputSeqs, seqs[0]) || !slices.Contains(ended.InputSeqs, seqs[1]) {
		t.Fatalf("turn 1 took inputs %v, want both %v", ended.InputSeqs, seqs)
	}
	_, got := s.frames()
	answered := func(id string) int {
		return slices.IndexFunc(got, func(f frame) bool { return f.Method == "" && string(f.ID) == id })
	}
	if a, b := answered(ids[0]), answered(ids[1]); a < 0 || b < 0 || a > b {
		t.Fatalf("the first prompt's answer is frame %d and the second's %d, want the first prompt answered first", a, b)
	}
	for _, f := range got {
		if strings.HasPrefix(f.Method, "_") {
			t.Fatalf("the harness sent %s to a client that never opted in to Legion's extensions", f.Method)
		}
	}

	s.raw(t, methodNotFoundReply)
	s.raw(t, `{"jsonrpc":"2.0","id":987654,"result":{}}`)
	p3 := s.prompt(sid, third, "")
	p3.wait(t, stockBound)
	if reason := p3.stopReason(t); reason != acp.StopReasonEndTurn {
		t.Fatalf("the prompt after the stray replies ended %s, want end_turn", reason)
	}
	if lines := s.errorLines(); len(lines) != 0 {
		t.Fatalf("the harness logged errors:\n%s", strings.Join(lines, "\n"))
	}
}

func stockDefaultAgent(t *testing.T) {
	r := newRig(t, together)
	bare := r.stockStdio()
	bare.initialize(t, nil)
	_, err := bare.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}})
	if code, data := refusalOf(t, err); code != -32602 || !strings.Contains(data.Detail, "harness.gateway.default_agent") || !strings.Contains(data.Detail, "--agent") {
		t.Fatalf("a session/new with no agent and no default answered %d %q, want -32602 naming harness.gateway.default_agent and --agent", code, data.Detail)
	}

	r.file("agents/other.md", "---\nname: other\ndescription: The end-to-end tests' other agent.\nmodel: mock/mock-model\n---\nYou are the other end-to-end agent.\n")
	other := r.stockStdio("--agent", "other")
	other.initialize(t, nil)
	missing := filepath.Join(r.workDir, "no-such-directory")
	_, err = other.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: missing, McpServers: []acp.McpServer{}})
	if code, data := refusalOf(t, err); code != -32602 || !strings.Contains(data.Detail, missing) {
		t.Fatalf("a session/new whose cwd is no directory answered %d %q, want -32602 naming %s", code, data.Detail, missing)
	}
	placed := other.newSession(t, r, r.workDir, nil)
	if h := stockHead(t, r, placed); h.Spec.Agent != "other" || h.Spec.Workspace == nil {
		t.Fatalf("a session/new under --agent other runs %q with workspace %v, want other with the cwd", h.Spec.Agent, h.Spec.Workspace)
	}
	unplaced := other.newSession(t, r, r.workDir, acp.Meta{legionacp.KeyWorkspace: json.RawMessage("null")})
	if ws := stockHead(t, r, unplaced).Spec.Workspace; ws != nil {
		t.Fatalf("a session/new whose workspace is null has workspace %+v, want none", *ws)
	}

	const text = "e2e-stock-workspace: run the workspace tool."
	other.prompt(placed, text, "").wait(t, stockBound)
	other.prompt(unplaced, text, "").wait(t, stockBound)
	ran := stockCall(t, r, placed, "e2e-stock-workspace-tool")
	if _, res, ok := resultOf(t, r.events(placed), ran); !ok || res.Refused || !strings.Contains(resultText(res), "e2e-stock-workspace-tool") {
		t.Fatalf("the session with a workspace ran %s with the result %+v, want the command's output", ran, res)
	}
	refused := stockCall(t, r, unplaced, "e2e-stock-workspace-tool")
	_, res, ok := resultOf(t, r.events(unplaced), refused)
	if !ok || !res.Refused || !res.Result.IsError || res.Status != event.StatusError {
		t.Fatalf("the session with no workspace answered %s with %+v, want a refused error result", refused, res)
	}
	if started := ofKind(r.events(unplaced), event.KindToolStarted); len(started) != 0 {
		t.Fatalf("the session with no workspace started %d tools, want none", len(started))
	}
	if text := resultText(res); !strings.Contains(strings.ToLower(text), "workspace") {
		t.Errorf("the refusal reads %q, want it to name the missing workspace", text)
	}
	if head := stockOpenHead(t, r, unplaced); head.WorkspaceAtOpen {
		t.Fatalf("the open checkpoint of the session with no workspace has %+v, want workspace_at_open false", head)
	}
	if head := stockOpenHead(t, r, placed); !head.WorkspaceAtOpen {
		t.Fatalf("the open checkpoint of the session with a workspace has %+v, want workspace_at_open true", head)
	}
}

func stockPickerProfile(t *testing.T) {
	r := newStdioRig(t, together)
	a := r.stockStdio("--agent", "worker")
	a.initialize(t, nil)
	dir := r.mkdir("picker")
	sid := a.newSession(t, r, dir, nil)
	const first = "e2e-stock-picker: start one worker child,\nthen tell the person which child ran and what it reported back to this session."
	a.prompt(sid, first, "").wait(t, stockBound)
	child := r.child(sid)
	r.waitTurnEnd(sid, 2)

	list, err := a.conn.ListSessions(r.ctx, acp.ListSessionsRequest{Cwd: acp.Ptr(dir)})
	if err != nil {
		t.Fatalf("session/list: %v", err)
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	title := string([]rune(strings.Join(strings.Fields(first), " "))[:80])
	if len(list.Sessions) != 1 || list.NextCursor != nil {
		t.Fatalf("session/list of %s answered %+v, want the root session alone and no child %s", dir, list, child)
	}
	entry := list.Sessions[0]
	var agent, state string
	if entry.Meta != nil {
		_ = entry.Meta.Get(legionacp.KeyAgent, &agent)
		_ = entry.Meta.Get(legionacp.KeyState, &state)
	}
	if string(entry.SessionId) != sid.String() || entry.Cwd != canonical || entry.Title == nil || *entry.Title != title || entry.UpdatedAt == nil || agent != "worker" || state != string(sessionlog.StateOpen) {
		t.Fatalf("session/list entry %+v (agent %q, state %q), want %s in %s titled %q, agent worker, state open", entry, agent, state, sid, canonical, title)
	}

	_, err = a.loadFrom(child, dir, nil)
	if code, _ := refusalOf(t, err); code != -32602 {
		t.Fatalf("session/load of the child %s answered %d, want -32602", child, code)
	}

	b := r.attachStdio()
	before := stockHead(t, r, sid).HeadSeq
	resumed := newAsked()
	b.ask(resumed, func() int64 { return stockHead(t, r, sid).HeadSeq }, func() (legionacp.LoadResult, error) { return b.resume(sid, dir) })
	got := resumed.wait(t, "session/resume on a second connection")
	if len(got.updates) != 0 || got.head != before {
		t.Fatalf("session/resume sent %d updates with the head at %d (was %d), want none and no new event", len(got.updates), got.head, before)
	}

	const afterResume, ownPrompt = "e2e-stock-other-turn: say something the second connection can read.", "e2e-stock-own-turn: say something after the resume."
	a.prompt(sid, afterResume, "").wait(t, stockBound)
	testwait.WithinPolling(t, stockBound, testwait.Poll, "the resumed connection to read the other connection's turn", func() bool {
		return strings.Contains(b.agentText(sid), "The other connection's turn answered.")
	})
	b.prompt(sid, ownPrompt, "").wait(t, stockBound)
	if text := b.agentText(sid); !strings.Contains(text, "The resumed connection's turn answered.") {
		t.Fatalf("the resumed connection's own prompt streamed %q, want its turn's answer", text)
	}
	for _, n := range b.received() {
		var seq int64
		if n.Meta.Get(legionacp.KeySeq, &seq) == nil && seq <= before {
			t.Fatalf("the resumed connection got event %d, at or before the head %d it resumed at", seq, before)
		}
	}
}

func stockSteerProfile(t *testing.T) {
	r := newRig(t, together)
	s := r.stockStdio("--agent", "worker")
	init := s.initialize(t, nil)
	var steering legionacp.SteeringSupported
	if err := init.Meta.Get(legionacp.SteeringKey, &steering); err != nil || !steering.Supported {
		t.Fatalf("initialize's _meta.%s is %+v (%v), want supported", legionacp.SteeringKey, steering, err)
	}
	cwd := r.mkdir("steer")
	sid := s.newSession(t, r, cwd, nil)
	p := s.prompt(sid, "e2e-stock-steer: wait at the gate.", "")
	gate := filepath.Join(cwd, "e2e-stock-steer-go")
	stockWait(t, r, sid, "the gate tool to start, the tool that waits for "+gate, event.KindToolStarted, nil)
	if res := stockSteer(t, s, sid, "Steer into the running turn.", "steer-injected", legionacp.IdlePromptRequired); res.Outcome != legionacp.OutcomeInjected {
		t.Fatalf("steering during a turn answered %+v, want %s", res, legionacp.OutcomeInjected)
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	end := p.wait(t, stockBound)
	if seq, ok := stockInput(t, r, sid, "steer-injected"); !ok || !slices.Contains(end.InputSeqs, seq) {
		t.Fatalf("turn %d took inputs %v, want the steering input (seq %d, found %t)", end.Turn, end.InputSeqs, seq, ok)
	}

	inputs := len(ofKind(r.events(sid), event.KindInput))
	res := stockSteer(t, s, sid, "Steer with no turn running.", "steer-idle", legionacp.IdlePromptRequired)
	if res.Outcome != legionacp.OutcomePromptRequired || res.Reason != legionacp.ReasonNoRunningTurn {
		t.Fatalf("steering with no turn running answered %+v, want %s (%s)", res, legionacp.OutcomePromptRequired, legionacp.ReasonNoRunningTurn)
	}
	if n := len(ofKind(r.events(sid), event.KindInput)); n != inputs {
		t.Fatalf("a refused steering committed an input: %d inputs, want %d", n, inputs)
	}
	if res := stockSteer(t, s, sid, "Start a turn by steering.", "steer-new", ""); res.Outcome != legionacp.OutcomeStartedNewTurn {
		t.Fatalf("steering with no idleBehavior and no turn running answered %+v, want %s", res, legionacp.OutcomeStartedNewTurn)
	}
	stockWait(t, r, sid, "the steering's new turn to start", event.KindTurnStarted, func(ev event.Event) bool {
		return decode[event.TurnStarted](t, ev).Turn == 2
	})
}

func stockMCPServers(t *testing.T) {
	r := newRig(t, together)
	s := r.stockStdio("--agent", "worker")
	s.initialize(t, nil)
	stdio := acp.McpServer{Stdio: &acp.McpServerStdio{Name: "stock-stdio", Command: "/bin/true", Args: []string{}, Env: []acp.EnvVariable{}}}
	http := acp.McpServer{Http: &acp.McpServerHttpInline{Name: "stock-http", Type: "http", Url: "http://127.0.0.1:9/mcp", Headers: []acp.HttpHeader{}}}
	for _, server := range []struct {
		name   string
		server acp.McpServer
	}{{"stock-stdio", stdio}, {"stock-http", http}} {
		_, err := s.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{server.server}})
		if code, data := refusalOf(t, err); code != -32602 || !strings.Contains(data.Detail, `"`+server.name+`"`) {
			t.Fatalf("a session/new with the MCP server %s answered %d %q, want -32602 naming it", server.name, code, data.Detail)
		}
	}
	if n := stockSessions(t, r); n != 0 {
		t.Fatalf("refused session/new requests created %d sessions, want none", n)
	}
	sid := s.newSession(t, r, r.workDir, nil)
	_, err := s.conn.ResumeSession(r.ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: r.workDir, McpServers: []acp.McpServer{stdio}})
	if code, data := refusalOf(t, err); code != -32602 || !strings.Contains(data.Detail, `"stock-stdio"`) {
		t.Fatalf("a session/resume with an MCP server answered %d %q, want -32602 naming it", code, data.Detail)
	}
	_, err = s.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: r.workDir, McpServers: []acp.McpServer{stdio}})
	if code, data := refusalOf(t, err); code != -32602 || !strings.Contains(data.Detail, `"stock-stdio"`) {
		t.Fatalf("a session/load with an MCP server answered %d %q, want -32602 naming it", code, data.Detail)
	}
	s.leave(t)
}

func stockHead(t *testing.T, r *rig, sid uuid.UUID) sessionlog.Head {
	t.Helper()
	h, err := r.log.Head(r.ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func stockWait(t *testing.T, r *rig, sid uuid.UUID, what string, kind event.Kind, match func(event.Event) bool) event.Event {
	t.Helper()
	var found event.Event
	testwait.WithinPolling(t, stockBound, testwait.Poll, what, func() bool {
		for _, ev := range r.events(sid) {
			if ev.Kind == kind && (match == nil || match(ev)) {
				found = ev
				return true
			}
		}
		return false
	})
	return found
}

func stockCall(t *testing.T, r *rig, sid uuid.UUID, arguments string) string {
	t.Helper()
	ev := stockWait(t, r, sid, "a tool call whose arguments hold "+arguments, event.KindToolPlanned, func(ev event.Event) bool {
		return strings.Contains(string(decode[event.ToolPlanned](t, ev).Args), arguments)
	})
	return decode[event.ToolPlanned](t, ev).CallID
}

func stockOpenHead(t *testing.T, r *rig, sid uuid.UUID) event.WindowHead {
	t.Helper()
	for _, ev := range ofKind(r.events(sid), event.KindCheckpoint) {
		if cp := decode[event.Checkpoint](t, ev); cp.Method == event.MethodOpen && cp.WindowHead != nil {
			return *cp.WindowHead
		}
	}
	t.Fatalf("session %s has no open checkpoint with a window head", sid)
	return event.WindowHead{}
}

func stockSteer(t *testing.T, s *stdioClient, sid uuid.UUID, text, delivery, idle string) legionacp.SteeringResult {
	t.Helper()
	params := legionacp.SteeringParams{SessionID: sid.String(), Prompt: []acp.ContentBlock{acp.TextBlock(text)}}
	if err := params.Meta.Set(legionacp.KeyDeliveryID, delivery); err != nil {
		t.Fatal(err)
	}
	if idle != "" {
		if err := params.Meta.Set(legionacp.SteeringKey, legionacp.SteeringMeta{IdleBehavior: idle}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := s.conn.CallExtension(s.ctx, legionacp.MethodSteering, params)
	if err != nil {
		t.Fatalf("%s: %v", legionacp.MethodSteering, err)
	}
	var res legionacp.SteeringResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func stockInput(t *testing.T, r *rig, sid uuid.UUID, delivery string) (int64, bool) {
	t.Helper()
	for _, ev := range ofKind(r.events(sid), event.KindInput) {
		if decode[event.Input](t, ev).DeliveryID == delivery {
			return ev.Seq, true
		}
	}
	return 0, false
}

func stockSessions(t *testing.T, r *rig) int {
	t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(r.ctx)
	var n int
	if err := conn.QueryRow(r.ctx, `select count(*) from sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
