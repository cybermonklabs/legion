package answerloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	project     = "legion"
	testerToken = claim.Token("legion-legion-legion-9-tester")
	askID       = "a0000000-0000-4000-8000-000000000001"
	threadRoot  = "c0000000-0000-4000-8000-000000000001"
)

var testNow = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

type fakeGate struct {
	mu       sync.Mutex
	running  map[string]bool
	started  map[string]bool
	released map[string]bool
	writing  map[string]bool
}

func (g *fakeGate) Running(_ claim.Token, session string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running[session] || g.started[session]
}

func (g *fakeGate) Released(_ claim.Token, session string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.released[session] && !g.running[session] && !g.started[session]
}

func (g *fakeGate) Write(_ claim.Token, session string, write func() error) (bool, error) {
	g.mu.Lock()
	refused := g.running[session] || g.started[session]
	if !refused {
		g.writing[session] = true
	}
	g.mu.Unlock()
	if refused {
		return false, nil
	}
	defer g.set(g.writing, session, false)
	return true, write()
}

func (g *fakeGate) set(field map[string]bool, session string, on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	field[session] = on
}

type request struct {
	Method string
	Path   string
	Body   map[string]any
}

type standIn struct {
	*httptest.Server
	mu       sync.Mutex
	requests []request
}

func newStandIn(t *testing.T, answer func(w http.ResponseWriter, r request)) *standIn {
	s := &standIn{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := request{Method: r.Method, Path: r.URL.Path}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req.Body); err != nil {
				t.Errorf("%s %s body: %v", r.Method, r.URL.Path, err)
			}
		}
		s.mu.Lock()
		s.requests = append(s.requests, req)
		s.mu.Unlock()
		answer(w, req)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *standIn) posts() []request {
	s.mu.Lock()
	defer s.mu.Unlock()
	var posts []request
	for _, r := range s.requests {
		if r.Method == http.MethodPost {
			posts = append(posts, r)
		}
	}
	return posts
}

type fakeTool struct {
	found  map[int]ghtool.Found
	err    map[int]error
	mu     sync.Mutex
	looked []int
}

func (f *fakeTool) Run(context.Context, answer.GHCall) ghtool.Result { return ghtool.Result{} }
func (f *fakeTool) Lookup(_ context.Context, seq int) (ghtool.Found, error) {
	f.mu.Lock()
	f.looked = append(f.looked, seq)
	f.mu.Unlock()
	if err := f.err[seq]; err != nil {
		return ghtool.Found{}, err
	}
	return f.found[seq], nil
}
func (f *fakeTool) Close() error { return nil }

func (f *fakeTool) lookedUp() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.looked)
}

type toolsFunc func(ghtool.Agent) Tool

func (f toolsFunc) Open(_ context.Context, agent ghtool.Agent, _ string) (Tool, error) {
	if agent.Repository.IsZero() {
		return nil, fmt.Errorf("the gh tool for %s's %s: the issue's repository is unknown", agent.Issue, agent.Role)
	}
	return f(agent), nil
}

func (r *rig) openedTools() func() []ghtool.Agent {
	var mu sync.Mutex
	var opened []ghtool.Agent
	r.cfg.Tools = toolsFunc(func(agent ghtool.Agent) Tool {
		mu.Lock()
		defer mu.Unlock()
		opened = append(opened, agent)
		return r.tool
	})
	return func() []ghtool.Agent {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(opened)
	}
}

type issuesFunc func(string) IssueFacts

func (f issuesFunc) Facts(_ context.Context, issue string) (IssueFacts, error) { return f(issue), nil }

type failMark struct {
	Store
	state  store.QuestionState
	failed bool
}

func (f *failMark) UpdateQuestion(ctx context.Context, q store.AnswerQuestion, from ...store.QuestionState) error {
	if q.State == f.state && !f.failed {
		f.failed = true
		return errors.New("the store is unreachable")
	}
	return f.Store.UpdateQuestion(ctx, q, from...)
}

type passed struct {
	ID, Reason, Asker, Ref string
}

type recorder struct {
	mu         sync.Mutex
	st         *store.Store
	passed     []passed
	rowReasons []string
	decisions  []Decision
	passes     int
	relay      bool
	relayReads []string
	wakes      []Wake
	atWake     []string
	onWake     func() string
}

func (r *recorder) PassOn(ctx context.Context, q store.AnswerQuestion, reason Reason, origin Origin) error {
	row, _, err := r.st.Question(ctx, q.ID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.passed = append(r.passed, passed{q.ID, string(reason), origin.Asker, origin.Ref})
	r.rowReasons = append(r.rowReasons, row.PassReason)
	return nil
}

func (r *recorder) Decide(_ context.Context, d Decision) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decisions = append(r.decisions, d)
	return nil
}

func (r *recorder) Relayed(_ context.Context, d Decision) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.relayReads = append(r.relayReads, d.ID)
	return r.relay, nil
}

func (r *recorder) Pass(_ context.Context, d Decision) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decisions = append(r.decisions, d)
	r.passes++
	return nil
}

func (r *recorder) setRelay(relay bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.relay = relay
}

func (r *recorder) Wake(_ context.Context, w Wake) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, earlier := range r.wakes {
		if earlier.Key == w.Key {
			return nil
		}
	}
	r.wakes = append(r.wakes, w)
	if r.onWake != nil {
		r.atWake = append(r.atWake, r.onWake())
	}
	return nil
}

type rig struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	gate     *fakeGate
	tool     *fakeTool
	rec      *recorder
	dispatch *standIn
	listener *standIn
	dir      string
	cfg      Config
	loop     *Loop

	mu         sync.Mutex
	answer     func(req answer.Request) (answer.Reply, error)
	requests   []answer.Request
	ask        map[string]any
	thread     map[string]any
	unreadable map[string]bool
	noRoute    map[string]int
	held       bool
	refused    map[string]bool
	busDown    bool
	holder     string
	unknown    map[string]bool
	waits      []time.Duration
	factor     float64
	tick       atomic.Int64
}

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_answerloop_test", func() int { return testwait.Run(m) }))
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_answerloop")
	r := &rig{
		t: t, ctx: ctx, st: st, gate: &fakeGate{running: map[string]bool{}, started: map[string]bool{}, released: map[string]bool{},
			writing: map[string]bool{}},
		tool: &fakeTool{found: map[int]ghtool.Found{}, err: map[int]error{}}, rec: &recorder{st: st}, dir: t.TempDir(),
	}
	t.Cleanup(func() {
		r.rec.mu.Lock()
		defer r.rec.mu.Unlock()
		for i, p := range r.rec.passed {
			if r.rec.rowReasons[i] != p.Reason {
				t.Errorf("question %s was passed on as %s while its row's pass_reason was %q; want the reason written first", p.ID, p.Reason, r.rec.rowReasons[i])
			}
		}
	})
	r.answer = func(req answer.Request) (answer.Reply, error) {
		return answered(req, "Plum, from "+req.Question.Text), nil
	}
	r.ask = map[string]any{"ask": map[string]any{"id": askID, "issue_key": "LEGION-9", "author": map[string]any{"kind": "session", "id": "ses_tester"}}, "replies": []any{}}
	r.thread = map[string]any{"comment": map[string]any{"id": threadRoot, "author": map[string]any{"kind": "session", "id": "ses_tester"}, "body": "Tested: plum."},
		"replies": []any{map[string]any{"id": "c-3", "author": map[string]any{"kind": "user", "id": person.ID}, "body": "Why B?"}}}
	r.dispatch = newStandIn(t, func(w http.ResponseWriter, req request) {
		var read map[string]any
		var body []byte
		r.mu.Lock()
		switch {
		case req.Method == http.MethodPost && r.noRoute[req.Path] != 0:
			if r.noRoute[req.Path] > 0 {
				r.noRoute[req.Path]--
			}
			r.mu.Unlock()
			code := "NOT_FOUND"
			if strings.HasPrefix(req.Path, "/api/v2/") {
				code = "NO_ROUTE"
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"` + code + `","error":"no route for POST ` + req.Path + `"}`))
			return
		case req.Method == http.MethodGet && r.unreadable[req.Path]:
			r.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"unavailable"}`))
			return
		case req.Method == http.MethodGet && strings.HasPrefix(req.Path, "/api/v1/asks/"):
			read = r.ask
		case req.Method == http.MethodGet && strings.HasPrefix(req.Path, "/api/v1/comments/"):
			read = r.thread
		}
		if read != nil {
			body, _ = json.Marshal(read)
		}
		r.mu.Unlock()
		if read != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"reply"}`))
	})
	r.refused = map[string]bool{}
	r.listener = newStandIn(t, func(w http.ResponseWriter, req request) {
		r.mu.Lock()
		key, _ := req.Body["dedupe_key"].(string)
		refused := req.Path == "/v1/messages/publish" && (r.held || r.refused[key])
		if refused {
			r.refused[key] = true
		}
		down := req.Path == "/v1/messages/publish" && r.busDown
		held := r.held
		holder := r.holder
		unknown := req.Path == "/v1/messages/send" && r.unknown[fmt.Sprint(req.Body["target_session"])]
		r.mu.Unlock()
		switch {
		case req.Path == "/v1/messages/send" && req.Body["connected_only"] == true:
			target := fmt.Sprint(req.Body["target_session"])
			if held || (holder != "" && holder != target) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			_, _ = fmt.Fprintf(w, `{"recipient":%q,"state":"connected","recipient_state":"live"}`, target)
			return
		case refused:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder","reason":"unclaimed"}`))
			return
		case down:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"envoy: the message bus did not answer"}`))
			return
		case unknown:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session ` + fmt.Sprint(req.Body["target_session"]) + `"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		if req.Path == "/v1/messages/publish" && holder != "" {
			_, _ = w.Write([]byte(`{"holder":"` + holder + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	r.cfg = Config{
		Project: project,
		Answers: config.Answers{Bounds: config.AnswerBounds{
			Answer: 180 * time.Second, ModelCalls: 8, OutputTokens: 4000, GHCall: 30 * time.Second, GHOutputChars: 60000, GHCalls: 20, Concurrent: 4, DailyUSD: 50,
		}},
		Store: st, Dispatch: dispatch.New(r.dispatch.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil)), Envoy: notify.New(r.listener.URL, "envoy-token"),
		Gate: r.gate, Tools: toolsFunc(func(ghtool.Agent) Tool { return r.tool }),
		Issues: issuesFunc(func(issue string) IssueFacts {
			return IssueFacts{Recorded: true, DispatchStatus: "done", Phase: "done", Repository: ghrepo.MustParse("acme/widgets"),
				PullRequest: &PullRequestFacts{Number: 7, State: "merged", Head: "abc123"}}
		}),
		PassOn: r.rec, Decisions: r.rec, Wakes: r.rec,
		Answer: func(_ context.Context, req answer.Request) (answer.Reply, error) {
			r.gate.mu.Lock()
			gated := r.gate.writing[req.Agent.Session]
			r.gate.mu.Unlock()
			if !gated {
				t.Errorf("the answer of %s runs outside the gate", req.Question.ID)
			}
			r.mu.Lock()
			r.requests = append(r.requests, req)
			answerFn := r.answer
			r.mu.Unlock()
			return answerFn(req)
		},
		Now: func() time.Time { return testNow.Add(time.Duration(r.tick.Add(1)) * time.Millisecond) },
		Sleep: func(_ context.Context, d time.Duration) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.waits = append(r.waits, d)
			return nil
		},
		Rand: func() float64 {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.factor
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	r.restart()
	return r
}

func (r *rig) restart() {
	r.t.Helper()
	loop, err := New(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.loop = loop
}

func answered(_ answer.Request, text string) answer.Reply {
	return answer.Reply{Kind: answer.Answered, Text: text, Calls: 1, CostUSD: 0.25}
}

func (r *rig) answerCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func (r *rig) conversation(session string, token claim.Token, minute int) string {
	r.t.Helper()
	path := filepath.Join(r.dir, session+".jsonl")
	content := `{"type":"session","version":3,"id":"` + session + `","timestamp":"2026-10-26T00:00:00.000Z","cwd":"/work"}` + "\n" +
		`{"id":"e0000001","parentId":null,"timestamp":"2026-10-26T00:00:00.000Z","type":"model_change","model":"anthropic/claude-opus-5-5"}` + "\n" +
		`{"id":"e0000002","parentId":"e0000001","timestamp":"2026-10-26T00:00:00.000Z","type":"message","message":{"role":"user","content":[{"type":"text","text":"Test the fruit."}],"attribution":"user","timestamp":1}}` + "\n" +
		`{"id":"e0000003","parentId":"e0000002","timestamp":"2026-10-26T00:00:00.000Z","type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Tested: plum."}],"api":"anthropic-messages","provider":"anthropic","model":"claude-opus-5-5","usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"stop","timestamp":2}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
	started := testNow.Add(time.Duration(minute) * time.Minute)
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{
		Session: session, Project: r.cfg.Project, Issue: "LEGION-9", Role: claim.RoleTester, Token: token,
		Harness: runtime.BackendOmp, Location: path, StartedAt: started, RecordedAt: started,
	}); err != nil {
		r.t.Fatal(err)
	}
	return path
}

func (r *rig) receive(h intake.Handoff) {
	r.t.Helper()
	raw, err := json.Marshal(h)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.loop.Receive(r.ctx, h, raw); err != nil {
		r.t.Fatalf("Receive: %v", err)
	}
}

func (r *rig) drain() {
	for range 3 {
		r.scheduleOnce()
	}
}

func (r *rig) scheduleOnce() {
	r.t.Helper()
	r.loop.schedule(r.ctx)
	testwait.Returns(r.t, "the loop's workers of one schedule to end", r.loop.workers.Wait)
}

func (r *rig) questions() map[string]store.AnswerQuestion {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.ctx, `select id from answer_questions`)
	if err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	found := map[string]store.AnswerQuestion{}
	for _, id := range ids {
		q, _, err := r.st.Question(r.ctx, id)
		if err != nil {
			r.t.Fatal(err)
		}
		found[id] = q
	}
	return found
}

func (r *rig) only() store.AnswerQuestion {
	r.t.Helper()
	all := r.questions()
	if len(all) != 1 {
		r.t.Fatalf("questions = %+v, want one", all)
	}
	for _, q := range all {
		return q
	}
	return store.AnswerQuestion{}
}

func frame(eventType string, actor intake.DispatchActor, issue *string, payload map[string]any, delivery map[string]any) string {
	encoded, _ := json.Marshal(map[string]any{
		"event":    map[string]any{"type": eventType, "actor": actor, "issue_key": issue, "project": "LEGION", "payload": payload},
		"delivery": delivery,
	})
	return string(encoded)
}

func bare(eventType string, actor intake.DispatchActor, issue *string, payload map[string]any) string {
	encoded, _ := json.Marshal(map[string]any{"type": eventType, "actor": actor, "issue_key": issue, "project": "LEGION", "payload": payload})
	return string(encoded)
}

func answeredEvent(id int64, actor intake.DispatchActor, ask, kind string, selected []string, text *string) string {
	encoded, _ := json.Marshal(map[string]any{"id": id, "type": "ask.answered", "actor": actor, "issue_key": "LEGION-9", "project": "LEGION",
		"payload": map[string]any{"id": ask, "issue_key": "LEGION-9", "kind": kind, "state": "answered",
			"answer": map[string]any{"user": actor.ID, "selected": selected, "text": text, "at": "2026-10-26T12:00:00Z"}}})
	return string(encoded)
}

var person = intake.DispatchActor{Kind: "user", ID: "person@example.com"}

func dispatchHandoff(session, payload string) intake.Handoff {
	return intake.Handoff{
		OriginalTopic: "notifications.agent." + session, TargetSession: session, RoleToken: string(testerToken), Project: project,
		Envelope: intake.HandoffEnvelope{EventID: "dispatch-1", Source: "dispatch", SourceEventID: "1", Topic: "notifications.agent." + session,
			DedupeKey: "dispatch-1", PayloadSummary: "LEGION-9", Payload: payload, TraceID: "t"},
	}
}

func messageHandoff(session, messageID string, attempt int, body string) intake.Handoff {
	return dispatchHandoff(session, frame("message.created", person, new("LEGION-9"),
		map[string]any{"id": messageID, "issue_key": "LEGION-9", "body": body, "target": "session:" + session},
		map[string]any{"attempt": attempt, "mode": "btw"}))
}

func envoyHandoff(topic, target, eventID, dedupeKey, text string) intake.Handoff {
	return intake.Handoff{
		OriginalTopic: topic, TargetSession: target, RoleToken: string(testerToken), Project: project,
		Envelope: intake.HandoffEnvelope{EventID: eventID, Source: "agent", SourceEventID: "s", SourceSession: "ses_asker", Topic: topic,
			DedupeKey: dedupeKey, PayloadSummary: text, TraceID: "t"},
	}
}

func threadReplyHandoff(session, id, body string) intake.Handoff {
	return dispatchHandoff(session, bare("comment.created", person, new("LEGION-9"),
		map[string]any{"id": id, "issue_key": "LEGION-9", "body": body, "ask_id": nil, "reply_to": threadRoot}))
}

func fileContent(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func describe(posts []request) string {
	var parts []string
	for _, p := range posts {
		parts = append(parts, fmt.Sprintf("%s %s %v", p.Method, p.Path, p.Body))
	}
	return strings.Join(parts, "; ")
}

func TestAnswerWriterEvidenceRefusesUnknownRunnerExit(t *testing.T) {
	r := newRig(t)
	const session = "ses_answer_exit_unknown"
	r.conversation(session, testerToken, 0)
	r.answer = func(answer.Request) (answer.Reply, error) {
		return answer.Reply{Fault: answer.RunnerExitUnknown}, answer.ErrRunnerExitUnknown
	}
	r.receive(messageHandoff(session, "m-exit-unknown", 1, "Is the runner finished?"))
	r.drain()
	question := r.only()
	evidence, err := r.st.ReadAnswerWriterEvidence(r.ctx, question.ID)
	if err != nil || question.State != store.QuestionPassedOn || evidence.Session != session ||
		evidence.Invocations != 1 || evidence.ConfirmedExits != 0 || evidence.CallbackAdmissions != 0 || evidence.ExitedWithoutRequest {
		t.Fatalf("unknown runner exit was treated as terminal evidence: question=%+v evidence=%+v err=%v", question, evidence, err)
	}
}

func TestAnswerWriterEvidenceSeparatesAnExitFromAnAdmittedCallback(t *testing.T) {
	for _, replyKind := range []answer.Kind{answer.None, answer.Answered} {
		t.Run(string(replyKind), func(t *testing.T) {
			r := newRig(t)
			const session = "ses_answer_exit_observed"
			r.conversation(session, testerToken, 0)
			r.answer = func(answer.Request) (answer.Reply, error) {
				return answer.Reply{Kind: replyKind, Text: "Plum.",
					RunnerExit: &store.AnswerRunnerExit{PID: 123, StartTicks: 456, Invocation: "fixture-runner-invocation", Status: 0}}, nil
			}
			r.receive(messageHandoff(session, "m-exit-observed", 1, "What fruit?"))
			r.drain()
			question := r.only()
			evidence, err := r.st.ReadAnswerWriterEvidence(r.ctx, question.ID)
			if err != nil || evidence.Session != session || evidence.Invocations != 1 || evidence.ConfirmedExits != 1 {
				t.Fatalf("the runner's proof was not persisted for its invocation: %+v (%v)", evidence, err)
			}
			if replyKind == answer.None {
				if evidence.ExitedWithoutRequest || evidence.CallbackAdmissions != 0 || question.State != store.QuestionDropped {
					t.Fatalf("an unsealed runner observation was treated as terminal evidence: %+v", evidence)
				}
				return
			}
			if evidence.ExitedWithoutRequest || evidence.CallbackAdmissions != 1 || evidence.CallbackAcknowledgements != 1 {
				t.Fatalf("the posted answer did not keep its callback receipt: %+v", evidence)
			}
		})
	}
}

func TestAnswerWriterEvidenceKeepsAdmissionWhenTheCallbackLosesItsResponse(t *testing.T) {
	r := newRig(t)
	const session = "ses_answer_callback_lost"
	r.conversation(session, testerToken, 0)
	endpoint := newStandIn(t, func(w http.ResponseWriter, req request) {
		if req.Method != http.MethodPost || req.Path != "/api/v1/messages/m-response-lost/reply" {
			t.Errorf("unexpected Dispatch request %+v", req)
			http.NotFound(w, nil)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("drop the callback response: %v", err)
			return
		}
		_ = conn.Close()
	})
	r.cfg.Dispatch = dispatch.New(endpoint.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil))
	r.restart()
	r.receive(messageHandoff(session, "m-response-lost", 1, "Did Dispatch receive this answer?"))
	r.scheduleOnce()
	question := r.only()
	evidence, err := r.st.ReadAnswerWriterEvidence(r.ctx, question.ID)
	if err != nil || question.State != store.QuestionAppended || evidence.CallbackAdmissions != 1 ||
		evidence.CallbackAcknowledgements != 0 || evidence.ExitedWithoutRequest || len(endpoint.posts()) != 1 {
		t.Fatalf("a lost response erased callback admission: state=%s evidence=%+v err=%v", question.State, evidence, err)
	}
}

func terminalReadFixture(t *testing.T, keyless ...bool) (*rig, listenerwire.AnswerTerminalRequest) {
	t.Helper()
	r := newRig(t)
	const session = "ses_terminal_original"
	r.conversation(session, testerToken, 0)
	r.answer = func(answer.Request) (answer.Reply, error) {
		return answer.Reply{Kind: answer.None,
			RunnerExit: &store.AnswerRunnerExit{PID: 123, StartTicks: 456, Invocation: "fixture-terminal-exit", Status: 0}}, nil
	}
	origin := listenerwire.AnswerOrigin{Recipient: "role:" + string(testerToken), Delivery: "m-terminal-original:btw",
		Route: listenerwire.AnswerMessageReply, Origin: "m-terminal-original"}
	h := dispatchHandoff(session, frame("message.created", person, new("LEGION-9"),
		map[string]any{"id": origin.Origin, "issue_key": "LEGION-9", "body": "Is an answer needed?", "target": origin.Recipient},
		map[string]any{"attempt": 1, "mode": "btw"}))
	if len(keyless) != 0 && keyless[0] {
		h.OriginalTopic = "notifications.role." + string(testerToken)
		h.Envelope.Topic = h.OriginalTopic
		h.Envelope.DedupeKey = "publish." + origin.Delivery
	} else {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(h.Envelope.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(origin)
		if err != nil {
			t.Fatal(err)
		}
		payload["answer_origin"] = encoded
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		h.Envelope.Payload = string(data)
	}
	r.receive(h)
	r.drain()
	q := r.only()
	if q.State != store.QuestionDropped {
		t.Fatalf("terminal fixture question state = %s", q.State)
	}
	return r, listenerwire.AnswerTerminalRequest{
		Subject: listenerwire.AnswerTerminalSubject{
			Assignment: "transfer-fixture", Revision: "fixture-revision-1",
			Question: q.ID, Claim: string(testerToken), Session: session, Principal: "named:LEGION:original",
			Attempt: 1, Origin: origin,
		},
		Challenge: "fixture-challenge-123456789",
		Operation: listenerwire.AnswerTerminalSeal,
	}
}

var terminalFixtureAccess = terminalReadAccess{
	Reader: TerminalReadIdentity{Issuer: "fixture-issuer", Subject: "fixture-dispatch", Audience: "fixture-terminal-read"},
	Sealer: TerminalReadIdentity{Issuer: "fixture-issuer", Subject: "fixture-dispatch", Audience: "fixture-terminal-seal"},
}

func terminalFixtureIdentity(req *http.Request) (TerminalReadIdentity, error) {
	switch strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ") {
	case "fixture-allowed":
		return terminalFixtureAccess.Sealer, nil
	case "fixture-reader":
		return terminalFixtureAccess.Reader, nil
	case "fixture-generic":
		wrong := terminalFixtureAccess.Sealer
		wrong.Audience = "fixture-general-state"
		return wrong, nil
	case "fixture-wrong-issuer":
		wrong := terminalFixtureAccess.Sealer
		wrong.Issuer = "fixture-unapproved-issuer"
		return wrong, nil
	default:
		return TerminalReadIdentity{}, errors.New("missing verified reader")
	}
}

func terminalReadRequest(t *testing.T, h http.Handler, request listenerwire.AnswerTerminalRequest, token string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/fixture-answer-terminal", strings.NewReader(string(data)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	return out
}

func TestAnswerTerminalReadRefusesWrongIdentityAndStaleAssignment(t *testing.T) {
	r, request := terminalReadFixture(t)
	current := request.Subject
	handler := terminalReadHandler(r.st, terminalFixtureIdentity,
		func(_ context.Context, assignment string, use func(terminalReadAccess, listenerwire.AnswerTerminalSubject) error) error {
			if assignment != current.Assignment {
				return errStaleTerminalAssignment
			}
			return use(terminalFixtureAccess, current)
		})
	for _, tc := range []struct {
		name   string
		token  string
		change func(*listenerwire.AnswerTerminalRequest)
		want   int
	}{
		{"missing identity", "", nil, http.StatusUnauthorized},
		{"different issuer", "fixture-wrong-issuer", nil, http.StatusForbidden},
		{"generic bearer", "fixture-generic", nil, http.StatusForbidden},
		{"read authority cannot seal", "fixture-reader", nil, http.StatusForbidden},
		{"authorized read cannot implicitly seal", "fixture-reader", func(q *listenerwire.AnswerTerminalRequest) { q.Operation = listenerwire.AnswerTerminalRead }, http.StatusConflict},
		{"another assignment", "fixture-allowed", func(q *listenerwire.AnswerTerminalRequest) { q.Subject.Assignment += "-old" }, http.StatusConflict},
		{"stale revision", "fixture-allowed", func(q *listenerwire.AnswerTerminalRequest) { q.Subject.Revision += "-old" }, http.StatusConflict},
		{"other question", "fixture-allowed", func(q *listenerwire.AnswerTerminalRequest) { q.Subject.Question += "-other" }, http.StatusConflict},
		{"other grant", "fixture-allowed", func(q *listenerwire.AnswerTerminalRequest) { q.Subject.Origin.Delivery += "-other" }, http.StatusConflict},
		{"other session", "fixture-allowed", func(q *listenerwire.AnswerTerminalRequest) { q.Subject.Session += "-other" }, http.StatusConflict},
		{"other attempt", "fixture-allowed", func(q *listenerwire.AnswerTerminalRequest) { q.Subject.Attempt++ }, http.StatusConflict},
		{"other original login", "fixture-allowed", func(q *listenerwire.AnswerTerminalRequest) { q.Subject.Principal += "-other" }, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := request
			if tc.change != nil {
				tc.change(&input)
			}
			if response := terminalReadRequest(t, handler, input, tc.token); response.Code != tc.want {
				t.Fatalf("HTTP %d %s, want %d", response.Code, response.Body, tc.want)
			}
		})
	}
	evidence, err := r.st.ReadAnswerWriterEvidence(r.ctx, request.Subject.Question)
	if err != nil || evidence.ExitedWithoutRequest {
		t.Fatalf("refused requests sealed question: %+v (%v)", evidence, err)
	}
	unbound := request
	unbound.Subject.Origin.Delivery += "-authority-does-not-match-storage"
	current = unbound.Subject
	if response := terminalReadRequest(t, handler, unbound, "fixture-allowed"); response.Code != http.StatusConflict {
		t.Fatalf("authority tuple did not match the recorded delivery: HTTP %d %s", response.Code, response.Body)
	}
	current = request.Subject
	response := terminalReadRequest(t, handler, request, "fixture-allowed")
	var result listenerwire.AnswerTerminalResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK ||
		result.Request != request || !result.ExitedWithoutRequest {
		t.Fatalf("HTTP %d %s (%v)", response.Code, response.Body, err)
	}
	r.restart()
	read := request
	read.Operation = listenerwire.AnswerTerminalRead
	if response := terminalReadRequest(t, handler, read, "fixture-reader"); response.Code != http.StatusOK {
		t.Fatalf("the persisted seal was not readable after restart: HTTP %d %s", response.Code, response.Body)
	}
	for _, token := range []string{"fixture-generic", "fixture-allowed"} {
		if response := terminalReadRequest(t, handler, read, token); response.Code != http.StatusForbidden {
			t.Fatalf("%s read a persisted seal: HTTP %d %s", token, response.Code, response.Body)
		}
	}
	q := r.only()
	q.State = store.QuestionAppended
	if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionDropped); !errors.Is(err, store.ErrQuestionMoved) {
		t.Fatalf("a proved terminal question reopened: %v", err)
	}
	if _, err := r.st.AdmitAnswerCallback(r.ctx, q.ID, 1, true); err == nil {
		t.Fatal("a proved terminal question admitted a new callback")
	}
	q.State = store.QuestionGenerating
	if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionDropped); !errors.Is(err, store.ErrQuestionMoved) {
		t.Fatalf("a proved terminal question returned to generation: %v", err)
	}
	if _, err := r.st.BeginAnswerInvocation(r.ctx, q.ID); err == nil {
		t.Fatal("a proved terminal question admitted a new runner")
	}
	evidence, err = r.st.ReadAnswerWriterEvidence(r.ctx, q.ID)
	if err != nil || !evidence.ExitedWithoutRequest || evidence.CallbackAdmissions != 0 {
		t.Fatalf("terminal evidence changed after reopen attempt: %+v (%v)", evidence, err)
	}
	current.Revision = "fixture-revision-2"
	if response := terminalReadRequest(t, handler, request, "fixture-allowed"); response.Code != http.StatusConflict {
		t.Fatalf("the old assignment replayed after replacement: HTTP %d %s", response.Code, response.Body)
	}
	if response := terminalReadRequest(t, handler, read, "fixture-reader"); response.Code != http.StatusConflict {
		t.Fatalf("an old read returned a stale positive after replacement: HTTP %d %s", response.Code, response.Body)
	}
	read.Subject = current
	if response := terminalReadRequest(t, handler, read, "fixture-reader"); response.Code != http.StatusConflict {
		t.Fatalf("the replacement read inherited an old seal: HTTP %d %s", response.Code, response.Body)
	}
	request.Subject = current
	if response := terminalReadRequest(t, handler, request, "fixture-allowed"); response.Code != http.StatusConflict {
		t.Fatalf("the replacement assignment reused the old seal: HTTP %d %s", response.Code, response.Body)
	}
}

func TestAnswerTerminalReadRefusesConcurrentAdmission(t *testing.T) {
	for _, phase := range []store.QuestionState{store.QuestionAppended, store.QuestionGenerating} {
		t.Run(string(phase), func(t *testing.T) {
			r, request := terminalReadFixture(t)
			q := r.only()
			handler := terminalReadHandler(r.st, terminalFixtureIdentity, terminalAssignmentFor(request.Subject))
			out := make(chan *httptest.ResponseRecorder, 1)
			outside, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			err := store.Transact(outside, r.st.Pool(), func(ctx context.Context, _ pgx.Tx) error {
				q.State = phase
				if err := r.st.UpdateQuestion(ctx, q, store.QuestionDropped); err != nil {
					return err
				}
				if err := admitTerminalFixture(ctx, r.st, q.ID, phase); err != nil {
					return err
				}
				q.State = store.QuestionDropped
				if err := r.st.UpdateQuestion(ctx, q, phase); err != nil {
					return err
				}
				go func() { out <- terminalReadRequest(t, handler, request, "fixture-allowed") }()
				return waitForTerminalLock(outside, r.st, "select project,identity,session,token,handoff,state,writer_evidence_enrolled,writer_terminal_subject%")
			})
			if err != nil {
				t.Fatalf("admission did not commit with the seal waiting on its row: %v", err)
			}
			if response := <-out; response.Code != http.StatusConflict {
				t.Fatalf("the seal overlooked admission committed while it waited: HTTP %d %s", response.Code, response.Body)
			}
			r.restart()
			handler = terminalReadHandler(r.st, terminalFixtureIdentity, terminalAssignmentFor(request.Subject))
			if response := terminalReadRequest(t, handler, request, "fixture-allowed"); response.Code != http.StatusConflict {
				t.Fatalf("restart lost the recorded admission: HTTP %d %s", response.Code, response.Body)
			}
			evidence, err := r.st.ReadAnswerWriterEvidence(r.ctx, q.ID)
			preserved := evidence.CallbackAdmissions == 1
			if phase == store.QuestionGenerating {
				preserved = evidence.Invocations == 2 && evidence.ConfirmedExits == 1
			}
			if err != nil || evidence.ExitedWithoutRequest || !preserved {
				t.Fatalf("the concurrent admission was not preserved: %+v (%v)", evidence, err)
			}
		})
	}
}

func TestAnswerTerminalReadSealWinsConcurrentAdmission(t *testing.T) {
	for _, phase := range []store.QuestionState{store.QuestionAppended, store.QuestionGenerating} {
		t.Run(string(phase), func(t *testing.T) {
			r, request := terminalReadFixture(t)
			q := r.only()
			q.State = phase
			encoded, err := json.Marshal(request.Subject)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			admission := make(chan error, 1)
			err = r.st.SealAnswerWithoutCallback(ctx, q.ID, string(encoded), func(saved store.AnswerQuestion) error {
				if err := matchTerminalQuestion(saved, request.Subject); err != nil {
					return err
				}
				go func() {
					if err := r.st.UpdateQuestion(ctx, q, store.QuestionDropped); err != nil {
						admission <- err
						return
					}
					admission <- admitTerminalFixture(ctx, r.st, q.ID, phase)
				}()
				return waitForTerminalLock(ctx, r.st, "update answer_questions set state = %")
			})
			if err != nil {
				t.Fatalf("seal did not commit with admission waiting on its row: %v", err)
			}
			if err := <-admission; !errors.Is(err, store.ErrQuestionMoved) {
				t.Fatalf("the sealed question reopened for %s: %v", phase, err)
			}
			r.restart()
			request.Operation = listenerwire.AnswerTerminalRead
			handler := terminalReadHandler(r.st, terminalFixtureIdentity, terminalAssignmentFor(request.Subject))
			if response := terminalReadRequest(t, handler, request, "fixture-reader"); response.Code != http.StatusOK {
				t.Fatalf("restart lost the winning seal: HTTP %d %s", response.Code, response.Body)
			}
			if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionDropped); !errors.Is(err, store.ErrQuestionMoved) {
				t.Fatalf("restart let %s reopen the question: %v", phase, err)
			}
			if err := admitTerminalFixture(r.ctx, r.st, q.ID, phase); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("restart let %s admit work to the sealed question: %v", phase, err)
			}
		})
	}
}

func terminalAssignmentFor(subject listenerwire.AnswerTerminalSubject) withTerminalAssignment {
	return func(_ context.Context, _ string, use func(terminalReadAccess, listenerwire.AnswerTerminalSubject) error) error {
		return use(terminalFixtureAccess, subject)
	}
}

func admitTerminalFixture(ctx context.Context, st *store.Store, question string, phase store.QuestionState) error {
	if phase == store.QuestionAppended {
		_, err := st.AdmitAnswerCallback(ctx, question, 1, true)
		return err
	}
	_, err := st.BeginAnswerInvocation(ctx, question)
	return err
}

func waitForTerminalLock(ctx context.Context, st *store.Store, statement string) error {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	// Use another connection to observe the competing operation blocked in PostgreSQL.
	for {
		var blocked bool
		err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname=current_database() and query like $1 and cardinality(pg_blocking_pids(pid)) > 0)`, statement).Scan(&blocked)
		if err != nil || blocked {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func TestAnswerTerminalReadRefusesIncompleteHistory(t *testing.T) {
	r, request := terminalReadFixture(t)
	if _, err := r.st.Pool().Exec(r.ctx, `update answer_questions
		set writer_evidence_enrolled=false where id=$1`, request.Subject.Question); err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := r.st.ReceiveQuestion(r.ctx, r.only()); err != nil || inserted {
		t.Fatalf("redelivered historical fixture was not the same recorded question: %v %v", inserted, err)
	}
	handler := terminalReadHandler(r.st, terminalFixtureIdentity,
		func(_ context.Context, _ string, use func(terminalReadAccess, listenerwire.AnswerTerminalSubject) error) error {
			return use(terminalFixtureAccess, request.Subject)
		})
	if response := terminalReadRequest(t, handler, request, "fixture-allowed"); response.Code != http.StatusConflict {
		t.Fatalf("a later invocation was mistaken for complete pre-enrollment history: HTTP %d %s", response.Code, response.Body)
	}
}

func TestAnswerTerminalReadUsesExactEnrolledKeylessDelivery(t *testing.T) {
	r, request := terminalReadFixture(t, true)
	current := request.Subject
	handler := terminalReadHandler(r.st, terminalFixtureIdentity,
		func(_ context.Context, _ string, use func(terminalReadAccess, listenerwire.AnswerTerminalSubject) error) error {
			return use(terminalFixtureAccess, current)
		})
	wrongPrincipal := request
	wrongPrincipal.Subject.Principal = "named:LEGION:replacement"
	if response := terminalReadRequest(t, handler, wrongPrincipal, "fixture-allowed"); response.Code != http.StatusConflict {
		t.Fatalf("the retained keyless delivery was used in place of the independent original broker binding: HTTP %d %s", response.Code, response.Body)
	}
	wrong := request
	wrong.Subject.Origin.Delivery += "-other"
	current = wrong.Subject
	if response := terminalReadRequest(t, handler, wrong, "fixture-allowed"); response.Code != http.StatusConflict {
		t.Fatalf("the wrong keyless delivery matched the retained envelope: HTTP %d %s", response.Code, response.Body)
	}
	current = request.Subject
	if response := terminalReadRequest(t, handler, request, "fixture-allowed"); response.Code != http.StatusOK {
		t.Fatalf("the enrolled keyless delivery did not match: HTTP %d %s", response.Code, response.Body)
	}
}
