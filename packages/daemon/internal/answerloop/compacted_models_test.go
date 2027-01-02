package answerloop

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

// B09: losing the saved summary on either reopen must fail even if the same
// conversation still opens and the working request can replay the posted answer.
func TestB09CompactionSummarySurvivesAnswerAndWorkingResume(t *testing.T) {
	for _, tc := range []struct {
		name, model, fact string
	}{
		{"kimi", "kimi-k3.1-pro", "ORCHID-MERIDIAN-67"},
		{"gemini", "gemini-4-neon", "COBALT-TRESTLE-29"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newB09Session(t, tc.model, tc.fact)
			t.Run("summary_fact_removed", func(t *testing.T) {
				evidence := s.answerAndResume(t, strings.Replace(s.saved, tc.fact, "[not recorded]", 1))
				if got := evidence.missing(s.summary, tc.fact); !slices.Equal(got, []string{"answer request 1", "working request", "posted answer"}) {
					t.Fatalf("removing the saved summary fact from the same session yielded missing evidence %q", got)
				}
				if strings.Contains(evidence.answers[0], tc.fact) || strings.Contains(evidence.working, tc.fact) {
					t.Fatal("the removed fact was still present in a provider request")
				}
			})
			// Restore the original bytes at the original path, not a newly seeded session.
			evidence := s.answerAndResume(t, s.saved)
			for _, leg := range []string{"answer", "working"} {
				t.Run(leg+"_request_evidence_removed", func(t *testing.T) {
					mutated := evidence
					want := "working request"
					if leg == "answer" {
						mutated.answers = slices.Clone(evidence.answers)
						mutated.answers[0] = strings.ReplaceAll(mutated.answers[0], s.summary, "[summary evidence removed]")
						want = "answer request 1"
					} else {
						mutated.working = strings.ReplaceAll(mutated.working, s.summary, "[summary evidence removed]")
					}
					if got := mutated.missing(s.summary, tc.fact); !slices.Equal(got, []string{want}) {
						t.Fatalf("deleting only the %s request's summary evidence yielded missing evidence %q; want only %q", leg, got, want)
					}
				})
			}
			if got := evidence.missing(s.summary, tc.fact); len(got) != 0 {
				t.Fatalf("original saved summary did not reach %q", got)
			}
		})
	}
}

const (
	b09Question    = "What is the archived crate code?"
	b09Continue    = "Continue work and check the archive."
	b09Handoff     = "Write a handoff document for another instance of yourself."
	b09SummaryLead = "The archived crate's seal reads "
	b09WorkPath    = "/working/v1/chat/completions"
	b09SidePath    = "/answer/v1/chat/completions"
)

type b09Evidence struct {
	answers         []string
	working, posted string
}

func (e b09Evidence) missing(summary, fact string) []string {
	var missing []string
	for i, request := range e.answers {
		if !strings.Contains(request, summary) {
			missing = append(missing, fmt.Sprintf("answer request %d", i+1))
		}
	}
	// The posted answer may itself be present in the working request. Bare
	// fact text there is not evidence that Oh My Pi replayed the summary.
	if !strings.Contains(e.working, summary) {
		missing = append(missing, "working request")
	}
	if !strings.Contains(e.posted, fact) {
		missing = append(missing, "posted answer")
	}
	return missing
}

type b09Session struct {
	omp, home, work, dir string
	routes, model        string
	provider             *standIn
	state                omprpc.State
	summary, saved       string
}

func newB09Session(t *testing.T, model, fact string) *b09Session {
	t.Helper()
	dir := t.TempDir()
	s := &b09Session{
		omp: testbin.OMP(t), home: filepath.Join(dir, "home"),
		work: filepath.Join(dir, "work"), dir: filepath.Join(dir, "sessions"),
		model: model, summary: b09SummaryLead + fact + ".",
	}
	s.provider = newStandIn(t, s.serve)
	testbin.OMPHome(t, s.omp, s.home)
	s.routes = filepath.Join(s.home, ".omp", "agent", "models.yml")
	writeTestFile(t, s.routes, fmt.Sprintf(`providers:
  model-gateway:
    baseUrl: %s/working/v1
    api: openai-completions
    apiKey: working-fixture-key
    models:
      - id: %s
        reasoning: false
        contextWindow: 128000
        maxTokens: 4096
`, s.provider.URL, model))
	writeTestFile(t, filepath.Join(s.home, ".omp", "agent", "config.yml"), fmt.Sprintf(`enabledModels: ["model-gateway/%s"]
modelRoles:
  default: model-gateway/%s
defaultThinkingLevel: off
compaction:
  enabled: false
  keepRecentTokens: 1
`, model, model))
	if err := os.Mkdir(s.work, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	client := s.startWorking(t, ctx, "")
	defer client.Close()
	b09Prompt(t, ctx, client, "Start work on the crate inventory.")
	b09Prompt(t, ctx, client, "Record that the inspection is open.")
	before := b09State(t, ctx, client)
	if _, err := client.Call(ctx, "handoff", nil); err != nil {
		t.Fatalf("native Oh My Pi handoff: %v; %s", err, client.Stderr())
	}
	s.state = b09State(t, ctx, client)
	s.requireIdentity(t, before)
	client.Close()
	if files := testbin.SessionFiles(t, s.dir); !slices.Equal(files, []string{s.state.SessionFile}) {
		t.Fatalf("native handoff persisted files %q; want only %s", files, s.state.SessionFile)
	}
	raw, err := os.ReadFile(s.state.SessionFile)
	if err != nil {
		t.Fatal(err)
	}
	s.saved = string(raw)
	compactions := 0
	for line := range strings.SplitSeq(strings.TrimSpace(s.saved), "\n") {
		var entry struct {
			Type, ID, Summary, Method string
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("read saved session entry: %v", err)
		}
		if entry.Type == "compaction" && entry.Method == "handoff" && strings.Contains(entry.Summary, s.summary) {
			compactions++
		} else if strings.Contains(line, fact) {
			t.Fatalf("fact leaked outside the handoff summary in %s entry %q", entry.Type, entry.ID)
		}
	}
	if compactions != 1 || strings.Count(s.saved, fact) != 1 {
		t.Fatalf("saved file has %d matching compactions and %d occurrences of the fact; want one of each", compactions, strings.Count(s.saved, fact))
	}
	return s
}

func (s *b09Session) answerAndResume(t *testing.T, saved string) b09Evidence {
	t.Helper()
	writeTestFile(t, s.state.SessionFile, saved)
	r := newRig(t)
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{
		Session: s.state.SessionID, Project: project, Issue: "LEGION-9", Role: claim.RoleTester, Token: testerToken,
		Harness: runtime.BackendOmp, Location: s.state.SessionFile, StartedAt: testNow, RecordedAt: testNow,
	}); err != nil {
		t.Fatal(err)
	}

	key := filepath.Join(r.dir, "gateway-key")
	writeTestFile(t, key, "answer-fixture-key\n")
	r.cfg.Answers.RoutesFile = s.routes
	r.cfg.Answers.Providers = map[config.AnswerProvider]config.AnswerEndpoint{
		"model-gateway": {BaseURL: s.provider.URL + "/answer/v1", Credential: config.AnswerCredential{File: key}},
	}
	r.cfg.Answers.Prices = map[string]config.AnswerPrice{"model-gateway/" + s.model: standInPrice}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	env := []string{"PATH=/usr/bin:/bin"}
	host, err := answer.ReadHostOMP(ctx, "", func(name string) string {
		switch name {
		case "LEGION_OMP_PATH":
			return s.omp
		case "PATH":
			return "/usr/bin:/bin"
		}
		return ""
	}, procgroup.NoReaper)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.dir, "engine")
	testbin.OMPHome(t, s.omp, filepath.Join(dir, "home"))
	engine, err := answer.New(answer.Config{OMP: host, Dir: dir, Answers: r.cfg.Answers, Environ: env, Start: procgroup.NoReaper})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	r.answer = func(req answer.Request) (answer.Reply, error) { return engine.Answer(ctx, req) }
	r.restart()
	from := s.requestCount()
	r.receive(messageHandoff(s.state.SessionID, "m-b09", 1, b09Question))
	r.drain()
	q := r.only()
	posts := r.dispatch.posts()
	if q.State != store.QuestionPosted || q.ReplyKind != string(answer.Answered) || q.Session != s.state.SessionID ||
		len(posts) != 1 || posts[0].Path != "/api/v1/messages/m-b09/reply" {
		t.Fatalf("question %+v and posts %s; want one posted answer from session %s", q, describe(posts), s.state.SessionID)
	}
	actor, _ := posts[0].Body["actor"].(map[string]any)
	posted, _ := posts[0].Body["body"].(string)
	text, marker, _ := strings.Cut(posted, "\n\n")
	if actor["kind"] != "session" || actor["id"] != s.state.SessionID || marker != intake.AnswerMarker+q.ID+" -->" || text == "" {
		t.Fatalf("wrong posted reply actor or body: %s", describe(posts))
	}
	answers := s.requestsSince(t, from, b09SidePath, b09Question)
	if len(answers) != 1 {
		t.Fatalf("answer made %d model requests; want the single reply-tool turn", len(answers))
	}

	// Use the working profile and the same files-store resume arguments as
	// the answer process, not a second answer-engine prompt or replayed JSON.
	from = s.requestCount()
	client := s.startWorking(t, ctx, s.state.SessionID)
	defer client.Close()
	s.requireIdentity(t, b09State(t, ctx, client))
	b09Prompt(t, ctx, client, b09Continue)
	s.requireIdentity(t, b09State(t, ctx, client))
	client.Close()
	working := s.requestsSince(t, from, b09WorkPath, b09Continue)
	if len(working) != 1 {
		t.Fatalf("working resume made %d model requests; want one new working turn", len(working))
	}
	if files := testbin.SessionFiles(t, s.dir); !slices.Equal(files, []string{s.state.SessionFile}) {
		t.Fatalf("working resume left files %q; want only %s", files, s.state.SessionFile)
	}
	return b09Evidence{answers: answers, working: working[0], posted: text}
}

func (s *b09Session) startWorking(t *testing.T, ctx context.Context, session string) *omprpc.Client {
	t.Helper()
	args := []string{"--mode", "rpc", "--session-dir", s.dir}
	if session != "" {
		args = append(args, "--resume", session)
	}
	client, err := omprpc.Start(omprpc.Spec{
		Path: s.omp, Args: append(args, offFlags...),
		Env: []string{"HOME=" + s.home, "PATH=/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}, Dir: s.work, Start: procgroup.NoReaper,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Ready(ctx); err != nil {
		client.Close()
		t.Fatalf("working Oh My Pi was not ready: %v; %s", err, client.Stderr())
	}
	return client
}

func b09Prompt(t *testing.T, ctx context.Context, client *omprpc.Client, prompt string) {
	t.Helper()
	id, err := client.Prompt(ctx, prompt)
	if err != nil {
		t.Fatalf("working prompt %q: %v", prompt, err)
	}
	for {
		select {
		case event, ok := <-client.Events():
			if !ok {
				t.Fatalf("working Oh My Pi exited: %s", client.Stderr())
			}
			var result omprpc.PromptResult
			if event.Type != omprpc.TypePromptResult || event.Decode(&result) != nil || result.ID != id {
				continue
			}
			if result.Status != omprpc.PromptCompleted {
				t.Fatalf("working prompt %q ended %s: %+v", prompt, result.Status, result.Error)
			}
			return
		case <-ctx.Done():
			t.Fatalf("working prompt %q did not complete: %v; %s", prompt, ctx.Err(), client.Stderr())
		}
	}
}

func b09State(t *testing.T, ctx context.Context, client *omprpc.Client) omprpc.State {
	t.Helper()
	state, err := client.GetState(ctx)
	if err != nil || state.SessionID == "" || state.SessionFile == "" {
		t.Fatalf("working Oh My Pi named no saved session: %+v, %v", state, err)
	}
	return state
}

func (s *b09Session) requireIdentity(t *testing.T, got omprpc.State) {
	t.Helper()
	if got.SessionID != s.state.SessionID || got.SessionFile != s.state.SessionFile ||
		got.Model == nil || got.Model.Provider != "model-gateway" || got.Model.ID != s.model {
		t.Fatalf("working session = %s at %s on %+v; want %s at %s on model-gateway/%s",
			got.SessionID, got.SessionFile, got.Model, s.state.SessionID, s.state.SessionFile, s.model)
	}
}

func (s *b09Session) requestCount() int {
	s.provider.mu.Lock()
	defer s.provider.mu.Unlock()
	return len(s.provider.requests)
}

func (s *b09Session) requestsSince(t *testing.T, from int, path, prompt string) []string {
	t.Helper()
	s.provider.mu.Lock()
	defer s.provider.mu.Unlock()
	var messages []string
	for _, req := range s.provider.requests[from:] {
		if req.Method == http.MethodGet {
			continue
		}
		body := b09Messages(req)
		if req.Method != http.MethodPost || req.Path != path || req.Body["model"] != s.model || !strings.Contains(body, prompt) {
			t.Fatalf("unexpected provider request for %q: %s %s, model %v", prompt, req.Method, req.Path, req.Body["model"])
		}
		messages = append(messages, body)
	}
	return messages
}

func b09Messages(req request) string {
	raw, _ := json.Marshal(req.Body["messages"])
	return string(raw)
}

// Both deployed models use the gateway's Chat Completions wire format. The
// stand-in answers only from the summary on the incoming messages, not from
// the test's expected post or from a fact embedded in the question.
func (s *b09Session) serve(w http.ResponseWriter, req request) {
	if req.Method == http.MethodGet && strings.HasSuffix(req.Path, "/models") {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[]}`)
		return
	}
	if req.Method != http.MethodPost || req.Body["model"] != s.model || (req.Path != b09WorkPath && req.Path != b09SidePath) {
		http.Error(w, "unexpected model route", http.StatusBadRequest)
		return
	}

	messages := b09Messages(req)
	part, finish := map[string]any{"role": "assistant", "content": "Inventory noted."}, "stop"
	switch {
	case req.Path == b09WorkPath && strings.Contains(messages, b09Handoff):
		part["content"] = s.summary
	case req.Path == b09SidePath:
		text := "The archive does not record the crate code."
		if _, tail, ok := strings.Cut(messages, b09SummaryLead); ok {
			code, _, _ := strings.Cut(tail, ".")
			if code != "[not recorded]" {
				text = "The crate code is " + code + "."
			}
		}
		args, _ := json.Marshal(map[string]string{"kind": "answered", "text": text, "needs": ""})
		part = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"index": 0, "id": "call_b09_reply", "type": "function",
			"function": map[string]string{"name": "reply", "arguments": string(args)},
		}}}
		finish = "tool_calls"
	}
	w.Header().Set("Content-Type", "text/event-stream")
	writeChunk := func(fields map[string]any) {
		fields["id"], fields["object"], fields["created"], fields["model"] = "chatcmpl-b09", "chat.completion.chunk", 1, s.model
		raw, _ := json.Marshal(fields)
		fmt.Fprintf(w, "data: %s\n\n", raw)
	}
	writeChunk(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": part, "finish_reason": nil}}})
	writeChunk(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}})
	writeChunk(map[string]any{"choices": []any{}, "usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 1, "total_tokens": 11}})
	fmt.Fprint(w, "data: [DONE]\n\n")
}
