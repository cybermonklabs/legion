package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	releasedIssue   = "LEGION-208"
	releasedSession = "ses-implementer"
	releasedAsk     = "a0000000-0000-4000-8000-000000000208"
)

// releasedPerson is the person who writes to the released agent.
var releasedPerson = intake.DispatchActor{Kind: "user", ID: "person@example.com"}

// releasedRig is LEGION-208 in implementing, its implementer started, registered and ready on a
// session whose Oh My Pi conversation the daemon's history holds, then stopped by stop, beside an
// idle architect that holds its role; the daemon's answer gate over the implementer's machine; and
// the answer loop over the outbox's own decisions, pass-ons and wake rows, a Dispatch that takes
// every post and says the implementer opened the ask, and a listener that takes every send. The
// machines and the loop read one pause flag, paused, the open pause's id (0 while the project
// runs), as the daemon's read the pause service's.
type releasedRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	st        *store.Store
	rt        *fake.Runtime
	runner    *outbox
	publisher *holderPublisher
	machine   *supervise.Machine
	token     claim.Token
	path      string
	launches  int
	cfg       answerloop.Config
	loop      *answerloop.Loop
	pause     *pause.Service

	mu sync.Mutex
	// posts and sends record the HTTP requests. Only the loop worker writes answered.
	posts, sends []string
	answered     []answer.Request
	answer       func(answer.Request) answer.Reply
	beforePost   func()
}

// stopBy is how a rig's implementer is stopped: the idle release of its issue pod, a project's
// pause, which suspends it the same way, or the workflow's suspension of a parked member.
type stopBy string

const (
	stopByIdleRelease stopBy = "idle release"
	stopByPause       stopBy = "a pause"
	stopByWorkflow    stopBy = "the workflow"
)

func newReleasedRig(t *testing.T, stop stopBy) *releasedRig {
	t.Helper()
	ctx := testwait.Context(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: releasedIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: releasedIssue, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	holdSlot(t, pool, releasedIssue)
	st := outboxTreeStore(t, pool, releasedIssue)
	pauses, err := pause.New(pause.Options{Store: st, Records: records, Project: "LEGION", Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Paused = pauses.Paused
	publisher := &holderPublisher{}
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: st, tokens: outboxTokens{}, project: "legion",
		stateDir: t.TempDir(), notices: publisher, now: time.Now, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + releasedIssue}, nil
		}},
	}
	r := &releasedRig{t: t, ctx: ctx, pool: pool, st: st, rt: rt, runner: runner, publisher: publisher,
		token: mustClaimToken(t, releasedIssue, claim.RoleImplementer), pause: pauses}
	r.answer = func(req answer.Request) answer.Reply {
		return answer.Reply{Kind: answer.Answered, Text: "Answered: " + req.Question.Text}
	}

	_, releaseArchitect, _, err := sup.Create(ctx, supervise.Claim{Token: mustClaimToken(t, releasedIssue, claim.RoleArchitect), Project: "legion",
		Tree: releasedIssue, Issue: releasedIssue, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateIdle, Session: "ses-architect"}, "")
	if err != nil {
		t.Fatalf("create the architect's claim: %v", err)
	}
	releaseArchitect()
	start := mustOutboxRow(t, releasedIssue, record.SuperviseRequest{Op: "start", Tree: releasedIssue, Role: claim.RoleImplementer,
		Task: "Implement it.", Generation: 1}, time.Now())
	start.ID = 57
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start the implementer: %v", err)
	}
	machine, found := sup.Machine(r.token)
	if !found {
		t.Fatal("the supervisor has no implementer claim")
	}
	r.machine = machine
	r.path = filepath.Join(t.TempDir(), "2026-12-06T00-00-00.000Z_"+releasedSession+".jsonl")
	// The loop checks that the file exists, then gives its directory and session ID to Oh My Pi.
	// The fake Answer does not read its bytes.
	if err := os.WriteFile(r.path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: r.token, Generation: 1, Session: releasedSession, SessionFile: r.path}); err != nil {
		t.Fatalf("register the implementer: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: r.token, Generation: 1, Session: releasedSession}); err != nil {
		t.Fatalf("ready the implementer: %v", err)
	}
	suspend := supervise.RequestSuspend{Claim: r.token, By: supervise.SuspendedByReleased, Reason: "the issue's idle pod is released"}
	switch stop {
	case stopByPause:
		pause := openLegionPause(t, pool, time.Now())
		r.refreshPause()
		suspend.Pause, suspend.Reason = pause, "the project is paused"
	case stopByWorkflow:
		suspend.By, suspend.Reason = supervise.SuspendedByDaemon, "the member is parked"
	}
	if err := machine.Handle(ctx, suspend); err != nil {
		t.Fatalf("stop the implementer by %s: %v", stop, err)
	}
	if got := machine.Claim(); got.State != supervise.StateSuspended || got.Released() != (stop != stopByWorkflow) || got.Session != releasedSession {
		t.Fatalf("the implementer stopped by %s is %s by %q on %q, want suspended with its session, released %t", stop, got.State, got.SuspendedBy,
			got.Session, stop != stopByWorkflow)
	}
	// The outbox's wake checks the claim row as well as the supervisor's published view.
	if err := st.PutClaim(ctx, machine.Claim()); err != nil {
		t.Fatalf("record the stopped implementer: %v", err)
	}
	r.launches = len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume"))
	now := time.Now().UTC()
	if _, err := st.RegisterConversation(ctx, store.AgentConversation{Session: releasedSession, Project: "legion", Issue: releasedIssue,
		Role: claim.RoleImplementer, Token: r.token, Harness: runtime.BackendOmp, Location: r.path, StartedAt: now, RecordedAt: now}); err != nil {
		t.Fatal(err)
	}

	dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v1/asks/") {
			_, _ = w.Write([]byte(`{"ask":{"id":"` + releasedAsk + `","issue_key":"` + releasedIssue + `","author":{"kind":"session","id":"` +
				releasedSession + `"}},"replies":[]}`))
			return
		}
		r.mu.Lock()
		beforePost := r.beforePost
		r.mu.Unlock()
		if beforePost != nil {
			beforePost()
		}
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.posts = append(r.posts, req.URL.Path+" "+string(body))
		r.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"reply"}`))
	}))
	t.Cleanup(dispatchServer.Close)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.sends = append(r.sends, req.URL.Path+" "+string(body))
		r.mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(listener.Close)

	// The gate reads the supervisor the outbox runs against.
	gate := newAnswerGate(&launchChecks{}, func(token claim.Token) (supervise.ClaimView, bool) {
		held, ok := runner.supervisor.Machine(token)
		if !ok {
			return supervise.ClaimView{}, false
		}
		return held.View(), true
	})
	w := &workflowRuntime{pool: pool, records: records, outbox: runner, pauses: &projectPause{service: pauses}, log: quietLogger()}
	cfg := config.Config{EnvoyURL: listener.URL, Answers: &config.Answers{Bounds: config.AnswerBounds{
		Answer: time.Minute, ModelCalls: 1, OutputTokens: 100, Concurrent: 1, DailyUSD: 50,
	}}}
	p := plan{project: "legion", secrets: map[string]string{"ENVOY_TOKEN": "t"}}
	r.cfg = w.answersLoop(cfg, p, &supervision{answerGate: gate}, st,
		dispatch.New(dispatchServer.URL, dispatch.BearerTransport("t", nil)), ghTools{},
		func(_ context.Context, req answer.Request) (answer.Reply, error) {
			r.answered = append(r.answered, req)
			return r.answer(req), nil
		})
	r.cfg.Tools = noTool{}
	r.resetLoop()
	return r
}

func (r *releasedRig) resetLoop() {
	r.t.Helper()
	loop, err := answerloop.New(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.loop = loop
}

func (r *releasedRig) refreshPause() {
	r.t.Helper()
	if err := r.pause.Refresh(r.ctx); err != nil {
		r.t.Fatalf("read the project's pause: %v", err)
	}
}

// handOff hands h to the loop as the hand-off consumer does.
func (r *releasedRig) handOff(h intake.Handoff) {
	r.t.Helper()
	if h.RoleToken == "" {
		h.RoleToken = string(r.token)
	}
	raw, err := json.Marshal(h)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.loop.Receive(r.ctx, h, raw); err != nil {
		r.t.Fatalf("Receive: %v", err)
	}
}

// work runs the loop until it holds no open question: each is posted, passed on, woken, dropped or
// forwarded.
func (r *releasedRig) work() {
	r.t.Helper()
	defer runAnswerLoop(r.t, r.ctx, r.loop)()
	testwait.Eventually(r.t, "every question the loop holds done with", func() bool {
		open, err := r.st.OpenQuestions(r.ctx, "legion")
		if err != nil {
			r.t.Fatal(err)
		}
		return len(open) == 0
	})
}

// states is the state of every question the loop holds.
func (r *releasedRig) states() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select state from answer_questions order by received_at`)
	if err != nil {
		r.t.Fatal(err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	return states
}

// agentMessages is every queued agent_message row's payload, in the order they were queued.
func (r *releasedRig) agentMessages() []record.AgentMessage {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from outbox where kind = $1 order by id`, string(record.OutboxKindAgentMessage))
	if err != nil {
		r.t.Fatal(err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		r.t.Fatal(err)
	}
	messages := make([]record.AgentMessage, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &messages[i]); err != nil {
			r.t.Fatal(err)
		}
	}
	return messages
}

// rows is how many rows of kind LEGION-208 has queued.
func (r *releasedRig) rows(kind record.OutboxKind) int {
	return outboxRowsOfKind(r.t, r.pool, releasedIssue, kind)
}

// passedToController is what `legion state` lists as passed to the controller.
func (r *releasedRig) passedToController() []api.QuestionForController {
	r.t.Helper()
	var passed []api.QuestionForController
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		passed, err = questionsForController(ctx, tx, r.st, "legion", time.Now())
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return passed
}

// requests is what Dispatch was posted and what the listener was sent.
func (r *releasedRig) requests() (posts, sends []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.posts...), append([]string(nil), r.sends...)
}

func (r *releasedRig) wantAnswerSession(session, path string) {
	r.t.Helper()
	if len(r.answered) != 1 {
		r.t.Fatalf("Answer received %d requests; want one for %s", len(r.answered), session)
	}
	got := r.answered[0]
	if got.Agent.Session != session || got.Agent.Issue != releasedIssue || got.Agent.Role != claim.RoleImplementer ||
		got.Store != (answer.Store{SessionDir: filepath.Dir(path)}) {
		r.t.Fatalf("Answer got agent %+v and store %+v; want the implementer session %s on %s", got.Agent, got.Store, session, path)
	}
}

// assertStillReleased holds the machine to the stop: nothing launched since, and the claim
// released still.
func (r *releasedRig) assertStillReleased() {
	r.t.Helper()
	if launched := r.launched(); launched != 0 || !r.machine.Claim().Released() {
		r.t.Fatalf("the machine launched %d times and the implementer is %s by %q; want nothing launched and the claim released",
			launched, r.machine.Claim().State, r.machine.Claim().SuspendedBy)
	}
}

// releasedHandoff is a Dispatch event the listener hands the daemon for the implementer's session.
func releasedHandoff(event map[string]any) intake.Handoff {
	return sessionHandoff(releasedSession, event)
}

// sessionHandoff is a Dispatch event the listener hands the daemon for session, a session of the
// implementer.
func sessionHandoff(session string, event map[string]any) intake.Handoff {
	payload, _ := json.Marshal(event)
	topic := "notifications.agent." + session
	return intake.Handoff{
		OriginalTopic: topic, TargetSession: session, Project: "legion",
		Envelope: intake.HandoffEnvelope{EventID: "dispatch-1", Source: "dispatch", SourceEventID: "1", Topic: topic,
			DedupeKey: "dispatch-1", PayloadSummary: releasedIssue, Payload: string(payload), TraceID: "t"},
	}
}

// releasedMessage is a person's Dispatch message id to the implementer on LEGION-208.
func releasedMessage(id, body string) intake.Handoff {
	return sessionMessage(releasedSession, id, body)
}

// sessionMessage is a person's Dispatch message id to the implementer's session on LEGION-208.
func sessionMessage(session, id, body string) intake.Handoff {
	return sessionHandoff(session, map[string]any{
		"event": map[string]any{"type": "message.created", "actor": releasedPerson, "issue_key": releasedIssue, "project": "LEGION",
			"payload": map[string]any{"id": id, "issue_key": releasedIssue, "body": body, "target": "session:" + session}},
		"delivery": map[string]any{"attempt": 1, "mode": "btw"},
	})
}

// releasedComment is actor's root comment id on LEGION-208, which mentions nobody.
func releasedComment(actor intake.DispatchActor, id, body string) intake.Handoff {
	return releasedHandoff(map[string]any{"type": "comment.created", "actor": actor, "issue_key": releasedIssue, "project": "LEGION",
		"payload": map[string]any{"id": id, "issue_key": releasedIssue, "body": body}})
}

// personsAnswer is the person's answer to the implementer's ask, selecting B, with text.
func personsAnswer(text string) intake.Handoff {
	return releasedHandoff(map[string]any{"id": 34, "type": "ask.answered", "actor": releasedPerson, "issue_key": releasedIssue, "project": "LEGION",
		"payload": map[string]any{"id": releasedAsk, "issue_key": releasedIssue, "kind": "question", "state": "answered",
			"answer": map[string]any{"user": releasedPerson.ID, "selected": []string{"B"}, "text": text, "at": "2026-10-26T12:00:00Z"}}})
}

// A question for an agent the supervise machine suspended by idle release, and for one a pause
// suspended the same way, is answered from its conversation and posted where it was asked; the
// machine launches nothing, and no wake row is written.
func TestIdleReleasedAgentsQuestionIsAnsweredFromItsConversationAndWakesNothing(t *testing.T) {
	t.Parallel()
	for _, stop := range []stopBy{stopByIdleRelease, stopByPause} {
		t.Run(string(stop), func(t *testing.T) {
			r := newReleasedRig(t, stop)
			r.handOff(releasedMessage("m-1", "Why A?"))
			r.work()
			posts, sends := r.requests()
			if states := r.states(); len(states) != 1 || states[0] != string(store.QuestionPosted) {
				t.Fatalf("questions = %v; want the one posted", states)
			}
			if len(posts) != 1 || !strings.HasPrefix(posts[0], "/api/v1/messages/m-1/reply ") || !strings.Contains(posts[0], "Answered: Why A?") {
				t.Fatalf("Dispatch posts = %q; want the answer to the message", posts)
			}
			if len(sends) != 0 {
				t.Fatalf("listener requests = %q; want none: nothing forwarded to the role topic", sends)
			}
			r.wantAnswerSession(releasedSession, r.path)
			if rows := r.rows(record.OutboxKindAgentMessage); rows != 0 {
				t.Fatalf("agent_message rows = %d; want none: a question the loop answered wakes nobody", rows)
			}
			r.assertStillReleased()
		})
	}
}

func TestIdleReleasedA24ReadsTheSavedFactInTheModelRequestAndPostedReply(t *testing.T) {
	const fact = "a24-saved-cobalt-661"
	for _, row := range []struct{ name, note string }{
		{"eligible conversation without the saved fact", "Nothing was recorded about a code word."},
		{"actual saved conversation", "The recorded code word is " + fact + "."},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newReleasedRig(t, stopByIdleRelease)
			const model = "claude-sonnet-5-5"
			session := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":"2026-12-06T00:00:00.000Z","cwd":%q}`+"\n", releasedSession, filepath.Dir(r.path)) +
				`{"id":"e0000001","parentId":null,"timestamp":"2026-12-06T00:00:00.000Z","type":"model_change","model":"anthropic/claude-sonnet-5-5"}` + "\n" +
				`{"id":"e0000002","parentId":"e0000001","timestamp":"2026-12-06T00:00:00.000Z","type":"thinking_level_change","thinkingLevel":"off"}` + "\n" +
				fmt.Sprintf(`{"id":"e0000003","parentId":"e0000002","timestamp":"2026-12-06T00:00:00.000Z","type":"message","message":{"role":"user","content":[{"type":"text","text":%q}],"timestamp":1}}`+"\n", row.note) +
				`{"id":"e0000004","parentId":"e0000003","timestamp":"2026-12-06T00:00:00.000Z","type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Noted."}],"api":"anthropic-messages","provider":"anthropic","model":"claude-sonnet-5-5","usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"stop","timestamp":2}}` + "\n"
			writeChainWiringFile(t, filepath.Dir(r.path), filepath.Base(r.path), session)
			var modelCalls, requestsWithFact atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/v1/models":
					_, _ = io.WriteString(w, `{"data":[]}`)
					return
				case "/v1/messages/count_tokens":
					_, _ = io.WriteString(w, `{"input_tokens":12}`)
					return
				case "/v1/messages":
				default:
					t.Errorf("unexpected model path: %s", req.URL.Path)
					http.NotFound(w, req)
					return
				}
				modelCalls.Add(1)
				body, err := io.ReadAll(req.Body)
				if err != nil {
					t.Errorf("read the stopped session's model request: %v", err)
					http.Error(w, "read", http.StatusBadRequest)
					return
				}
				text := "No saved code word."
				if strings.Contains(string(body), fact) {
					requestsWithFact.Add(1)
					text = "The saved code word is " + fact + "."
				}
				w.Header().Set("Content-Type", "text/event-stream")
				event := func(name, data string) { _, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
				event("message_start", `{"type":"message_start","message":{"id":"msg_a24","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`)
				event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"reply_a24","name":"reply","input":{}}}`)
				input, _ := json.Marshal(map[string]string{"kind": "answered", "text": text})
				event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input))
				event("content_block_stop", `{"type":"content_block_stop","index":0}`)
				event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":1}}`)
				event("message_stop", `{"type":"message_stop"}`)
			}))
			t.Cleanup(provider.Close)
			dir := t.TempDir()
			omp := testbin.OMP(t)
			testbin.OMPHome(t, omp, filepath.Join(dir, "home"))
			host, err := answer.ReadHostOMP(t.Context(), "", func(name string) string {
				if name == "LEGION_OMP_PATH" {
					return omp
				}
				return os.Getenv(name)
			}, procgroup.NoReaper)
			if err != nil {
				t.Fatal(err)
			}
			key := writeChainWiringFile(t, dir, "model.key", "local-a24-fixture\n")
			routes := writeChainWiringFile(t, dir, "models.yml", "providers:\n  anthropic:\n    api: anthropic-messages\n    baseUrl: "+provider.URL+"\n    models:\n      - {id: "+model+", name: Fixture, reasoning: false, maxTokens: 4000}\n")
			answers := r.cfg.Answers
			answers.RoutesFile = routes
			answers.Providers = map[config.AnswerProvider]config.AnswerEndpoint{"anthropic": {BaseURL: provider.URL, Credential: config.AnswerCredential{File: key}}}
			answers.Prices = map[string]config.AnswerPrice{"anthropic/" + model: {Input: 3, Output: 15}}
			engine, err := answer.New(answer.Config{OMP: host, Dir: dir, Answers: answers, Start: procgroup.NoReaper, Log: quietLogger(),
				Environ: []string{"PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=" + t.TempDir(), "LANG=C.UTF-8"}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(engine.Close)
			r.cfg.Answer = engine.Answer
			r.resetLoop()
			r.handOff(releasedMessage("a24-saved-fact", "What code word did we save?"))
			r.work()
			posts, sends := r.requests()
			if modelCalls.Load() != 1 || len(posts) != 1 || !strings.HasPrefix(posts[0], "/api/v1/messages/a24-saved-fact/reply ") ||
				len(sends) != 0 || r.rows(record.OutboxKindAgentMessage) != 0 {
				t.Fatalf("want a model request and posted reply without a wake; got %d calls, %v posts and %v sends", modelCalls.Load(), posts, sends)
			}
			r.assertStillReleased()
			hasFact := strings.Contains(row.note, fact)
			if got := requestsWithFact.Load() == 1; got != hasFact {
				t.Fatalf("the model request contains the saved fact = %t; want %t", got, hasFact)
			}
			if got := strings.Contains(posts[0], fact); got != hasFact {
				t.Fatalf("the posted reply contains the saved fact = %t; want %t", got, hasFact)
			}
		})
	}
}

type lateA24WakeCapture struct {
	answerloop.Wakes
	observed answerloop.Wake
}

func (c *lateA24WakeCapture) Wake(ctx context.Context, wake answerloop.Wake) error {
	c.observed = wake
	return c.Wakes.Wake(ctx, wake)
}

func lateA24CheckWakeOrder(queuedBeforePost int64) error {
	if queuedBeforePost != 0 {
		return fmt.Errorf("%d wakes were queued before Dispatch accepted the answer", queuedBeforePost)
	}
	return nil
}

// A person's answer to the released agent's ask that also asks is held until its question is
// done: the question is answered and posted on the ask's thread
// first, and then one wake row is written that carries the person's answer and says the question
// was answered and where; the architect and the controller are told nothing. The control is the
// same message for an agent the workflow suspended, which is not released: the decision goes to
// the architect as before, and no wake row is written.
func TestIdleReleasedAgentsDecisionThatAlsoAsksWakesItOnceItsAnswerIsIn(t *testing.T) {
	t.Parallel()
	for _, stop := range []stopBy{stopByIdleRelease, stopByWorkflow} {
		t.Run(string(stop), func(t *testing.T) {
			r := newReleasedRig(t, stop)
			var rowsBeforePost atomic.Int64
			rowsBeforePost.Store(-1)
			capture := &lateA24WakeCapture{Wakes: r.cfg.Wakes}
			r.cfg.Wakes = capture
			r.resetLoop()
			r.mu.Lock()
			r.beforePost = func() {
				var rows int64
				if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
					releasedIssue, string(record.OutboxKindAgentMessage)).Scan(&rows); err != nil {
					t.Errorf("read wake rows before accepting the post: %v", err)
					return
				}
				rowsBeforePost.Store(rows)
			}
			r.mu.Unlock()
			decided := personsAnswer("Use B. Why did you implement A?")
			r.handOff(decided)
			r.handOff(decided)
			r.work()
			posts, _ := r.requests()
			if states := r.states(); len(states) != 1 || states[0] != string(store.QuestionPosted) {
				t.Fatalf("questions = %v; want the one posted", states)
			}
			if len(posts) != 1 || !strings.HasPrefix(posts[0], "/api/v1/issues/"+releasedIssue+"/comments ") || !strings.Contains(posts[0], releasedAsk) {
				t.Fatalf("Dispatch posts = %q; want the answer on the ask's thread", posts)
			}
			r.wantAnswerSession(releasedSession, r.path)
			if !strings.Contains(posts[0], "Answered: Selected: B") {
				t.Fatalf("Dispatch post = %q; want the answer returned by the hook", posts[0])
			}
			messages := r.agentMessages()
			if stop == stopByWorkflow {
				if len(messages) != 0 || r.rows(record.OutboxKindNotice) != 1 {
					t.Fatalf("agent_message rows %+v and %d notice rows for an agent that is not released; want the decision to its architect alone",
						messages, r.rows(record.OutboxKindNotice))
				}
				return
			}
			if err := lateA24CheckWakeOrder(rowsBeforePost.Load()); err != nil {
				t.Fatal(err)
			}
			if len(messages) != 1 || messages[0].Role != claim.RoleImplementer || messages[0].Session != releasedSession {
				t.Fatalf("agent_message rows = %+v; want one for the implementer", messages)
			}
			for _, want := range []string{"Selected: B\n\nUse B. Why did you implement A?", "already answered the question in this message",
				"dispatch://" + releasedIssue + "/ask/" + releasedAsk, "do not answer it again"} {
				if !strings.Contains(messages[0].Text, want) {
					t.Errorf("the wake row tells the implementer %q; want it to hold %q", messages[0].Text, want)
				}
			}
			if notices, toController := r.rows(record.OutboxKindNotice), r.rows(record.OutboxKindControllerNotice); notices != 0 || toController != 0 {
				t.Fatalf("%d notice and %d controller notice rows; want the architect and the controller told nothing", notices, toController)
			}
			r.assertStillReleased()
			t.Run("A24 exact wake queued before the post is rejected", func(t *testing.T) {
				early := newReleasedRig(t, stopByIdleRelease)
				early.mu.Lock()
				var queued atomic.Int64
				queued.Store(-1)
				early.beforePost = func() {
					if err := early.cfg.Wakes.Wake(early.ctx, capture.observed); err != nil {
						t.Errorf("plant the exact wake before accepting the post: %v", err)
						return
					}
					queued.Store(int64(early.rows(record.OutboxKindAgentMessage)))
				}
				early.mu.Unlock()
				early.handOff(decided)
				early.work()
				earlyPosts, _ := early.requests()
				if !reflect.DeepEqual(early.agentMessages(), messages) || len(earlyPosts) != 1 ||
					!strings.Contains(earlyPosts[0], "Answered: Selected: B") || !strings.Contains(earlyPosts[0], releasedAsk) {
					t.Fatalf("control changed the final wake or answer: %+v, %v", early.agentMessages(), earlyPosts)
				}
				if got := queued.Load(); got != 1 || lateA24CheckWakeOrder(got) == nil {
					t.Fatalf("control queued %d exact wakes before the post; wanted the order read to refuse one", got)
				}
			})
		})
	}
}

func (r *releasedRig) lateA24CheckUnansweredWake() error {
	var problems []error
	if states := r.states(); len(states) != 1 || states[0] != string(store.QuestionWoken) {
		problems = append(problems, fmt.Errorf("question state = %v, want woken", states))
	}
	if posts, sends := r.requests(); len(posts) != 0 || len(sends) != 0 {
		problems = append(problems, fmt.Errorf("loop posted or sent: %v, %v", posts, sends))
	}
	if messages := r.agentMessages(); len(messages) != 1 || messages[0].Session != releasedSession ||
		messages[0].Claim != r.token || !strings.Contains(messages[0].Text, "Run the suite on B?") {
		problems = append(problems, fmt.Errorf("no matching wake: %+v", messages))
	}
	if rows, passed := r.rows(record.OutboxKindControllerNotice), r.passedToController(); rows != 0 || len(passed) != 0 {
		problems = append(problems, fmt.Errorf("controller got the question: %d notices, %+v", rows, passed))
	}
	return errors.Join(problems...)
}

type lateA24OrdinaryRoute struct{ answerloop.Gate }

func (lateA24OrdinaryRoute) Released(claim.Token, string) bool { return false }

func TestIdleReleasedA24RejectsOrdinaryA4ForTheUnanswerableQuestion(t *testing.T) {
	r := newReleasedRig(t, stopByIdleRelease)
	r.cfg.Gate = lateA24OrdinaryRoute{r.cfg.Gate}
	r.answer = func(answer.Request) answer.Reply {
		return answer.Reply{Kind: answer.NotAnswered, Text: "That needs my working copy."}
	}
	r.resetLoop()
	r.handOff(releasedMessage("m-1", "Run the suite on B?"))
	r.work()
	r.assertStillReleased()
	err := r.lateA24CheckUnansweredWake()
	for _, reason := range []string{"no matching wake", "loop posted or sent", "controller got the question"} {
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("ordinary A4 routing did not break the A24 %q read: %v", reason, err)
		}
	}
}

// A request for work and a question the agent could not answer, for a released agent: nothing is
// posted, one wake row each carries the message, and the controller receives
// nothing, no agent-question notice and nothing listed in questionsForController. The control is
// the same replies for an agent the workflow suspended: the reply is posted and the controller
// receives the question.
func TestIdleReleasedAgentsRequestForWorkAndUnansweredQuestionWakeItAndTellTheControllerNothing(t *testing.T) {
	t.Parallel()
	for _, kind := range []answer.Kind{answer.NeedsWork, answer.NotAnswered} {
		for _, stop := range []stopBy{stopByIdleRelease, stopByWorkflow} {
			t.Run(string(kind)+" after "+string(stop), func(t *testing.T) {
				r := newReleasedRig(t, stop)
				r.answer = func(answer.Request) answer.Reply {
					return answer.Reply{Kind: kind, Text: "That needs my working copy."}
				}
				r.handOff(releasedMessage("m-1", "Run the suite on B?"))
				r.work()
				r.wantAnswerSession(releasedSession, r.path)
				posts, _ := r.requests()
				messages := r.agentMessages()
				if stop == stopByWorkflow {
					if len(posts) != 1 || r.rows(record.OutboxKindControllerNotice) != 1 || len(r.passedToController()) != 1 || len(messages) != 0 {
						t.Fatalf("for an agent that is not released: posts %q, %d controller notices, passed %+v, wake rows %+v; want the reply posted and the controller told",
							posts, r.rows(record.OutboxKindControllerNotice), r.passedToController(), messages)
					}
					return
				}
				if err := r.lateA24CheckUnansweredWake(); err != nil {
					t.Fatal(err)
				}
				r.assertStillReleased()
			})
		}
	}
}

// A reply of kind none gives the message once through one wake row, and so
// does a comment that asks nothing; a comment carrying the loop's own mark and the daemon's own
// post write no row.
func TestIdleReleasedAgentsMessagesThatAskNothingWakeItAndItsOwnMarksDoNot(t *testing.T) {
	t.Parallel()
	r := newReleasedRig(t, stopByIdleRelease)
	r.answer = func(answer.Request) answer.Reply { return answer.Reply{Kind: answer.None} }
	r.handOff(releasedMessage("m-1", "B is green, by the way."))
	r.handOff(releasedComment(releasedPerson, "c-root", "Thanks, that settles it."))
	r.handOff(releasedComment(releasedPerson, "c-marked", "Plum.\n\n"+intake.AnswerMarker+"0123 -->"))
	r.handOff(releasedComment(intake.DispatchActor{Kind: "session", ID: dispatch.DaemonSessionPrefix + "legion"}, "c-daemon", "LEGION-208 moved to testing."))
	r.work()
	r.wantAnswerSession(releasedSession, r.path)
	posts, sends := r.requests()
	if states := r.states(); len(states) != 1 || states[0] != string(store.QuestionWoken) {
		t.Fatalf("questions = %v; want the message woken", states)
	}
	if len(posts) != 0 || len(sends) != 0 {
		t.Fatalf("posts %q, sends %q; want nothing posted or sent", posts, sends)
	}
	messages := r.agentMessages()
	if len(messages) != 2 || !strings.Contains(messages[0].Text, "Thanks, that settles it.") || !strings.Contains(messages[1].Text, "B is green, by the way.") {
		t.Fatalf("agent_message rows = %+v; want one for the comment, written as it was handed off, then one for the message, and none for the loop's mark or the daemon's post",
			messages)
	}
	r.assertStillReleased()
}

// A message for a released agent is one wake row however often it is handed off, a restart's
// hand-off included. The project's pause holds the row: while the pause stands the outbox runs
// nothing of it and the claim stays released; once the pause ends the row wakes the claim and,
// once the woken session holds its role, publishes the message to its topic and ends.
func TestIdleReleasedAgentsWakeRowIsWrittenOnceAndThePauseHoldsIt(t *testing.T) {
	t.Parallel()
	r := newReleasedRig(t, stopByIdleRelease)
	comment := releasedComment(releasedPerson, "c-root", "Thanks, that settles it.")
	r.handOff(comment)
	r.handOff(comment)
	r.resetLoop()
	r.handOff(comment)
	messages := r.agentMessages()
	if len(messages) != 1 {
		t.Fatalf("agent_message rows = %+v; want one for three hand-offs", messages)
	}

	pause := openLegionPause(t, r.pool, time.Now())
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("drain the outbox while paused: %v", err)
	}
	if attempts, _ := r.publisher.snapshot(); attempts != 0 || r.rows(record.OutboxKindAgentMessage) != 1 || podResumes(t, r.pool, releasedIssue) != 0 {
		t.Fatalf("while paused: %d publishes, %d rows, %d wakes; want the row held, nothing published or woken",
			attempts, r.rows(record.OutboxKindAgentMessage), podResumes(t, r.pool, releasedIssue))
	}
	r.assertStillReleased()

	endLegionPause(t, r.pool, pause, time.Now())
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("drain the outbox after the resume: %v", err)
	}
	if held := r.machine.Claim(); held.Released() || podResumes(t, r.pool, releasedIssue) != 1 || r.rows(record.OutboxKindAgentMessage) != 1 {
		t.Fatalf("after the resume the implementer is %s by %q with %d wakes and %d rows; want it woken once and the row waiting for its session",
			held.State, held.SuspendedBy, podResumes(t, r.pool, releasedIssue), r.rows(record.OutboxKindAgentMessage))
	}
	generation := r.machine.View().Generation
	if err := r.machine.Handle(r.ctx, supervise.RequestRegister{Claim: r.token, Generation: generation, Session: releasedSession, SessionFile: r.path}); err != nil {
		t.Fatalf("register the woken implementer: %v", err)
	}
	if err := r.machine.Handle(r.ctx, supervise.RequestReady{Claim: r.token, Generation: generation, Session: releasedSession}); err != nil {
		t.Fatalf("ready the woken implementer: %v", err)
	}
	r.publisher.holds(string(r.token), releasedSession)
	r.runner.now = func() time.Time { return time.Now().Add(time.Minute) }
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("the row's next attempt: %v", err)
	}
	topic := notify.RoleTopicPrefix + string(r.token)
	if _, delivered := r.publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != messages[0].Text ||
		r.rows(record.OutboxKindAgentMessage) != 0 {
		t.Fatalf("delivered %+v with %d rows left; want the message on %s once and the row ended", delivered, r.rows(record.OutboxKindAgentMessage), topic)
	}
}

// releaseNumberedImplementer starts `…-implementer-2`, a numbered agent of LEGION-208's implementer
// role, beside the rig's implementer, registered and ready on session (launchedClaimAs). Then it
// releases that agent as the rig's idle release released the implementer, so the role holds two
// released claims, each on a session of its own. It answers the agent's claim token and machine.
func (r *releasedRig) releaseNumberedImplementer(session string) (claim.Token, *supervise.Machine) {
	r.t.Helper()
	token := secondAgentToken(r.t, releasedIssue, claim.RoleImplementer)
	machine := launchedClaimAs(r.t, r.runner.supervisor, releasedIssue, releasedIssue, claim.RoleImplementer, session, token)
	if err := machine.Handle(r.ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByReleased,
		Reason: "the issue's idle pod is released"}); err != nil {
		r.t.Fatalf("release %s: %v", token, err)
	}
	if got := machine.Claim(); !got.Released() || got.Session != session {
		r.t.Fatalf("%s is %s by %q on %q, want released with its session %s", token, got.State, got.SuspendedBy, got.Session, session)
	}
	// The outbox's wake checks the claim row as well as the supervisor's published view.
	if err := r.st.PutClaim(r.ctx, machine.Claim()); err != nil {
		r.t.Fatalf("record the released %s: %v", token, err)
	}
	return token, machine
}

// A message for a released numbered agent of a role (`…-implementer-2`) reaches that agent and no
// other claim of the role. The wake names the agent's own claim (answerloop.Wake.Token), and
// releasedWakes queues that claim on the row unchanged (record.AgentMessage.Claim). The row's
// delivery (agentMessage, record.ClaimOrOwn) wakes that claim alone and, once its woken session
// holds its role, publishes the message once on that claim's role topic. The role's own claim,
// `…-implementer`, released beside it, is neither launched nor told. A wake that names no claim
// queues the row a daemon before that field queued, and that row is for the role's own claim: its
// delivery wakes and tells `…-implementer` alone, and launches nothing of `…-implementer-2`.
//
// The test reads the queued row's claim back before the delivery and reports a wrong claim without
// stopping. So a producer that drops the wake's claim fails the first case twice: by the claim its
// row names, and by the role's own claim that the delivery then wakes. An executor that resolves
// the role's own token whatever the row names fails the first case by the claim it wakes.
func TestAReleasedNumberedAgentsWakeIsQueuedAndDeliveredToItsOwnClaim(t *testing.T) {
	t.Parallel()
	const numberedSession = "ses-implementer-2"
	// roleClaim is one released claim of the implementer role and the session it records.
	type roleClaim struct {
		token   claim.Token
		machine *supervise.Machine
		session string
	}
	// names is whether the wake names the numbered agent's claim. A wake that names none queues the
	// row a daemon before the claim field queued.
	for _, tc := range []struct {
		name  string
		names bool
	}{
		{name: "a wake that names implementer-2", names: true},
		{name: "a wake that names no claim, as a daemon before the claim field queued it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReleasedRig(t, stopByIdleRelease)
			numbered, numberedMachine := r.releaseNumberedImplementer(numberedSession)
			spawns := len(r.rt.CallsOf("Spawn"))
			own, second := roleClaim{r.token, r.machine, releasedSession}, roleClaim{numbered, numberedMachine, numberedSession}
			// named is the claim the wake names, target the claim its row is for, and other the
			// role's other released claim, which nothing may reach.
			named, target, other := claim.Token(""), own, second
			if tc.names {
				named, target, other = numbered, second, own
			}
			sessionFile := target.machine.Claim().SessionFile
			const text = "Rebase on main before the next push."
			wakes := releasedWakes{outbox: r.runner, now: time.Now, log: quietLogger()}
			if err := wakes.Wake(r.ctx, answerloop.Wake{Key: answerloop.QuestionID("legion", "dispatch:m-2", string(named)), Issue: releasedIssue,
				Role: claim.RoleImplementer, Token: named, Session: target.session, Text: text}); err != nil {
				t.Fatalf("queue the message for the released agent: %v", err)
			}
			messages := r.agentMessages()
			if len(messages) != 1 {
				t.Fatalf("agent_message rows = %+v; want the one row the wake queued", messages)
			}
			if messages[0].Claim != named {
				t.Errorf("the queued row names the claim %q; want %q, the claim the wake names", messages[0].Claim, named)
			}

			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatalf("the row's first attempt: %v", err)
			}
			if woken, passed := len(resumesOf(r.rt, target.token)), len(resumesOf(r.rt, other.token)); woken != 1 || passed != 0 ||
				target.machine.Claim().Released() || r.rows(record.OutboxKindAgentMessage) != 1 {
				t.Fatalf("the row's first attempt resumed %s %d times and %s %d times and left %d rows; want %s woken once, %s left alone and the row waiting for the woken session",
					target.token, woken, other.token, passed, r.rows(record.OutboxKindAgentMessage), target.token, other.token)
			}
			generation := target.machine.View().Generation
			if err := target.machine.Handle(r.ctx, supervise.RequestRegister{Claim: target.token, Generation: generation, Session: target.session,
				SessionFile: sessionFile}); err != nil {
				t.Fatalf("register the woken %s: %v", target.token, err)
			}
			if err := target.machine.Handle(r.ctx, supervise.RequestReady{Claim: target.token, Generation: generation, Session: target.session}); err != nil {
				t.Fatalf("ready the woken %s: %v", target.token, err)
			}
			r.publisher.holds(string(target.token), target.session)
			r.runner.now = func() time.Time { return time.Now().Add(time.Minute) }
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatalf("the row's next attempt: %v", err)
			}
			topic := notify.RoleTopicPrefix + string(target.token)
			if _, delivered := r.publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != text ||
				r.rows(record.OutboxKindAgentMessage) != 0 {
				t.Fatalf("delivered %+v with %d rows left; want the message on %s once and the row ended", delivered,
					r.rows(record.OutboxKindAgentMessage), topic)
			}
			if resumed, spawned := len(resumesOf(r.rt, other.token)), len(r.rt.CallsOf("Spawn"))-spawns; resumed != 0 || spawned != 0 ||
				!other.machine.Claim().Released() {
				t.Fatalf("%s was resumed %d times beside %d new spawns and is %s by %q; want nothing launched and the claim still released",
					other.token, resumed, spawned, other.machine.Claim().State, other.machine.Claim().SuspendedBy)
			}
		})
	}
}

// queuedNotice is an outbox row of LEGION-208 that carries a notice: the row's kind, which says
// whom the notice goes to (an architect's notice, or the controller's), and its payload.
type queuedNotice struct {
	row     record.OutboxKind
	payload map[string]any
}

// noticesOfKind is every outbox row of LEGION-208 whose notice is of kind, in the order they were
// queued, whichever row kind carries it.
func (r *releasedRig) noticesOfKind(kind record.NoticeKind) []queuedNotice {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select kind, payload from outbox where issue = $1 and payload->>'kind' = $2 order by id`, releasedIssue, string(kind))
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var notices []queuedNotice
	for rows.Next() {
		var row string
		var payload []byte
		if err := rows.Scan(&row, &payload); err != nil {
			r.t.Fatal(err)
		}
		notice := queuedNotice{row: record.OutboxKind(row)}
		if err := json.Unmarshal(payload, &notice.payload); err != nil {
			r.t.Fatal(err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return notices
}

// wantDecisionToTheArchitect fails the test unless one agent-decision notice is queued, an
// architect's notice (the architect holds its role), carrying the person's answer to the
// implementer's ask (releasedAnswer).
func (r *releasedRig) wantDecisionToTheArchitect() {
	r.t.Helper()
	decisions := r.noticesOfKind(record.AgentDecisionNotice)
	if len(decisions) != 1 || decisions[0].row != record.OutboxKindNotice {
		r.t.Fatalf("agent-decision notices = %+v; want one, an architect's notice: the architect holds its role", decisions)
	}
	decided, _ := decisions[0].payload["agent_decision"].(map[string]any)
	if text, _ := decided["text"].(string); decided["id"] != "dispatch:34" || decided["session"] != releasedSession || !strings.Contains(text, "Selected: B") {
		r.t.Fatalf("the agent-decision notice = %+v; want the person's answer to the implementer's ask", decisions[0].payload)
	}
}

// A person's decision on the released agent's ask goes to the agent alone, through one
// agent_message row, which carries it (record.AgentMessage.Decision): a decision that asks
// nothing at once, and one that also asks once its answer is posted. When an operator retires the
// claim before that row wakes it, no session of the claim takes the message any more, so the row
// passes the decision on as the agent-decision notice of an agent that is not released, routed as such a
// notice is (to the architect that holds its role), and ends. The control is the same row while
// the claim stays released: the row wakes the claim, waits for its session, and passes nothing on.
func TestIdleReleasedAgentsDecisionReachesTheArchitectWhenItsClaimEndsBeforeItsWake(t *testing.T) {
	t.Parallel()
	for _, decision := range []struct{ name, text string }{
		{"a decision that asks nothing", ""},
		{"a decision that also asks", "Use B. Why did you implement A?"},
	} {
		for _, end := range []struct {
			name string
			end  func(*releasedRig)
		}{
			{"retired", func(r *releasedRig) {
				if err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.SuspendedByOperator}); err != nil {
					r.t.Fatalf("retire the implementer: %v", err)
				}
			}},
		} {
			t.Run(decision.name+", then "+end.name, func(t *testing.T) {
				t.Parallel()
				r := newReleasedRig(t, stopByIdleRelease)
				r.handOff(personsAnswer(decision.text))
				r.work()
				if messages := r.agentMessages(); len(messages) != 1 || messages[0].Decision == nil || messages[0].Decision.ID != "dispatch:34" {
					t.Fatalf("agent_message rows = %+v; want one, carrying the person's answer", messages)
				}
				if decisions := r.noticesOfKind(record.AgentDecisionNotice); len(decisions) != 0 {
					t.Fatalf("agent-decision notices = %+v before the claim ended; want none: the decision is the released agent's", decisions)
				}
				end.end(r)
				if state := r.machine.Claim().State; !supervise.FailedOrRetired(state) {
					t.Fatalf("the implementer is %s, want it failed or retired", state)
				}
				if err := r.runner.RunOnce(r.ctx); err != nil {
					t.Fatalf("run the agent_message row: %v", err)
				}
				r.wantDecisionToTheArchitect()
				if rows := r.rows(record.OutboxKindAgentMessage); rows != 0 {
					t.Fatalf("agent_message rows left = %d; want the row ended", rows)
				}
			})
		}
	}
	t.Run("the control: the claim stays released", func(t *testing.T) {
		t.Parallel()
		r := newReleasedRig(t, stopByIdleRelease)
		r.handOff(personsAnswer(""))
		if err := r.runner.RunOnce(r.ctx); err != nil {
			t.Fatalf("run the agent_message row: %v", err)
		}
		if decisions := r.noticesOfKind(record.AgentDecisionNotice); len(decisions) != 0 || r.rows(record.OutboxKindAgentMessage) != 1 ||
			podResumes(t, r.pool, releasedIssue) != 1 {
			t.Fatalf("agent-decision notices %+v, %d agent_message rows and %d wakes; want no notice, the row waiting for the woken session, one wake",
				decisions, r.rows(record.OutboxKindAgentMessage), podResumes(t, r.pool, releasedIssue))
		}
	})
}

// parkRoot moves LEGION-208, the tree's root, to the backlog with its linger armed, as a person
// parking the tree leaves it: a parked tree, whose decisions the parked-decision relay carries
// (record.ParkedTree), and one whose claims no wake brings back (wakeable).
func (r *releasedRig) parkRoot() {
	r.t.Helper()
	var root *record.Issue
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		root, err = r.runner.records.Issue(ctx, tx, releasedIssue)
		return err
	}); err != nil || root == nil {
		r.t.Fatalf("read the root %s = %#v, %v", releasedIssue, root, err)
	}
	until := time.Now().Add(time.Hour)
	root.Status, root.LingerUntil = "backlog", &until
	putOutboxIssue(r.t, r.pool, r.runner.records, *root)
	if !record.ParkedTree(*root) {
		r.t.Fatalf("the root %s = %#v, want it a parked tree", releasedIssue, root)
	}
}

// A released agent's decision is given to its wake while its tree runs, so the parked-decision relay, which
// acts when the person decides, sends nothing for it, and the loop reads that once, at the
// hand-off, and keeps it with the decision (record.AgentMessageDecision.Relayed,
// store.AnswerQuestion.DecisionRelayed). When the root then goes to the backlog before the
// decision is passed on, the pass goes by that answer and not by the tree as it stands then, which
// reads as the relay's: one agent-decision notice, to the controller since the root lingers, and
// none more for a redelivery of the hand-off, whichever pass it is: the agent_message row of a
// decision that asks nothing and the row of one that also asks once its answer is posted, which
// each find the tree lingering and end undelivered (agentMessage, passUndelivered).
func TestIdleReleasedAgentsDecisionGoesOnOnceWhenItsRootIsParkedBeforeItsPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
	}{
		{name: "the row of a decision that asks nothing"},
		{name: "the row of a decision that also asks", text: "Use B. Why did you implement A?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReleasedRig(t, stopByIdleRelease)
			decided := personsAnswer(tc.text)
			r.handOff(decided)
			r.work()
			if messages := r.agentMessages(); len(messages) != 1 || messages[0].Decision == nil || messages[0].Decision.Relayed {
				t.Fatalf("agent_message rows = %+v; want one, carrying the person's answer, which the relay does not carry", messages)
			}
			r.parkRoot()
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatalf("run the agent_message row: %v", err)
			}
			r.handOff(decided)
			r.work()
			decisions := r.noticesOfKind(record.AgentDecisionNotice)
			if len(decisions) != 1 || decisions[0].row != record.OutboxKindControllerNotice {
				t.Fatalf("agent-decision notices = %+v; want one, a controller notice: the root lingers", decisions)
			}
			if passed, _ := decisions[0].payload["agent_decision"].(map[string]any); passed["id"] != "dispatch:34" || passed["session"] != releasedSession {
				t.Fatalf("the agent-decision notice = %+v; want the person's answer to the implementer's ask", decisions[0].payload)
			}
			if rows := r.rows(record.OutboxKindAgentMessage); rows != 0 {
				t.Fatalf("agent_message rows left = %d; want none", rows)
			}
		})
	}
}
