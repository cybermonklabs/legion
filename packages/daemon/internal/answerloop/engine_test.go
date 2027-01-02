package answerloop

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const standInModel = "claude-opus-5-5"

var standInPrice = config.AnswerPrice{Input: 5, Output: 25, CacheWrite: 6.25, CacheRead: 0.5}

type engineRig struct {
	*rig
	omp         string
	endpoint    *anthropicStandIn
	anthropic   config.AnswerEndpoint
	routes      string
	engine      *answer.Engine
	starts      atomic.Int64
	beforeStart func(*exec.Cmd)
}

func newEngineRig(t *testing.T, replies ...string) *engineRig {
	return newEngineRigWithBounds(t, nil, replies...)
}

func newEngineRigWithBounds(t *testing.T, bounds func(*config.AnswerBounds), replies ...string) *engineRig {
	return newEngineRigWithProcess(t, bounds, nil, replies...)
}

func newEngineRigWithProcess(t *testing.T, bounds func(*config.AnswerBounds),
	process func(*config.Answers) (procgroup.Starter, *slog.Logger), replies ...string,
) *engineRig {
	t.Helper()
	e := &engineRig{rig: newRig(t), omp: testbin.OMP(t), endpoint: newAnthropicStandIn(t, replies...)}
	keyFile := filepath.Join(e.dir, "anthropic-key")
	writeTestFile(t, keyFile, "sk-ant-standin\n")
	e.anthropic = config.AnswerEndpoint{BaseURL: e.endpoint.URL, Credential: config.AnswerCredential{File: keyFile}}
	e.routes = filepath.Join(e.dir, "agents-models.yml")
	writeTestFile(t, e.routes, "providers:\n"+
		"  anthropic:\n"+
		"    baseUrl: "+e.endpoint.URL+"\n"+
		"    api: anthropic-messages\n"+
		"    apiKey: agents-own-key\n"+
		"    models:\n"+
		"      - id: "+standInModel+"\n"+
		"        name: Stand-in\n"+
		"        reasoning: false\n"+
		"        maxTokens: 128000\n")
	e.cfg.Answers.RoutesFile = e.routes
	e.cfg.Answers.Providers = map[config.AnswerProvider]config.AnswerEndpoint{config.AnswerAnthropic: e.anthropic}
	e.cfg.Answers.Prices = map[string]config.AnswerPrice{"anthropic/" + standInModel: standInPrice}
	if bounds != nil {
		bounds(&e.cfg.Answers.Bounds)
	}
	engineDir := filepath.Join(e.dir, "engine")
	start := procgroup.NoReaper
	var log *slog.Logger
	if process != nil {
		start, log = process(&e.cfg.Answers)
		if socket := e.cfg.Answers.RunnerSocket; socket != "" {
			engineDir = filepath.Join(filepath.Dir(socket), "engine")
		}
	}
	testbin.OMPHome(t, e.omp, filepath.Join(engineDir, "home"))
	getenv := func(name string) string {
		return map[string]string{"LEGION_OMP_PATH": e.omp, "PATH": "/usr/bin:/bin"}[name]
	}
	host, err := answer.ReadHostOMP(context.Background(), "", getenv, start)
	if err != nil {
		t.Fatal(err)
	}
	counted := func(cmd *exec.Cmd) (func(), error) {
		e.starts.Add(1)
		if e.beforeStart != nil {
			e.beforeStart(cmd)
		}
		return start(cmd)
	}
	e.engine, err = answer.New(answer.Config{OMP: host, Dir: engineDir, Answers: e.cfg.Answers, Environ: []string{"PATH=/usr/bin:/bin"}, Start: counted, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.engine.Close)
	e.answer = func(req answer.Request) (answer.Reply, error) {
		reply, err := e.engine.Answer(t.Context(), req)
		if reply.Fault != "" {
			t.Logf("native answer failed: %s: %s", reply.Fault, reply.Detail)
		}
		return reply, err
	}
	e.cfg.Issues = issuesFunc(func(string) IssueFacts {
		return IssueFacts{Recorded: true, DispatchStatus: "in_progress", Phase: "testing", Repository: ghrepo.MustParse("acme/widgets"),
			PullRequest: &PullRequestFacts{Number: 7, State: "open", Head: "abc123"}}
	})
	e.restart()
	return e
}

var offFlags = []string{"--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp"}

func (e *engineRig) agentSession() (session, file string) {
	return e.agentSessionIn("working")
}

func (e *engineRig) agentSessionIn(name string) (session, file string) {
	return e.agentSessionFor(name, project, "LEGION-9", claim.RoleTester, testerToken)
}

func (e *engineRig) agentSessionFor(name, projectKey, issue string, role claim.Role, token claim.Token) (session, file string) {
	t := e.t
	t.Helper()
	home := filepath.Join(e.dir, name, "agent-home")
	testbin.OMPHome(t, e.omp, home)
	routes, err := os.ReadFile(e.routes)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(home, ".omp", "agent", "models.yml"), string(routes))
	writeTestFile(t, filepath.Join(home, ".omp", "agent", "config.yml"), "modelRoles:\n  default: anthropic/"+standInModel+"\n")
	work := filepath.Join(e.dir, name, "agent-work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	sessions := filepath.Join(e.dir, name, "sessions")
	environ := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}
	pointer := e.cfg.Answers.ConversationStore.DSNFile
	args := []string{"--mode", "rpc"}
	if pointer != "" {
		environ = append(environ, ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
			ompsessions.DSNFileVariable+"="+pointer, "OMP_SESSION_SQL_CREATE_TABLE=1")
	} else {
		args = append(args, "--session-dir", sessions)
	}
	client, err := omprpc.Start(omprpc.Spec{
		Path: e.omp, Args: append(args, offFlags...),
		Env: environ, Dir: work, Start: procgroup.NoReaper,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := client.Ready(ctx); err != nil {
		t.Fatalf("agent setup: %v: %s", err, client.Stderr())
	}
	memory := "Remember this: the code word is plum."
	if role == claim.RoleArchitect {
		memory = "The release answer belongs only to this architect: FACT-architect."
	}
	id, err := client.Prompt(ctx, memory)
	if err != nil {
		t.Fatal(err)
	}
	for done := false; !done; {
		select {
		case frame, ok := <-client.Events():
			if !ok {
				t.Fatalf("the agent's Oh My Pi exited: %s", client.Stderr())
			}
			var result omprpc.PromptResult
			if frame.Type != omprpc.TypePromptResult || frame.Decode(&result) != nil || result.ID != id {
				continue
			}
			if result.Status != omprpc.PromptCompleted {
				t.Fatalf("the agent's prompt ended %s: %+v", result.Status, result.Error)
			}
			done = true
		case <-ctx.Done():
			t.Fatalf("the agent's prompt got no result: %v", ctx.Err())
		}
	}
	state, err := client.GetState(ctx)
	if err != nil || state.SessionID == "" {
		t.Fatalf("the agent's Oh My Pi named no session: %+v, %v", state, err)
	}
	client.Close()
	if pointer != "" {
		conn, err := ompsessions.Connect(ctx, pointer)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(e.ctx)
		path, found, _, err := ompsessions.FindByID(ctx, conn, state.SessionID)
		if err != nil || !found {
			t.Fatalf("native SQL session %s missing: %v; %s", state.SessionID, err, client.Stderr())
		}
		file = path
	} else {
		files := testbin.SessionFiles(t, sessions)
		if len(files) != 1 || !strings.Contains(files[0], state.SessionID) {
			t.Fatalf("session files = %v; want the agent's one, of %s", files, state.SessionID)
		}
		file = files[0]
	}
	if _, err := e.st.RegisterConversation(e.ctx, store.AgentConversation{
		Session: state.SessionID, Project: projectKey, Issue: issue, Role: role, Token: token,
		Harness: runtime.BackendOmp, Location: file, StartedAt: testNow, RecordedAt: testNow,
	}); err != nil {
		t.Fatal(err)
	}
	return state.SessionID, file
}

func replyCall(id, kind, text string) string {
	return anthropicEvents("tool_use", 10, 30, map[string]any{"type": "tool_use", "id": id, "name": "reply",
		"input": map[string]any{"kind": kind, "text": text, "needs": ""}})
}

var agentNoted = anthropicEvents("end_turn", 10, 5, map[string]any{"type": "text", "text": "Noted: the code word is plum."})

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestA20MentionedThreadRepliesCanAskNothingOrGetAnAnswer(t *testing.T) {
	const answerText = "The code word is plum."
	for _, tc := range []struct {
		name, body, kind, text string
		thread, suppress       bool
	}{
		{name: "control suppresses none only for a mentioned reply", body: "@tester Thanks, that settles it.", kind: "none", thread: true, suppress: true},
		{name: "mentioned thanks posts nothing", body: "@tester Thanks, that settles it.", kind: "none", thread: true},
		{name: "mentioned question gets an answer", body: "@tester What is the code word?", kind: "answered", text: answerText, thread: true},
		{name: "top-level mention cannot ask nothing", body: "@tester What is the code word?", kind: "answered", text: answerText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []string{agentNoted}
			for i := 1; i <= 8; i++ {
				steps = append(steps, replyCall(fmt.Sprintf("toolu_a20_%d", i), tc.kind, tc.text))
			}
			e := newEngineRig(t, steps...)
			session, _ := e.agentSession()
			if tc.suppress {
				realAnswer := e.answer
				e.answer = func(req answer.Request) (answer.Reply, error) {
					req.MayAskNothing = false
					return realAnswer(req)
				}
			}
			payload := map[string]any{"id": "c-a20-mentioned", "issue_key": "LEGION-9", "body": tc.body}
			if tc.thread {
				payload["reply_to"] = threadRoot
			}
			before := len(e.endpoint.requestBodies())
			e.receive(dispatchHandoff(session, frame("comment.created", person, new("LEGION-9"), payload,
				map[string]any{"attempt": 1, "mode": "btw", "comment_id": "c-a20-mentioned", "target": "role:" + string(testerToken)})))
			e.drain()
			q := e.only()
			bodies := e.endpoint.requestBodies()[before:]
			if len(bodies) == 0 {
				t.Fatal("the mentioned reply made no model request")
			}
			type declaredTool struct {
				Name        string `json:"name"`
				InputSchema struct {
					Properties map[string]struct {
						Description string `json:"description"`
					} `json:"properties"`
				} `json:"input_schema"`
			}
			var sent struct {
				Tools []declaredTool `json:"tools"`
			}
			if err := json.Unmarshal([]byte(bodies[0]), &sent); err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(sent.Tools, func(tool declaredTool) bool { return tool.Name == "reply" })
			if i < 0 {
				t.Fatal("the model was not offered reply")
			}
			if got, want := strings.Contains(sent.Tools[i].InputSchema.Properties["kind"].Description, `"none"`), tc.thread && !tc.suppress; got != want {
				t.Fatalf("reply schema offers none = %t; want %t", got, want)
			}
			posts := e.dispatch.posts()
			noPost := q.State == store.QuestionDropped && q.ReplyKind == "none" && len(posts) == 0 && len(e.listener.posts()) == 0
			switch {
			case tc.suppress:
				if noPost || q.PassReason == "" || len(posts) != 1 {
					t.Fatalf("suppression did not produce the fault post: %#v, %s", q, describe(posts))
				}
			case tc.kind == "none":
				if !noPost {
					t.Fatalf("wanted no post: %#v, %s", q, describe(posts))
				}
			default:
				if q.State != store.QuestionPosted || len(posts) != 1 ||
					posts[0].Path != "/api/v1/comments/c-a20-mentioned/reply" ||
					!strings.HasPrefix(posts[0].Body["body"].(string), answerText+"\n\n"+intake.AnswerMarker+q.ID+" -->") {
					t.Fatalf("wanted the answer posted: %#v, %s", q, describe(posts))
				}
			}
		})
	}
}

func TestStoppedArchitectAnswersInItsOriginalThread(t *testing.T) {
	for _, backend := range []string{"files", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			const question = "What was the release answer we discussed?"
			const reply = "It was FACT-architect."
			noted := anthropicEvents("end_turn", 10, 5, map[string]any{"type": "text", "text": "Noted."})
			e := newEngineRig(t, noted, replyCall("toolu_answer", "answered", reply))
			token, err := claim.NewToken(project, "LEGION-9", claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			if backend == "postgres" {
				_, e.cfg.Answers.ConversationStore.DSNFile = testdb.DSNFile(t, "legion_answer_architect")
			}
			session, file := e.agentSessionFor("architect", project, "LEGION-9", claim.RoleArchitect, token)
			e.cfg.Issues = issuesFunc(func(string) IssueFacts {
				return IssueFacts{Recorded: true, DispatchStatus: "done", Phase: "done", Repository: ghrepo.MustParse("acme/widgets")}
			})
			var delegated atomic.Int32
			writes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues/LEGION-9/comments" ||
					r.Header.Get("Authorization") != "Bearer fixture-session-"+session {
					t.Errorf("unexpected stopped-session authorization for %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				delegated.Add(1)
				e.dispatch.Config.Handler.ServeHTTP(w, r)
			}))
			defer writes.Close()
			e.cfg.ReplyDispatch = func(actor string) Dispatch {
				return dispatch.New(writes.URL, dispatchtest.Contract, dispatch.BearerTransport("fixture-session-"+actor, nil))
			}
			e.restart()
			e.ask["ask"].(map[string]any)["author"] = map[string]any{"kind": "session", "id": session}
			handoff := dispatchHandoff(session, bare("comment.created", person, new("LEGION-9"),
				map[string]any{"id": "architect-question", "issue_key": "LEGION-9", "body": question, "ask_id": askID}))
			handoff.RoleToken = string(token)
			before := len(e.endpoint.requestBodies())
			start := time.Now()
			e.receive(handoff)
			e.drain()
			elapsed := time.Since(start)
			e.restart()
			e.receive(handoff)
			e.drain()
			q := e.only()
			posts := e.dispatch.posts()
			if elapsed > 4*time.Minute || q.State != store.QuestionPosted || len(posts) != 1 || e.starts.Load() != 1 || len(e.rec.wakes) != 0 {
				t.Fatalf("stopped architect: %v, state %s, posts %s, answer processes %d, wakes %v", elapsed, q.State, describe(posts), e.starts.Load(), e.rec.wakes)
			}
			if delegated.Load() != 1 {
				t.Fatalf("stopped-session authorization: %d writes, want one with the architect's identity", delegated.Load())
			}
			post := posts[0]
			if post.Method != "POST" || post.Path != "/api/v1/issues/LEGION-9/comments" || post.Body["ask_id"] != askID ||
				!reflect.DeepEqual(post.Body["actor"], map[string]any{"kind": "session", "id": session}) ||
				post.Body["body"] != reply+"\n\n"+intake.AnswerMarker+q.ID+" -->" {
				t.Fatalf("reply to the original question: %s", describe(posts))
			}
			calls := e.endpoint.requestBodies()[before:]
			if len(calls) != 1 || !strings.Contains(calls[0], question) || !strings.Contains(calls[0], "The release answer belongs only to this architect: FACT-architect.") {
				t.Fatalf("a1-holds-fact: the model did not receive the stopped conversation and question in one call (%d requests)", len(calls))
			}
			var saved []byte
			if backend == "files" {
				saved, err = os.ReadFile(file)
			} else {
				conn, openErr := ompsessions.Connect(e.ctx, e.cfg.Answers.ConversationStore.DSNFile)
				if openErr != nil {
					t.Fatal(openErr)
				}
				defer conn.Close(e.ctx)
				var found bool
				saved, found, err = ompsessions.Read(e.ctx, conn, file)
				if !found {
					t.Fatalf("could not read the architect's stored conversation: %v", err)
				}
			}
			if err != nil || !strings.Contains(string(saved), question) || !strings.Contains(string(saved), reply) {
				t.Fatalf("the exchange was not appended to the original %s conversation: %v", backend, err)
			}
			t.Logf("%s session %s: posted once at %s after %v, no wake", backend, session, post.Path, elapsed)
		})
	}
}

func TestAWrongResumedConversationCannotReceiveTheQuestion(t *testing.T) {
	e := newEngineRig(t, agentNoted, agentNoted, replyCall("toolu_other", "answered", "Wrong conversation"))
	session, _ := e.agentSession()
	other, file := e.agentSessionIn("replacement")
	e.beforeStart = func(cmd *exec.Cmd) {
		for i, word := range cmd.Args {
			switch word {
			case "--resume":
				cmd.Args[i+1] = other
			case "--session-dir":
				cmd.Args[i+1] = filepath.Dir(file)
			}
		}
	}
	var detail string
	answerSession := e.answer
	e.answer = func(req answer.Request) (answer.Reply, error) {
		reply, err := answerSession(req)
		detail = reply.Detail
		return reply, err
	}
	before := len(e.endpoint.requestBodies())
	const question = "Which conversation was addressed?"
	e.receive(messageHandoff(session, "m-mismatch", 1, question))
	e.drain()
	if len(e.endpoint.requestBodies()) != before || strings.Contains(fileContent(t, file), question) {
		t.Fatal("a question for a different session reached the model or the resumed history")
	}
	if q := e.only(); e.starts.Load() != 1 || q.PassReason != string(answer.OmpFailed) || !strings.Contains(detail, other) || !strings.Contains(detail, session) {
		t.Fatalf("wrong-session resume: %d starts, %s/%s, %s", e.starts.Load(), q.State, q.PassReason, detail)
	}
}

func TestAQuestionIsAnsweredOnThePinnedOhMyPiAndPosted(t *testing.T) {
	const answerText = "The code word is plum, and PR 7 is open."
	e := newEngineRig(t, agentNoted, replyCall("toolu_1", "answered", answerText))
	session, file := e.agentSession()
	before := len(e.endpoint.requestBodies())
	e.receive(messageHandoff(session, "m-1", 1, "What is the code word?"))
	e.drain()
	q := e.only()
	posts := e.dispatch.posts()
	if q.State != store.QuestionPosted || len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string), answerText+"\n\n"+intake.AnswerMarker+q.ID+" -->") {
		t.Fatalf("question %s, posts %s; want the engine's answer posted", q.State, describe(posts))
	}
	if starts := e.starts.Load(); starts != 1 {
		t.Errorf("the engine started %d Oh My Pi processes; want the answer's one", starts)
	}
	bodies := e.endpoint.requestBodies()[before:]
	if len(bodies) != 1 {
		t.Fatalf("the answer made %d model calls; want one", len(bodies))
	}
	if names := requestToolNames(t, bodies[0]); !slices.Equal(names, []string{"gh", "reply"}) {
		t.Errorf("the answer's model call offers the tools %v; want gh and reply alone", names)
	}
	if !strings.Contains(bodies[0], "What is the code word?") || !strings.Contains(bodies[0], "Remember this: the code word is plum.") {
		t.Errorf("the answer's model call holds no question or no conversation before it:\n%.2000s", bodies[0])
	}
	if spent, err := e.st.AnswerSpend(e.ctx, project, testNow); err != nil || spent <= 0 {
		t.Errorf("the day's spend = %v, %v; want the answer's cost counted", spent, err)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "What is the code word?") || !strings.Contains(string(content), answerText) {
		t.Errorf("the agent's session file holds no question or no reply after the answer:\n%s", content)
	}
}

type a14HeldTool struct {
	started chan struct{}
	release chan struct{}
}

func (h a14HeldTool) Run(ctx context.Context, _ answer.GHCall) ghtool.Result {
	close(h.started)
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return ghtool.Result{}
}

type a14SpendOverride struct {
	Store
	read func(context.Context, string, time.Time) (float64, error)
}

func (s a14SpendOverride) AnswerSpend(ctx context.Context, project string, at time.Time) (float64, error) {
	return s.read(ctx, project, at)
}

func a14Admission(calls, want int) error {
	if calls != want {
		return fmt.Errorf("provider calls = %d, want %d", calls, want)
	}
	return nil
}

func a14HeldContinuation(calls int, posts []request, heldReply string) error {
	if calls != 3 || len(posts) != 2 || !strings.Contains(fmt.Sprint(posts[1].Body["body"]), heldReply) {
		return fmt.Errorf("held answer did not finish in two calls: %d total provider calls; posts %s", calls, describe(posts))
	}
	return nil
}

func a14ReconcileHeldSpend(limit, crossingSpend, finalSpend, heldCharge, remainingBound float64) error {
	const tolerance = 1e-9
	if math.Abs(finalSpend-crossingSpend-heldCharge) > tolerance {
		return fmt.Errorf("held answer was not booked exactly once: %.9f + %.9f != %.9f", crossingSpend, heldCharge, finalSpend)
	}
	if heldCharge > remainingBound+tolerance || finalSpend > limit+remainingBound+tolerance {
		return fmt.Errorf("held answer exceeded its remaining bound: charge %.9f, bound %.9f, final %.9f, ceiling %.9f", heldCharge, remainingBound, finalSpend, limit+remainingBound)
	}
	return nil
}

func TestA14AnAdmittedAnswerFinishesAfterAnotherAnswerExhaustsTheBudget(t *testing.T) {
	const heldQuestion = "Hold this answer at the tool."
	const newQuestion = "This answer is new after exhaustion."
	const heldReply = "The held answer finished."
	const otherReply = "The other answer exhausted the budget."
	const limit = 50
	const outputLimit = 4000
	for _, name := range []string{
		"control_cuts_off_the_held_answer_before_its_next_call",
		"control_held_answer_exceeds_its_own_bound",
		"control_admits_only_the_new_answer",
		"new_answer_refused",
	} {
		t.Run(name, func(t *testing.T) {
			admitNew := name == "control_admits_only_the_new_answer"
			cutOff := name == "control_cuts_off_the_held_answer_before_its_next_call"
			overbound := name == "control_held_answer_exceeds_its_own_bound"
			output := 30
			if overbound {
				output = outputLimit + 1
			}
			e := newEngineRigWithBounds(t, func(b *config.AnswerBounds) {
				b.ModelCalls = 2
				b.OutputTokens = outputLimit
			},
				agentNoted, agentNoted, agentNoted,
				anthropicEvents("tool_use", 10, 20, map[string]any{
					"type": "tool_use", "id": "toolu_a14_hold", "name": "gh",
					"input": map[string]any{"args": []string{"pr", "view", "7"}},
				}),
				replyCall("toolu_a14_other", "answered", otherReply),
				anthropicEvents("tool_use", 10, output, map[string]any{
					"type": "tool_use", "id": "toolu_a14_held", "name": "reply",
					"input": map[string]any{"kind": "answered", "text": heldReply, "needs": ""},
				}),
				replyCall("toolu_a14_new", "answered", "A new model was incorrectly called."),
			)
			heldSession, _ := e.agentSessionIn("held")
			otherSession, _ := e.agentSessionIn("other")
			newSession, _ := e.agentSessionIn("new")
			tool := a14HeldTool{make(chan struct{}), make(chan struct{})}
			defer func() {
				select {
				case <-tool.release:
				default:
					close(tool.release)
				}
			}()
			e.cfg.Answer = func(ctx context.Context, req answer.Request) (answer.Reply, error) {
				if req.Question.Text == heldQuestion {
					req.GH = tool
				}
				return e.engine.Answer(ctx, req)
			}
			e.restart()
			const otherCost = float64(10*5+30*25) / 1e6
			const firstHeldCharge = float64(10*5+20*25) / 1e6
			heldCharge := firstHeldCharge + float64(10*5+output*25)/1e6
			// At crossing, this is the only running answer. The first call has been
			// metered but not booked. The remaining call's fixture input is 10,
			// with no cache or search charge, and its request caps output at 4000.
			const remainingBound = firstHeldCharge + float64(10*5+outputLimit*25)/1e6
			if err := e.st.AddAnswerSpend(e.ctx, project, testNow, limit-otherCost); err != nil {
				t.Fatal(err)
			}
			bodiesBefore := len(e.endpoint.requestBodies())
			e.receive(messageHandoff(heldSession, "held", 1, heldQuestion))
			e.loop.schedule(e.ctx)
			testwait.ReceiveWithin(t, 30*time.Second, "the first call's held tool", "the answer must be between model calls", tool.started)
			if got := len(e.endpoint.requestBodies()) - bodiesBefore; got != 1 {
				t.Fatalf("held answer made %d requests before tool release; want one", got)
			}
			e.receive(messageHandoff(otherSession, "other", 1, "Spend the remaining budget."))
			e.loop.schedule(e.ctx)
			testwait.Eventually(t, "the other answer to post", func() bool {
				posts := e.dispatch.posts()
				return len(posts) == 1 && strings.Contains(fmt.Sprint(posts[0].Body["body"]), otherReply)
			})
			crossingSpend, err := e.st.AnswerSpend(e.ctx, project, testNow)
			if err != nil || math.Abs(crossingSpend-limit) > 1e-9 {
				t.Fatalf("spend while held = %v, %v; want exactly $50", crossingSpend, err)
			}
			if cutOff && !e.engine.End(heldSession) {
				t.Fatal("the cutoff did not stop an in-flight answer")
			}
			close(tool.release)
			e.loop.workers.Wait()
			posts := e.dispatch.posts()
			heldCalls := len(e.endpoint.requestBodies()) - bodiesBefore
			continuationErr := a14HeldContinuation(heldCalls, posts, heldReply)
			if cutOff {
				if heldCalls != 2 || len(posts) != 1 || continuationErr == nil {
					t.Fatalf("cutoff must suppress the held answer alone and fail its continuation check: %v", continuationErr)
				}
				return
			}
			if continuationErr != nil {
				t.Fatal(continuationErr)
			}
			var wire struct {
				MaxTokens int `json:"max_tokens"`
			}
			finalRequest := e.endpoint.requestBodies()[bodiesBefore+2]
			if err := json.Unmarshal([]byte(finalRequest), &wire); err != nil || wire.MaxTokens != outputLimit {
				t.Fatalf("held answer's last provider request: max_tokens = %d, error %v; want %d", wire.MaxTokens, err, outputLimit)
			}
			finalSpend, err := e.st.AnswerSpend(e.ctx, project, testNow)
			if err != nil {
				t.Fatal(err)
			}
			reconcileErr := a14ReconcileHeldSpend(limit, crossingSpend, finalSpend, heldCharge, remainingBound)
			if overbound {
				if reconcileErr == nil || !strings.Contains(reconcileErr.Error(), "exceeded its remaining bound") {
					t.Fatalf("a valid posted answer over its own bound must fail reconciliation: %v", reconcileErr)
				}
				return
			}
			if reconcileErr != nil {
				t.Fatal(reconcileErr)
			}

			if admitNew {
				e.cfg.Store = a14SpendOverride{e.st, func(context.Context, string, time.Time) (float64, error) { return 0, nil }}
				e.restart()
			}
			e.receive(messageHandoff(newSession, "new", 1, newQuestion))
			e.drain()
			calls := len(e.endpoint.requestBodies()) - bodiesBefore - heldCalls
			err = a14Admission(calls, 0)
			if admitNew {
				if calls != 1 || err == nil {
					t.Fatalf("the admission control must reach the provider and fail the no-call read: %d calls, %v", calls, err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				posts = e.dispatch.posts()
				if len(posts) != 3 || !strings.Contains(fmt.Sprint(posts[2].Body["body"]), "over the project's daily limit of $50") ||
					len(e.rec.passed) != 1 || e.rec.passed[0].Asker != "user:person@example.com" ||
					e.rec.passed[0].Ref != "dispatch://LEGION-9/message/new" || e.rec.passed[0].Reason != "over_limit" {
					t.Fatalf("new answer posts = %s, controller = %+v; want the exact over-limit route", describe(posts), e.rec.passed)
				}
				if spend, err := e.st.AnswerSpend(e.ctx, project, testNow); err != nil || math.Abs(spend-finalSpend) > 1e-9 {
					t.Fatalf("refusing fresh work changed the reconciled spend from %.9f to %.9f: %v", finalSpend, spend, err)
				}
			}
		})
	}
}

func TestA14OhMyPiAdmissionAt49AndAtOrAbove50(t *testing.T) {
	for _, c := range []struct {
		name            string
		spend, override float64
		want, observed  int
	}{
		{"control_refuses_at_49", 49, 50, 1, 0},
		{"control_admits_at_51", 51, 49, 0, 1},
		{"49_allows", 49, 49, 1, 1},
		{"50_refuses", 50, 50, 0, 0},
		{"51_refuses", 51, 51, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			const modelReply = "The answer had budget."
			e := newEngineRig(t, agentNoted, replyCall("toolu_a14_admission", "answered", modelReply))
			session, _ := e.agentSession()
			if err := e.st.AddAnswerSpend(e.ctx, project, testNow, c.spend); err != nil {
				t.Fatal(err)
			}
			if c.override != c.spend {
				e.cfg.Store = a14SpendOverride{e.st, func(context.Context, string, time.Time) (float64, error) { return c.override, nil }}
				e.restart()
			}
			before := len(e.endpoint.requestBodies())
			e.receive(messageHandoff(session, "a14-admission", 1, "Is there budget to answer?"))
			e.drain()
			calls := len(e.endpoint.requestBodies()) - before
			if calls != c.observed {
				t.Fatalf("fixture provider calls = %d, want %d", calls, c.observed)
			}
			if err := a14Admission(calls, c.want); (err != nil) != (c.override != c.spend) {
				t.Fatalf("admission read: %v", err)
			}
			q, posts := e.only(), e.dispatch.posts()
			if len(posts) != 1 || len(e.rec.wakes) != 0 {
				t.Fatalf("posts = %s; wakes = %+v; want one post and no wake", describe(posts), e.rec.wakes)
			}
			body := fmt.Sprint(posts[0].Body["body"])
			if calls == 1 {
				if q.State != store.QuestionPosted || !strings.HasPrefix(body, modelReply) || len(e.rec.passed) != 0 {
					t.Fatalf("admitted answer = %+v, post %q, controller %+v", q, body, e.rec.passed)
				}
			} else if q.State != store.QuestionPassedOn || !strings.HasPrefix(body, "I am over the project's daily limit of $50") ||
				len(e.rec.passed) != 1 || e.rec.passed[0] != (passed{q.ID, "over_limit", "user:person@example.com", "dispatch://LEGION-9/message/a14-admission"}) {
				t.Fatalf("refused answer = %+v, post %q, controller %+v", q, body, e.rec.passed)
			}
		})
	}
}

func TestA14AnswerSpendIsIsolatedByProjectAndUTCDay(t *testing.T) {
	const otherProject = "other"
	const otherToken = claim.Token("legion-other-other-9-tester")
	const price = float64(10*5+30*25) / 1e6
	for _, control := range []string{"drop_project_key", "use_yesterdays_spend", "none"} {
		t.Run(control, func(t *testing.T) {
			e := newEngineRig(t, agentNoted, agentNoted,
				replyCall("toolu_a14_first", "answered", "A project with budget answered."),
				replyCall("toolu_a14_second", "answered", "A project with budget answered."),
			)
			firstSession, _ := e.agentSession()
			otherSession, _ := e.agentSessionFor("other", otherProject, "OTHER-9", claim.RoleTester, otherToken)
			day := time.Date(testNow.Year(), testNow.Month(), testNow.Day(), 23, 59, 59, 0, time.UTC)
			at := day
			e.cfg.Now = func() time.Time { return at }
			otherConfig := e.cfg
			otherConfig.Project = otherProject
			if control == "drop_project_key" {
				otherConfig.Store = a14SpendOverride{e.st, func(ctx context.Context, _ string, at time.Time) (float64, error) {
					return e.st.AnswerSpend(ctx, project, at)
				}}
			}
			if control == "use_yesterdays_spend" {
				e.cfg.Store = a14SpendOverride{e.st, func(ctx context.Context, key string, _ time.Time) (float64, error) {
					return e.st.AnswerSpend(ctx, key, day)
				}}
			}
			if err := e.st.AddAnswerSpend(e.ctx, project, day, 50); err != nil {
				t.Fatal(err)
			}
			e.restart()
			first := e.loop
			other, err := New(otherConfig)
			if err != nil {
				t.Fatal(err)
			}
			ask := func(loop *Loop, token claim.Token, session, event string, want int, mustReject bool) {
				t.Helper()
				before := len(e.endpoint.requestBodies())
				e.loop = loop
				topic := "notifications.agent." + session
				h := envoyHandoff(topic, session, event, "a14-"+event, "Is there budget to answer?")
				h.Project, h.RoleToken = loop.cfg.Project, string(token)
				e.receive(h)
				e.drain()
				calls := len(e.endpoint.requestBodies()) - before
				if err := a14Admission(calls, want); (err != nil) != mustReject {
					t.Fatalf("%s: %v, expected admission reader rejection %t", event, err, mustReject)
				}
				if mustReject && calls != 0 {
					t.Fatalf("%s: control kept no budget, got %d model calls", event, calls)
				}
				q, found, err := e.st.Question(e.ctx, QuestionID(h.Project, h.Envelope.DedupeKey, h.RoleToken))
				if err != nil || !found {
					t.Fatalf("%s: read the queued question: found %t, error %v", event, found, err)
				}
				if calls == 0 {
					if q.State != store.QuestionPassedOn || q.PassReason != string(ReasonOverLimit) {
						t.Fatalf("%s: no provider call, but question state = %s, reason = %q; want over-limit refusal", event, q.State, q.PassReason)
					}
				} else if q.State != store.QuestionPosted {
					t.Fatalf("%s: question state = %s after a provider call; want posted", event, q.State)
				}
			}
			ask(first, testerToken, firstSession, "first-project-exhausted", 0, false)
			ask(other, otherToken, otherSession, "other-project-today", 1, control == "drop_project_key")
			ask(first, testerToken, firstSession, "first-project-still-exhausted", 0, false)
			at = day.Add(time.Second)
			ask(first, testerToken, firstSession, "first-project-tomorrow", 1, control == "use_yesterdays_spend")
			for _, read := range []struct {
				key  string
				at   time.Time
				want float64
			}{
				{project, day, 50},
				{otherProject, day, map[bool]float64{true: 0, false: price}[control == "drop_project_key"]},
				{project, at, map[bool]float64{true: 0, false: price}[control == "use_yesterdays_spend"]},
			} {
				if spend, err := e.st.AnswerSpend(e.ctx, read.key, read.at); err != nil || math.Abs(spend-read.want) > 1e-9 {
					t.Fatalf("spend for %s at %s = %v, %v; want %v", read.key, read.at, spend, err, read.want)
				}
			}
		})
	}
}

func TestAClaudeCodeConversationIsAnUnknownFormatAndStartsNoOhMyPi(t *testing.T) {
	e := newEngineRig(t, replyCall("toolu_1", "answered", "Plum."))
	const session = "6f1c2d3e-4b5a-4c7d-8e9f-0a1b2c3d4e5f"
	transcript := filepath.Join(e.dir, "claude", session+".jsonl")
	writeTestFile(t, transcript, `{"type":"user","message":{"role":"user","content":"Test the fruit."},"sessionId":"`+session+`"}`+"\n")
	if _, err := e.st.RegisterConversation(e.ctx, store.AgentConversation{
		Session: session, Project: project, Issue: "LEGION-9", Role: claim.RoleTester, Token: testerToken,
		Harness: runtime.BackendClaude, Location: transcript, StartedAt: testNow, RecordedAt: testNow,
	}); err != nil {
		t.Fatal(err)
	}
	e.receive(messageHandoff(session, "m-1", 1, "Why plum?"))
	e.drain()
	if starts := e.starts.Load(); starts != 0 {
		t.Fatalf("the engine started %d Oh My Pi processes for a Claude Code conversation; want none", starts)
	}
	if bodies := e.endpoint.requestBodies(); len(bodies) != 0 {
		t.Fatalf("the stand-in model endpoint got %d calls; want none", len(bodies))
	}
	if e.answerCount() != 0 {
		t.Fatalf("the engine was asked %d times; want never", e.answerCount())
	}
	q := e.only()
	const reply = "My conversation holds a format the daemon cannot read or write, so I cannot answer from it. I passed your question to the Legion controller."
	if want := (passed{q.ID, string(ReasonUnknownFormat), "user:person@example.com", "dispatch://LEGION-9/message/m-1"}); q.State != store.QuestionPassedOn ||
		len(e.rec.passed) != 1 || e.rec.passed[0] != want {
		t.Fatalf("question = %s, passed on %+v; want it passed to the controller once as %+v", q.State, e.rec.passed, want)
	}
	if posts := e.dispatch.posts(); len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string), reply) {
		t.Fatalf("Dispatch posts = %s; want the daemon's reply naming the format", describe(posts))
	}
}
