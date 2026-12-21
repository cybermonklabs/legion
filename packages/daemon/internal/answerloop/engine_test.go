package answerloop

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// standInModel is the model the stand-in Anthropic endpoint serves, the agent's session runs on and
// answers.prices prices.
const standInModel = "claude-opus-5-5"

// standInPrice is what answers.prices charges for standInModel, USD per million tokens.
var standInPrice = config.AnswerPrice{Input: 5, Output: 25, CacheWrite: 6.25, CacheRead: 0.5}

// engineRig is the loop's rig with the real answer engine in the stand-in engine's place: the
// pinned Oh My Pi (testbin.OMP), an Anthropic stand-in endpoint that every model call goes to (the
// agent's own session's, the answer's and a web search's), the agents' model routes naming it,
// and an engine whose every process start is counted (answer.Config.Start). agentSession makes
// the agent's own session on a files store and records it as the tester's conversation.
type engineRig struct {
	*rig
	omp       string
	endpoint  *anthropicStandIn
	anthropic config.AnswerEndpoint
	routes    string
	engine    *answer.Engine
	starts    atomic.Int64
}

// newEngineRig makes the rig, the stand-in endpoint answering with replies in order, and the
// engine, which the loop's answers then run on. The engine is closed when the test ends.
func newEngineRig(t *testing.T, replies ...string) *engineRig {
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
	engineDir := filepath.Join(e.dir, "engine")
	testbin.OMPHome(t, e.omp, filepath.Join(engineDir, "home"))
	getenv := func(name string) string {
		return map[string]string{"LEGION_OMP_PATH": e.omp, "PATH": "/usr/bin:/bin"}[name]
	}
	host, err := answer.ReadHostOMP(context.Background(), "", getenv, procgroup.NoReaper)
	if err != nil {
		t.Fatal(err)
	}
	counted := func(cmd *exec.Cmd) (func(), error) {
		e.starts.Add(1)
		return procgroup.NoReaper(cmd)
	}
	e.engine, err = answer.New(answer.Config{OMP: host, Dir: engineDir, Answers: e.cfg.Answers, Environ: []string{"PATH=/usr/bin:/bin"}, Start: counted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.engine.Close)
	e.answer = func(req answer.Request) (answer.Reply, error) {
		return e.engine.Answer(context.Background(), req)
	}
	// The engine's gh tool description names the issue's repository.
	e.cfg.Issues = issuesFunc(func(string) IssueFacts {
		return IssueFacts{Recorded: true, DispatchStatus: "in_progress", Phase: "testing", Repository: ghrepo.MustParse("acme/widgets"),
			PullRequest: &PullRequestFacts{Number: 7, State: "open", Head: "abc123"}}
	})
	e.restart()
	return e
}

// offFlags are the flags a pane's Oh My Pi in these tests runs with: no built-in tool, skill,
// rule, context file, extension or language server of its own.
var offFlags = []string{"--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp"}

// agentSession makes the tester's own session as a pane's Oh My Pi would, on a files store under
// the rig's directory: the pinned Oh My Pi in RPC mode with its own tools off, in a home and a
// working directory of the agent's own, routed to the stand-in, given one prompt that the
// stand-in's next reply answers. It records the session as the tester's conversation, at its
// session file, and answers the session's full id and that file's path. Its process has ended
// when it returns.
func (e *engineRig) agentSession() (session, file string) {
	return e.agentSessionIn("working")
}

func (e *engineRig) agentSessionIn(name string) (session, file string) {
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
	client, err := omprpc.Start(omprpc.Spec{
		Path: e.omp, Args: append([]string{"--mode", "rpc", "--session-dir", sessions}, offFlags...),
		Env: []string{"HOME=" + home, "PATH=/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}, Dir: work, Start: procgroup.NoReaper,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := client.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := client.Prompt(ctx, "Remember this: the code word is plum.")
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
	files := testbin.SessionFiles(t, sessions)
	if len(files) != 1 || !strings.Contains(files[0], state.SessionID) {
		t.Fatalf("session files = %v; want the agent's one, of %s", files, state.SessionID)
	}
	if _, err := e.st.RegisterConversation(e.ctx, store.AgentConversation{
		Session: state.SessionID, Project: project, Issue: "LEGION-9", Role: claim.RoleTester, Token: testerToken,
		Harness: runtime.BackendOmp, Location: files[0], StartedAt: testNow, RecordedAt: testNow,
	}); err != nil {
		t.Fatal(err)
	}
	return state.SessionID, files[0]
}

// replyCall is the stand-in's turn that calls the reply tool, the form's kind and text.
func replyCall(id, kind, text string) string {
	return anthropicEvents("tool_use", 10, 30, map[string]any{"type": "tool_use", "id": id, "name": "reply",
		"input": map[string]any{"kind": kind, "text": text, "needs": ""}})
}

// agentNoted is the stand-in's text turn that answers the agent's own first prompt (agentSession).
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
		{name: "mentioned thanks posts nothing", body: "@tester Thanks, that settles it.", kind: "none", thread: true},
		{name: "mentioned question gets an answer", body: "@tester What is the code word?", kind: "answered", text: answerText, thread: true},
		{name: "top-level mention cannot ask nothing", body: "@tester What is the code word?", kind: "answered", text: answerText},
		{name: "control suppresses none only for a mentioned reply", body: "@tester Thanks, that settles it.", kind: "none", thread: true, suppress: true},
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
					!strings.HasPrefix(posts[0].Body["body"].(string), answerText+"\n\n"+intake.AnswerMarker) {
					t.Fatalf("wanted the answer posted: %#v, %s", q, describe(posts))
				}
			}
		})
	}
}

// A question to a stopped agent is answered end to end by the real engine on the pinned Oh My Pi:
// the loop hands the engine the agent's own session on its files store, the engine's Oh My Pi
// resumes it and asks the stand-in model, whose reply call is the answer, and the loop posts that
// answer in the agent's name where it was asked and counts its cost. One Oh My Pi process ran for
// the answer, the model was offered the loop's tools alone (reply and gh: the rig offers no
// dispatch and no web_search tool), and the question and the agent's reply are in the agent's
// session file after it, which the engine's Oh My Pi wrote and the loop did not.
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

func TestA14AnAdmittedAnswerFinishesAfterAnotherAnswerExhaustsTheBudget(t *testing.T) {
	const heldQuestion = "Hold this answer at the tool."
	const newQuestion = "This answer is new after exhaustion."
	const heldReply = "The held answer finished."
	const otherReply = "The other answer exhausted the budget."
	for _, admitNew := range []bool{false, true} {
		name := "new_answer_refused"
		if admitNew {
			name = "control_admits_only_the_new_answer"
		}
		t.Run(name, func(t *testing.T) {
			e := newEngineRig(t,
				agentNoted, agentNoted, agentNoted,
				anthropicEvents("tool_use", 10, 20, map[string]any{
					"type": "tool_use", "id": "toolu_a14_hold", "name": "gh",
					"input": map[string]any{"args": []string{"pr", "view", "7"}},
				}),
				replyCall("toolu_a14_other", "answered", otherReply),
				replyCall("toolu_a14_held", "answered", heldReply),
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
			const heldCost = float64(20*5+50*25) / 1e6
			if err := e.st.AddAnswerSpend(e.ctx, project, testNow, 50-otherCost); err != nil {
				t.Fatal(err)
			}
			bodiesBefore := len(e.endpoint.requestBodies())
			e.receive(messageHandoff(heldSession, "held", 1, heldQuestion))
			e.loop.schedule(e.ctx)
			select {
			case <-tool.started:
			case <-e.ctx.Done():
				t.Fatal("the first request did not reach its tool")
			}
			if got := len(e.endpoint.requestBodies()) - bodiesBefore; got != 1 {
				t.Fatalf("held answer made %d requests before tool release; want one", got)
			}
			e.receive(messageHandoff(otherSession, "other", 1, "Spend the remaining budget."))
			e.loop.schedule(e.ctx)
			testwait.Eventually(t, "the other answer to post", func() bool {
				posts := e.dispatch.posts()
				return len(posts) == 1 && strings.Contains(fmt.Sprint(posts[0].Body["body"]), otherReply)
			})
			if spent, err := e.st.AnswerSpend(e.ctx, project, testNow); err != nil || math.Abs(spent-50) > 1e-9 {
				t.Fatalf("spend while held = %v, %v; want exactly $50", spent, err)
			}
			close(tool.release)
			e.loop.workers.Wait()
			posts := e.dispatch.posts()
			heldCalls := len(e.endpoint.requestBodies()) - bodiesBefore
			if heldCalls != 3 || len(posts) != 2 || !strings.Contains(fmt.Sprint(posts[1].Body["body"]), heldReply) {
				t.Fatalf("held answer did not finish in two calls: %d total calls; posts %s", heldCalls, describe(posts))
			}
			if spent, err := e.st.AnswerSpend(e.ctx, project, testNow); err != nil || math.Abs(spent-(50+heldCost)) > 1e-9 {
				t.Fatalf("spend after release = %v, %v; want $50 plus the held answer's %v", spent, err, heldCost)
			}

			if admitNew {
				e.cfg.Store = a14SpendOverride{e.st, func(context.Context, string, time.Time) (float64, error) { return 0, nil }}
				e.restart()
			}
			e.receive(messageHandoff(newSession, "new", 1, newQuestion))
			e.drain()
			calls := len(e.endpoint.requestBodies()) - bodiesBefore - heldCalls
			err := a14Admission(calls, 0)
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
		{"49_allows", 49, 49, 1, 1},
		{"50_refuses", 50, 50, 0, 0},
		{"51_refuses", 51, 51, 0, 0},
		{"control_refuses_at_49", 49, 50, 1, 0},
		{"control_admits_at_51", 51, 49, 0, 1},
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

// A stopped agent's conversation recorded under another harness than Oh My Pi, here a Claude
// Code phase worker's transcript (runtime.BackendClaude), is a format the daemon does not know.
// Its question goes to the controller with ReasonUnknownFormat and the daemon's reply naming it,
// posted in the agent's name; the engine is never asked, starts no Oh My Pi process (its start
// hook counts none), and the stand-in model endpoint gets no call. The control is
// TestAQuestionIsAnsweredOnThePinnedOhMyPiAndPosted, an Oh My Pi session on the same rig.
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
