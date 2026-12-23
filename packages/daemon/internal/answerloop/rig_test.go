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
)

const (
	project     = "legion"
	testerToken = claim.Token("legion-legion-legion-9-tester")
	askID       = "a0000000-0000-4000-8000-000000000001"
	threadRoot  = "c0000000-0000-4000-8000-000000000001"
)

var testNow = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

// fakeGate is the daemon's gate as the loop sees it: a session whose claim runs it, one whose
// claim started (Write refused), and one whose claim the daemon released, each set by the test;
// started may be set while an answer is generated, as a claim's start would. writing are the
// sessions whose Write runs its write now.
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

// request is one request a stand-in took: its method, path and decoded body.
type request struct {
	Method string
	Path   string
	Body   map[string]any
}

// standIn is an httptest server recording every request; answer writes its response.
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

// fakeTool is the gh tool: no call runs (the stub answer makes none), and Lookup answers what the
// test says GitHub holds for each seq, recording each seq it was asked of.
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

// lookedUp are the seqs Lookup was asked of, in order.
func (f *fakeTool) lookedUp() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.looked)
}

// toolsFunc opens the gh tool f gives agent, and refuses, as ghtool.Open does, an agent whose
// issue's repository is unknown.
type toolsFunc func(ghtool.Agent) Tool

func (f toolsFunc) Open(_ context.Context, agent ghtool.Agent, _ string) (Tool, error) {
	if agent.Repository.IsZero() {
		return nil, fmt.Errorf("the gh tool for %s's %s: the issue's repository is unknown", agent.Issue, agent.Role)
	}
	return f(agent), nil
}

// openedTools has the rig's gh tool record the agent each answer opens it as, and answers a read
// of those agents so far, in order. It sets the rig's configuration, so a restart follows it.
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

// failMark is the loop's store with one failure in it: the write that moves a question to state
// fails the first time, as a connection reset, a statement timeout or the daemon's own stop fails
// it. Everything else is the real store.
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

// recorder is the loop's PassOn, Decisions and Wakes. At each pass it reads the question's row and
// keeps its pass_reason in rowReasons, by the pass's index in passed: the reason `legion state`
// lists the question with once the pass marks it passed (questionsForController). It keeps every
// decision passed on, by Decide and by Pass alike, in decisions, and counts in passes those Pass
// passed; Relayed answers relay, and keeps the id of each decision it was asked of in relayReads.
// At each wake it keeps the wake once by its key, as the daemon's outbox row is written once by
// it, and in atWake what onWake, where the test sets it, reads as the wake is asked for, so a test
// reads what was posted by then.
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

// setRelay sets what Relayed answers from now on.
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

// rig is one loop over a real store, session files at its conversations' locations, a Dispatch
// stand-in and a listener stand-in, with a stand-in engine in internal/answer's place.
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

	mu       sync.Mutex
	answer   func(req answer.Request) (answer.Reply, error)
	requests []answer.Request
	// ask is what GET /api/v1/asks/{id} answers, thread what GET /api/v1/comments/{id} does, and
	// unreadable the paths whose GET answers 503 instead; noRoute the paths whose next POSTs, as
	// many as each counts or every one for a count below zero, answer the router's 404 of a
	// Dispatch that serves no such route (dispatch.NoRoute: NOT_FOUND under /api/v1, NO_ROUTE under
	// /api/v2); held makes a role publish 404 unclaimed, holder is the session a role publish's 200
	// names, and unknown are the sessions a direct send to which the listener refuses 404, as it
	// does a session it knows nothing of. waits are the waits the loop asked of Config.Sleep, which
	// waits none, and factor what Config.Rand answers.
	ask        map[string]any
	thread     map[string]any
	unreadable map[string]bool
	noRoute    map[string]int
	held       bool
	holder     string
	unknown    map[string]bool
	waits      []time.Duration
	factor     float64
	// tick moves the clock a millisecond each time it is read, so questions are received in order.
	tick atomic.Int64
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
	// Every path that passes a question on writes its reason into the row first (post).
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
	r.listener = newStandIn(t, func(w http.ResponseWriter, req request) {
		r.mu.Lock()
		held, holder := r.held, r.holder
		unknown := req.Path == "/v1/messages/send" && r.unknown[fmt.Sprint(req.Body["target_session"])]
		r.mu.Unlock()
		switch {
		case req.Path == "/v1/messages/publish" && held:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder","reason":"unclaimed"}`))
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
		// The stand-in engine: every answer runs under the gate (Gate.Write).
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

// restart is a new loop over the same store, as a daemon restart builds it; a config New refuses
// fails the test.
func (r *rig) restart() {
	r.t.Helper()
	loop, err := New(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.loop = loop
}

// answered is a reply in the form, from one model call, as the engine returns it.
func answered(_ answer.Request, text string) answer.Reply {
	return answer.Reply{Kind: answer.Answered, Text: text, Calls: 1, CostUSD: 0.25}
}

func (r *rig) answerCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

// conversation records an OMP conversation of session for token, started at minute, in a session
// file of its own on a files store, and returns its path. The stand-in engine reads nothing of it;
// the loop reads only that it is kept (sessionStore).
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
		Session: session, Project: project, Issue: "LEGION-9", Role: claim.RoleTester, Token: token,
		Harness: runtime.BackendOmp, Location: path, StartedAt: started, RecordedAt: started,
	}); err != nil {
		r.t.Fatal(err)
	}
	return path
}

// receive hands h to the loop as the consumer would.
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

// drain works every question the loop can work now, each conversation's in order.
func (r *rig) drain() {
	for range 3 {
		r.scheduleOnce()
	}
}

// scheduleOnce runs one schedule of the loop and waits, within testwait's span, for the workers
// it started to end.
func (r *rig) scheduleOnce() {
	r.t.Helper()
	r.loop.schedule(r.ctx)
	testwait.Returns(r.t, "the loop's workers of one schedule to end", r.loop.workers.Wait)
}

// questions is every question the store holds, by id.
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

// only is the one question the store holds.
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

// frame is a Dispatch targeted send's envelope payload.
func frame(eventType string, actor intake.DispatchActor, issue *string, payload map[string]any, delivery map[string]any) string {
	encoded, _ := json.Marshal(map[string]any{
		"event":    map[string]any{"type": eventType, "actor": actor, "issue_key": issue, "project": "LEGION", "payload": payload},
		"delivery": delivery,
	})
	return string(encoded)
}

// bare is a Dispatch event as a follower or author route carries it.
func bare(eventType string, actor intake.DispatchActor, issue *string, payload map[string]any) string {
	encoded, _ := json.Marshal(map[string]any{"type": eventType, "actor": actor, "issue_key": issue, "project": "LEGION", "payload": payload})
	return string(encoded)
}

// answeredEvent is Dispatch's ask.answered of ask as a follower route carries it, event id the
// Dispatch event's, with the person's selected options and text (nil for none).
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

// threadReplyHandoff is a person's reply id with body in the comment thread of threadRoot, which
// mentions nobody, as Dispatch's author route carries it to the agent that wrote in the thread.
func threadReplyHandoff(session, id, body string) intake.Handoff {
	return dispatchHandoff(session, bare("comment.created", person, new("LEGION-9"),
		map[string]any{"id": id, "issue_key": "LEGION-9", "body": body, "ask_id": nil, "reply_to": threadRoot}))
}

// fileContent is the content of the file at path.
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
