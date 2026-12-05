package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + releasedIssue}, nil
		},
	}
	r := &releasedRig{t: t, ctx: ctx, pool: pool, st: st, rt: rt, runner: runner, publisher: publisher,
		token: mustClaimToken(t, releasedIssue, claim.RoleImplementer), pause: pauses}
	r.answer = func(req answer.Request) answer.Reply {
		return answer.Reply{Kind: answer.Answered, Text: "Answered: " + req.Question.Text}
	}

	if _, _, err := sup.Create(ctx, supervise.Claim{Token: mustClaimToken(t, releasedIssue, claim.RoleArchitect), Project: "legion",
		Tree: releasedIssue, Issue: releasedIssue, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateIdle, Session: "ses-architect"}, ""); err != nil {
		t.Fatalf("create the architect's claim: %v", err)
	}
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
	r.path = filepath.Join(t.TempDir(), releasedSession+".jsonl")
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

	// The gate reads the supervisor the outbox runs against, which holdForCyberPolicy's restart
	// replaces.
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

// roleHandoff is the architect's Envoy message id to token's role, which the listener hands the
// daemon while no live session holds the role, targeted at the role's newest session it knows,
// session: the loop answers it from the role's newest conversation (answerloop's conversationFor).
func roleHandoff(token claim.Token, session, id, text string) intake.Handoff {
	topic := notify.RoleTopicPrefix + string(token)
	return intake.Handoff{
		OriginalTopic: topic, TargetSession: session, RoleToken: string(token), Project: "legion",
		Envelope: intake.HandoffEnvelope{EventID: id, Source: "agent", SourceEventID: id, SourceSession: "ses-architect", Topic: topic,
			DedupeKey: "agent.ses-architect." + id, PayloadSummary: text, TraceID: "t"},
	}
}

// releasedComment is actor's root comment id on LEGION-208, which mentions nobody.
func releasedComment(actor intake.DispatchActor, id, body string) intake.Handoff {
	return releasedHandoff(map[string]any{"type": "comment.created", "actor": actor, "issue_key": releasedIssue, "project": "LEGION",
		"payload": map[string]any{"id": id, "issue_key": releasedIssue, "body": body}})
}

// releasedAnswer is the person's answer to the implementer's ask, selecting B, with text.
func releasedAnswer(text string) intake.Handoff {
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
			decided := releasedAnswer("Use B. Why did you implement A?")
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
			if got := rowsBeforePost.Load(); got != 0 {
				t.Fatalf("agent_message rows before Dispatch accepted the post = %d; want none", got)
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
		})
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
				posts, sends := r.requests()
				messages := r.agentMessages()
				if stop == stopByWorkflow {
					if len(posts) != 1 || r.rows(record.OutboxKindControllerNotice) != 1 || len(r.passedToController()) != 1 || len(messages) != 0 {
						t.Fatalf("for an agent that is not released: posts %q, %d controller notices, passed %+v, wake rows %+v; want the reply posted and the controller told",
							posts, r.rows(record.OutboxKindControllerNotice), r.passedToController(), messages)
					}
					return
				}
				if states := r.states(); len(states) != 1 || states[0] != string(store.QuestionWoken) {
					t.Fatalf("questions = %v; want the one woken", states)
				}
				if len(posts) != 0 || len(sends) != 0 {
					t.Fatalf("posts %q, sends %q; want nothing posted or sent", posts, sends)
				}
				if len(messages) != 1 || !strings.Contains(messages[0].Text, "Run the suite on B?") {
					t.Fatalf("agent_message rows = %+v; want one carrying the message", messages)
				}
				if rows, passed := r.rows(record.OutboxKindControllerNotice), r.passedToController(); rows != 0 || len(passed) != 0 {
					t.Fatalf("%d controller notices, %+v passed to the controller; want nothing", rows, passed)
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

// holdForCyberPolicy has the released implementer woken, as a wake row resumes it
// (supervise.RequestRuleResume), registered and ready on its session, and failed by a turn its
// plugin reports the provider refused with a 400 that cannot clear. It then holds the claim as a
// daemon before main's #6963 left a claim after OpenAI's cyber-policy refusal, which this daemon
// still honours: the store takes the claim failed under supervise.CauseCyberPolicy, with that
// daemon's sentence, on its session (heldForCyberPolicy), and the daemon's supervisor starts again
// over the store, as the boot restores a claim (supervisor.restore), so the claim's machine and
// the view the answer gate reads hold it (supervise.Claim.HeldForCyberPolicy). Since #6963 that
// refusal fails no claim (supervise's classifyProviderError); supervise's own holdForCyberPolicy
// builds the hold the same way.
func (r *releasedRig) holdForCyberPolicy() {
	r.t.Helper()
	if err := r.machine.Handle(r.ctx, supervise.RequestRuleResume{Claim: r.token, Reason: "a wake for a delivery the daemon holds for the implementer"}); err != nil {
		r.t.Fatalf("wake the implementer: %v", err)
	}
	generation := r.machine.Claim().Generation
	for _, request := range []supervise.Event{
		supervise.RequestRegister{Claim: r.token, Generation: generation, Session: releasedSession, SessionFile: r.path},
		supervise.RequestReady{Claim: r.token, Generation: generation, Session: releasedSession},
		supervise.RequestTurnOutcome{Claim: r.token, Generation: generation, Sequence: 1, Refused: true, HTTPStatus: 400,
			Message: "400 the provider refused the reminder's turn", Unprompted: true},
	} {
		if err := r.machine.Handle(r.ctx, request); err != nil {
			r.t.Fatalf("%T of the woken implementer: %v", request, err)
		}
	}
	old := r.runner.supervisor
	claims, ok := old.deps.Store.(*outboxClaimStore)
	if !ok {
		r.t.Fatalf("the rig's claim store is %T, want the outbox's fake", old.deps.Store)
	}
	failed, found, err := claims.ReadClaim(r.ctx, r.token)
	if err != nil || !found || failed.State != supervise.StateFailed || failed.FailureCause != supervise.CauseProviderError ||
		failed.Session != releasedSession {
		r.t.Fatalf("the stored implementer is %s (%q) on %q (found %t, %v), want it failed for a provider error on its session",
			failed.State, failed.FailureCause, failed.Session, found, err)
	}
	held := heldForCyberPolicy(failed)
	held.Generation, held.Session, held.SessionFile = failed.Generation, failed.Session, failed.SessionFile
	if err := claims.PutClaim(r.ctx, held); err != nil {
		r.t.Fatalf("store the implementer held for cyber policy: %v", err)
	}

	// The supervisor stops and starts again: a supervisor of its own, with the same dependencies
	// and a connection set of its own, restores the architect's and the implementer's claims as the
	// store reads them back, and the outbox and the answer gate read it from here on.
	var stored []supervise.Claim
	for _, token := range []claim.Token{mustClaimToken(r.t, releasedIssue, claim.RoleArchitect), r.token} {
		c, found, err := claims.ReadClaim(r.ctx, token)
		if err != nil || !found {
			r.t.Fatalf("read the stored claim %s (found %t): %v", token, found, err)
		}
		stored = append(stored, c)
	}
	deps := old.deps
	old.stop()
	sup := newSupervisor(context.Background(), nil, "legion", r.t.TempDir(), quietLogger())
	deps.Conns = fake.NewConns()
	sup.deps = deps
	r.t.Cleanup(sup.stop)
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	machine, found := sup.Machine(r.token)
	if !found {
		r.t.Fatal("the restarted supervisor holds no implementer claim")
	}
	r.runner.supervisor, r.machine = sup, machine
	if held := r.machine.View(); !held.HeldForCyberPolicy() || held.Session != releasedSession {
		r.t.Fatalf("the implementer is %s (%q) on %q, want it held for cyber policy on its session", held.State, held.FailureCause, held.Session)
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

// A person's answer to the released agent's ask that also asks is held on its question for the
// agent's wake. When the claim is woken, runs, and is held for cyber policy before the loop takes
// the question — as a daemon before main's #6963 left a claim after OpenAI's cyber-policy
// refusal, which this daemon still honours (holdForCyberPolicy) — no model is called and nothing
// wakes the agent: no start of the daemon's own launches a held claim's agent. The decision is
// queued as the agent-decision notice it would have been for an agent that was not released,
// routed as such a notice is (to the architect that holds its role), and the question goes to the
// controller as an agent-question notice with the reason held_for_cyber_policy. The control is
// TestIdleReleasedAgentsDecisionThatAlsoAsksWakesItOnceItsAnswerIsIn: the same answer for a
// released claim that is not held is answered and given through one wake row.
func TestIdleReleasedAgentsDecisionReachesTheArchitectOnceItsClaimIsHeldForCyberPolicy(t *testing.T) {
	t.Parallel()
	r := newReleasedRig(t, stopByIdleRelease)
	r.handOff(releasedAnswer("Use B. Why did you implement A?"))
	r.holdForCyberPolicy()
	r.work()

	if states := r.states(); len(r.answered) != 0 || len(states) != 1 || states[0] != string(store.QuestionPassedOn) {
		t.Fatalf("questions = %v after %d Answer calls; want the one passed on with no call", states, len(r.answered))
	}
	r.wantDecisionToTheArchitect()
	questions := r.noticesOfKind(record.AgentQuestionNotice)
	if len(questions) != 1 || questions[0].row != record.OutboxKindControllerNotice ||
		questions[0].payload["reason"] != string(answerloop.ReasonHeldForCyberPolicy) {
		t.Fatalf("agent-question notices = %+v; want one controller notice with the reason %s", questions, answerloop.ReasonHeldForCyberPolicy)
	}
	if messages := r.agentMessages(); len(messages) != 0 {
		t.Fatalf("agent_message rows = %+v; want none for a held claim", messages)
	}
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
// nothing at once, and one that also asks once its answer is posted. When the claim fails or
// retires before that row wakes it — held for cyber policy as a daemon before main's #6963 left a
// claim after OpenAI's cyber-policy refusal, which this daemon still honours, or retired by an
// operator's stop — no session of the claim takes the message any more, so the row passes the
// decision on as the agent-decision notice of an agent that is not released, routed as such a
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
			{"held for cyber policy", (*releasedRig).holdForCyberPolicy},
			{"retired", func(r *releasedRig) {
				if err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.SuspendedByOperator}); err != nil {
					r.t.Fatalf("retire the implementer: %v", err)
				}
			}},
		} {
			t.Run(decision.name+", then "+end.name, func(t *testing.T) {
				t.Parallel()
				r := newReleasedRig(t, stopByIdleRelease)
				r.handOff(releasedAnswer(decision.text))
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
		r.handOff(releasedAnswer(""))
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
// decision that asks nothing, the row of one that also asks once its answer is posted, which
// each find the tree lingering and end undelivered (agentMessage, passUndelivered), and the
// loop's own pass of a decision held on its question when the claim is held for cyber policy
// before the loop takes it (answerloop's passHeld), as a daemon before main's #6963 left a claim
// after OpenAI's cyber-policy refusal, which this daemon still honours. Asked of the relay at the
// pass, each decision reached nobody.
func TestIdleReleasedAgentsDecisionGoesOnOnceWhenItsRootIsParkedBeforeItsPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		// held holds the claim for cyber policy, as a daemon before main's #6963 left it, before
		// the loop takes the question.
		held bool
	}{
		{name: "the row of a decision that asks nothing"},
		{name: "the row of a decision that also asks", text: "Use B. Why did you implement A?"},
		{name: "a decision held on its question when the claim is held", text: "Use B. Why did you implement A?", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReleasedRig(t, stopByIdleRelease)
			decided := releasedAnswer(tc.text)
			r.handOff(decided)
			if tc.held {
				r.holdForCyberPolicy()
			} else {
				r.work()
				if messages := r.agentMessages(); len(messages) != 1 || messages[0].Decision == nil || messages[0].Decision.Relayed {
					t.Fatalf("agent_message rows = %+v; want one, carrying the person's answer, which the relay does not carry", messages)
				}
			}
			r.parkRoot()
			if tc.held {
				r.work()
			} else if err := r.runner.RunOnce(r.ctx); err != nil {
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

// A session whose content OpenAI refused for cyber policy stays held after the retry that ends
// its claim's hold (supervise.Claim.CyberPolicySessions). The claim is held as a daemon before
// main's #6963 left a claim after that refusal, which this daemon still honours
// (holdForCyberPolicy). The held phase's retry, which the architect decided, starts the
// implementer in a new session, and the refused session's conversation stays in the daemon's
// history under the same token. A person's message to that session, and the architect's message
// to the role before the new session registers, which the loop answers from the role's newest
// conversation, the refused one, call no model: each goes to the controller as
// held_for_cyber_policy, and the refused conversation is not written. The control is a message to
// the new session once it registered and the daemon released it: it is answered from that
// conversation.
func TestACyberPolicyHeldSessionCallsNoModelAfterTheRetryThatStartsANewOne(t *testing.T) {
	t.Parallel()
	r := newReleasedRig(t, stopByIdleRelease)
	r.holdForCyberPolicy()
	if err := r.machine.Handle(r.ctx, supervise.RequestRetry{Claim: r.token, Decided: true}); err != nil {
		t.Fatalf("the held phase's retry: %v", err)
	}
	if retried := r.machine.Claim(); retried.HeldForCyberPolicy() || retried.Session != "" || retried.Abandoned.Session != releasedSession {
		t.Fatalf("the retried implementer is %s (%q) on %q, abandoned %q; want it held no more, launching a new session, %q left behind",
			retried.State, retried.FailureCause, retried.Session, retried.Abandoned.Session, releasedSession)
	}

	r.handOff(releasedMessage("m-old", "Why did you implement A?"))
	r.handOff(roleHandoff(r.token, releasedSession, "evt-role", "Which fruit did you test?"))
	r.work()
	if states := r.states(); len(r.answered) != 0 || len(states) != 2 || states[0] != string(store.QuestionPassedOn) || states[1] != string(store.QuestionPassedOn) {
		t.Fatalf("questions = %v after %d Answer calls; want both passed on with no call", states, len(r.answered))
	}
	questions := r.noticesOfKind(record.AgentQuestionNotice)
	if len(questions) != 2 {
		t.Fatalf("agent-question notices = %+v; want two", questions)
	}
	for _, question := range questions {
		if question.row != record.OutboxKindControllerNotice || question.payload["reason"] != string(answerloop.ReasonHeldForCyberPolicy) {
			t.Fatalf("agent-question notices = %+v; want each a controller notice with the reason %s", questions, answerloop.ReasonHeldForCyberPolicy)
		}
	}

	const newSession = "ses-implementer-new"
	newPath := filepath.Join(t.TempDir(), newSession+".jsonl")
	if err := os.WriteFile(newPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	generation := r.machine.Claim().Generation
	for _, request := range []supervise.Event{
		supervise.RequestRegister{Claim: r.token, Generation: generation, Session: newSession, SessionFile: newPath},
		supervise.RequestReady{Claim: r.token, Generation: generation, Session: newSession},
		supervise.RequestSuspend{Claim: r.token, By: supervise.SuspendedByReleased, Reason: "the issue's idle pod is released"},
	} {
		if err := r.machine.Handle(r.ctx, request); err != nil {
			t.Fatalf("%T of the new session: %v", request, err)
		}
	}
	now := time.Now().UTC()
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{Session: newSession, Project: "legion", Issue: releasedIssue,
		Role: claim.RoleImplementer, Token: r.token, Harness: runtime.BackendOmp, Location: newPath, StartedAt: now, RecordedAt: now}); err != nil {
		t.Fatal(err)
	}
	r.handOff(sessionMessage(newSession, "m-new", "Why did you implement B?"))
	r.work()
	if states := r.states(); len(states) != 3 || states[2] != string(store.QuestionPosted) {
		t.Fatalf("after the new session's question: questions = %v; want the new question posted", states)
	}
	r.wantAnswerSession(newSession, newPath)
}
