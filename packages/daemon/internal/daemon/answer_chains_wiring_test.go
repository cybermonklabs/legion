package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// chainWiring uses the stopped machine, real store and question hand-off of answer_wiring_test.
// Its engine call is replaceable, but the per-question chain read is the one attachAnswers uses.
type chainWiring struct {
	st             *store.Store
	s              *supervision
	c              supervise.ClaimView
	cfg            config.Config
	w              *workflowRuntime
	omp, dir, file string
	environ        []string
	log            testlog.Buffer
}

func newChainWiring(t *testing.T) *chainWiring {
	t.Helper()
	omp, err := filepath.EvalSymlinks(testbin.OMP(t))
	if err != nil {
		t.Fatal(err)
	}
	st, s, m := answerMachine(t, fake.NewRuntime(), supervise.StateSuspended, supervise.SuspendedByOperator)
	r := &chainWiring{st: st, s: s, c: m.View(), omp: omp, dir: t.TempDir()}
	r.file = writeChainWiringFile(t, r.dir, "2026-12-06T00-00-00.000Z_"+r.c.Session+".jsonl", "")
	r.cfg = config.Config{
		Project: strings.ToUpper(r.c.Project), StateDir: t.TempDir(), OmpInvocation: shellprefix.Word(omp),
		Answers: &config.Answers{}, RoleConfigFiles: map[claim.Role][]string{},
		Runtime: config.Runtime{Tmux: &config.Tmux{}},
	}
	r.environ = []string{"LEGION_OMP_PATH=" + omp, "PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=" + t.TempDir(), "LANG=C.UTF-8"}
	r.w = &workflowRuntime{
		pool: st.Pool(), records: projectRecords{project: r.cfg.Project, Store: record.NewStore()},
		answers: &answering{start: procgroup.NoReaper}, log: slog.New(slog.NewJSONHandler(&r.log, nil)),
	}
	testbin.OMPHome(t, omp, answerChainsHome(r.dir))
	return r
}

func (r *chainWiring) loop(t *testing.T, runAnswer func(context.Context, answer.Request) (answer.Reply, error), configure ...func(*answerloop.Config)) *answerloop.Loop {
	t.Helper()
	cfg := answerQuestionLoopConfig(t, r.st, r.s, r.c, r.file, r.cfg, plan{project: r.c.Project},
		r.w.answerWithChains(r.cfg, r.st, r.dir, r.environ, runAnswer))
	cfg.Log = r.w.log
	for _, change := range configure {
		change(&cfg)
	}
	loop, err := answerloop.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runAnswerLoop(t, t.Context(), loop)
	return loop
}

func writeChainWiringFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// printedChains is an independent read by the pinned Oh My Pi, under the launch's whole list,
// parsed in the key order Oh My Pi printed. It fails the test where that read holds no chain under
// one of keys, each a key the fixture must exercise.
func (r *chainWiring) printedChains(t *testing.T, overlays []string, keys ...string) answer.FallbackChains {
	t.Helper()
	home := t.TempDir()
	testbin.OMPHome(t, r.omp, home)
	cmd := exec.CommandContext(testwait.Context(t), r.omp, "config", "get", "retry.fallbackChains", "--json")
	cmd.Dir = "/"
	cmd.Env = append(append([]string{}, r.environ...), "HOME="+home, "PI_CONFIG_FILES="+strings.Join(overlays, ":"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Oh My Pi config get under PI_CONFIG_FILES=%q: %v\n%s", strings.Join(overlays, ":"), err, out)
	}
	var printed struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(out, &printed); err != nil {
		t.Fatalf("Oh My Pi printed %q: %v", out, err)
	}
	chains, err := answer.ParseFallbackChains(printed.Value)
	if err != nil {
		t.Fatalf("Oh My Pi printed chains %s: %v", printed.Value, err)
	}
	// The keyed copy only checks the fixture; the chains a test compares keep Oh My Pi's order.
	var keyed map[string][]string
	if err := json.Unmarshal(printed.Value, &keyed); err != nil {
		t.Fatalf("Oh My Pi printed chains %s: %v", printed.Value, err)
	}
	for _, key := range keys {
		if len(keyed[key]) == 0 {
			t.Fatalf("Oh My Pi's chains %s have no %s chain; the fixture must exercise that key", printed.Value, key)
		}
	}
	return chains
}

func captureChainRequest(seen chan<- answer.Request) func(context.Context, answer.Request) (answer.Reply, error) {
	return func(_ context.Context, req answer.Request) (answer.Reply, error) {
		seen <- req
		return answer.Reply{Kind: answer.Answered, Text: "The test passed."}, nil
	}
}

func TestAStoppedAgentsAnswerCarriesTheChainsOhMyPiReadsFromItsWholeOverlayList(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"the roles own overlay", "an experiment arms overlay", "operator and role keys compose"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newChainWiring(t)
			own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: [anthropic/claude-opus-5-5, openai/gpt-5.2]\n")
			r.cfg.RoleConfigFiles[r.c.Role] = []string{own}
			overlays := []string{own}
			keys := []string{"default"}
			switch name {
			case "an experiment arms overlay":
				arm := writeChainWiringFile(t, r.dir, "arm.yml", "retry:\n  fallbackChains:\n    slow: [anthropic/claude-sonnet-5-5]\n")
				r.cfg.Projects = map[string]config.Project{r.cfg.Project: {Experiments: []config.Experiment{{
					Name: "answer-chains", Unit: config.ExperimentTree, Mode: config.ExperimentOn, OnVariant: "treatment",
					Variants: []config.Variant{{Name: "treatment", ConfigFiles: []string{arm}}},
				}}}}
				// The assignment belongs to the tree, not the asking issue. A reader that uses the
				// issue key for both misses the arm, even though it can read the role's own chain.
				root := r.cfg.Project + "-2"
				if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					records := record.NewStore()
					issue, err := records.Issue(ctx, tx, r.c.Issue)
					if err != nil {
						return err
					}
					tree := *issue
					tree.Key, tree.Tree = root, root
					if err := records.PutIssue(ctx, tx, tree); err != nil {
						return err
					}
					issue.Tree = root
					if err := records.PutIssue(ctx, tx, *issue); err != nil {
						return err
					}
					now := time.Now()
					_, err = records.PutAssignments(ctx, tx, root, []record.Assignment{{
						Experiment: "answer-chains", Unit: "tree", Variant: "treatment", Mode: "on", DrawnAt: &now,
					}})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				overlays = append(overlays, arm)
				keys = append(keys, "slow")
			case "operator and role keys compose":
				operator := writeChainWiringFile(t, r.dir, "operator.yml", "retry:\n  fallbackChains:\n    slow: [openai/gpt-5.2]\n")
				r.cfg.Runtime.Tmux.PiConfigFiles = []string{operator}
				overlays = []string{operator, own}
				keys = append(keys, "slow")
			}
			want := r.printedChains(t, overlays, keys...)
			seen := make(chan answer.Request, 1)
			loop := r.loop(t, captureChainRequest(seen))
			receiveAnswerQuestion(t, loop, r.c, "whole-list")
			got := testwait.Receive(t, "the stopped agent's engine request", seen)
			if got.Agent.Role != r.c.Role || got.Agent.Issue != r.c.Issue || !reflect.DeepEqual(got.FallbackChains, want) {
				t.Fatalf("engine request for %+v carries chains %v, want role %s, issue %s and Oh My Pi's %v", got.Agent, got.FallbackChains, r.c.Role, r.c.Issue, want)
			}
		})
	}
}

func TestAnUnreadableAskingRoleOverlayLeavesTheAnswerWithoutChainsAndLogsItsFileAndRole(t *testing.T) {
	t.Parallel()
	r := newChainWiring(t)
	own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: [anthropic/claude-sonnet-5-5]\n")
	missing := filepath.Join(r.dir, "unreadable.yml")
	r.cfg.RoleConfigFiles[r.c.Role] = []string{own, missing}
	seen := make(chan answer.Request, 1)
	loop := r.loop(t, captureChainRequest(seen))
	receiveAnswerQuestion(t, loop, r.c, "unreadable")
	if got := testwait.Receive(t, "the request without a partial chain", seen); !reflect.DeepEqual(got.FallbackChains, answer.FallbackChains{}) {
		t.Fatalf("engine request carries %v, want the zero value, no chain: one overlay cannot be read", got.FallbackChains)
	}
	lines := loggedMessages(t, r.log.String(), "answer chains: the daemon cannot read an overlay of the asking role, so its question carries no fallback chains")
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["role"] != string(r.c.Role) || lines[0]["file"] != missing || lines[0]["error"] == nil {
		t.Fatalf("log = %v, want one warning naming %s, %s and the read error", lines, r.c.Role, missing)
	}
}

func TestTheAskingAgentsChainReadUsesTheAnswersStarterExactlyOnce(t *testing.T) {
	t.Parallel()
	r := newChainWiring(t)
	own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: [anthropic/claude-sonnet-5-5]\n")
	r.cfg.RoleConfigFiles[r.c.Role] = []string{own}
	want := r.printedChains(t, []string{own})
	started := make(chan *exec.Cmd, 2)
	r.w.answers.start = func(cmd *exec.Cmd) (func(), error) {
		started <- cmd
		return procgroup.NoReaper(cmd)
	}
	seen := make(chan answer.Request, 1)
	loop := r.loop(t, captureChainRequest(seen))
	receiveAnswerQuestion(t, loop, r.c, "starter")
	got := testwait.Receive(t, "the engine request after its chain read", seen)
	if !reflect.DeepEqual(got.FallbackChains, want) {
		t.Fatalf("engine request carries %v, want Oh My Pi's %v", got.FallbackChains, want)
	}
	if len(started) != 1 {
		t.Fatalf("the question started %d commands through the answer's starter, want exactly one chain read", len(started))
	}
	cmd := <-started
	if want := []string{"/bin/sh", "-c", "exec " + r.cfg.OmpInvocation + " config get retry.fallbackChains --json"}; !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("starter ran %q, want %q", cmd.Args, want)
	}
	if files, _ := envValue(cmd.Env, "PI_CONFIG_FILES"); files != own {
		t.Errorf("starter's PI_CONFIG_FILES = %q, want %q", files, own)
	}
	if home, _ := envValue(cmd.Env, "HOME"); home != answerChainsHome(r.dir) || cmd.Dir != "/" {
		t.Errorf("starter's HOME = %q and directory = %q, want %q and /", home, cmd.Dir, answerChainsHome(r.dir))
	}
}

func TestEachQuestionReadsTheAskingRolesChainsAgain(t *testing.T) {
	t.Parallel()
	r := newChainWiring(t)
	own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: [anthropic/claude-sonnet-5-5]\n")
	r.cfg.RoleConfigFiles[r.c.Role] = []string{own}
	seen := make(chan answer.Request, 1)
	loop := r.loop(t, captureChainRequest(seen))
	for i, selector := range []string{"anthropic/claude-sonnet-5-5", "openai/gpt-5.2"} {
		writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains:\n    default: ["+selector+"]\n")
		receiveAnswerQuestion(t, loop, r.c, fmt.Sprintf("question-%d", i))
		if got := testwait.Receive(t, "the engine request with the current chain", seen); !reflect.DeepEqual(got.FallbackChains, r.printedChains(t, []string{own})) {
			t.Fatalf("question %d carries stale chains %v, want the current overlay's %s", i, got.FallbackChains, selector)
		}
	}
}

// TestARefusedAnswerUsesTheNextModelOfTheAskingRolesChainAndPostsItsReply answers the stopped
// tester through the engine and the pinned Oh My Pi, and the stand-in of the session's model
// refuses the answer's first call. Each case's overlay gives the session's model a chain to a
// stand-in Anthropic model, and that stand-in's reply names the model the call asked for, so the
// posted reply shows which model answered. The tied cases give the session's model two keys with
// different chains: the plain selector and the same selector with a leading space, which Oh My
// Pi trims, so both keys match at the same priority and their order alone decides the chain
// (answer's TestFallbackChainKeyOrderDecidesTiedModelSelection). The plain key sorts after the
// spaced one, so a daemon that sorts the keys, or otherwise loses Oh My Pi's order, answers
// "plain key before spaced key" on the wrong model.
func TestARefusedAnswerUsesTheNextModelOfTheAskingRolesChainAndPostsItsReply(t *testing.T) {
	t.Parallel()
	const plain = `"openai/gpt-5.2": ["anthropic/claude-haiku-5-5"]`
	const spaced = `" openai/gpt-5.2": ["anthropic/claude-sonnet-5-5"]`
	const answered = " answered the stopped tester."
	for _, tc := range []struct{ name, chains, model string }{
		{name: "an ordinary chain", chains: `{"openai/gpt-5.2": ["anthropic/claude-sonnet-5-5"]}`, model: "claude-sonnet-5-5"},
		{name: "plain key before spaced key", chains: "{" + plain + ", " + spaced + "}", model: "claude-haiku-5-5"},
		{name: "spaced key before plain key", chains: "{" + spaced + ", " + plain + "}", model: "claude-sonnet-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newChainWiring(t)
			var firstCalls, secondCalls atomic.Int32
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" {
					t.Errorf("unexpected first endpoint request %s %s", req.Method, req.URL.Path)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				firstCalls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"gpt-5.2\",\"output\":[]}}\n\n"+
					"event: response.failed\ndata: {\"type\":\"response.failed\",\"sequence_number\":1,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":1,\"status\":\"failed\",\"model\":\"gpt-5.2\",\"output\":[],\"error\":{\"code\":\"invalid_request_error\",\"message\":\"The first model refuses this request.\"},\"usage\":{\"input_tokens\":1,\"output_tokens\":0,\"total_tokens\":1,\"input_tokens_details\":{\"cached_tokens\":0},\"output_tokens_details\":{\"reasoning_tokens\":0}}}}\n\n")
			}))
			t.Cleanup(first.Close)
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if strings.HasSuffix(req.URL.Path, "/count_tokens") {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"input_tokens":1}`)
					return
				}
				if req.Method != http.MethodPost || req.URL.Path != "/v1/messages" {
					t.Errorf("unexpected second endpoint request %s %s", req.Method, req.URL.Path)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				secondCalls.Add(1)
				var body struct {
					Model string `json:"model"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Model != tc.model {
					t.Errorf("fallback model request = %+v, %v, want %s for the chains %s", body, err, tc.model, tc.chains)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				event := func(name, data string) { _, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
				event("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`, body.Model))
				event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"reply_1","name":"reply","input":{}}}`)
				input, _ := json.Marshal(map[string]string{"kind": "answered", "text": body.Model + answered})
				event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input))
				event("content_block_stop", `{"type":"content_block_stop","index":0}`)
				event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":1}}`)
				event("message_stop", `{"type":"message_stop"}`)
			}))
			t.Cleanup(second.Close)
			key := writeChainWiringFile(t, r.dir, "model.key", "stand-in-key\n")
			routes := writeChainWiringFile(t, r.dir, "models.yml", "providers:\n"+
				"  openai:\n    api: openai-responses\n    apiKey: stand-in-key\n    baseUrl: "+first.URL+"/v1\n    models:\n      - {id: gpt-5.2, name: First, reasoning: false, maxTokens: 4000}\n"+
				"  anthropic:\n    api: anthropic-messages\n    apiKey: stand-in-key\n    baseUrl: "+second.URL+"\n    models:\n"+
				"      - {id: claude-sonnet-5-5, name: Second, reasoning: false, maxTokens: 4000}\n"+
				"      - {id: claude-haiku-5-5, name: Other second, reasoning: false, maxTokens: 4000}\n")
			r.cfg.Answers = &config.Answers{
				RoutesFile: routes,
				Providers: map[config.AnswerProvider]config.AnswerEndpoint{
					"openai":    {BaseURL: first.URL + "/v1", Credential: config.AnswerCredential{File: key}},
					"anthropic": {BaseURL: second.URL, Credential: config.AnswerCredential{File: key}},
				},
				Prices: map[string]config.AnswerPrice{
					"openai/gpt-5.2":              {Input: 3, Output: 15, CacheWrite: 3.75, CacheRead: 0.3},
					"anthropic/claude-sonnet-5-5": {Input: 1, Output: 5, CacheWrite: 1.25, CacheRead: 0.1},
					"anthropic/claude-haiku-5-5":  {Input: 1, Output: 5, CacheWrite: 1.25, CacheRead: 0.1},
				},
				Bounds: config.AnswerBounds{Answer: 2 * time.Minute, ModelCalls: 2, OutputTokens: 4000, GHCall: time.Second, GHCalls: 1, GHOutputChars: 1000},
			}
			// The chains are JSON, which YAML reads as a flow mapping in the same key order.
			own := writeChainWiringFile(t, r.dir, "tester.yml", "retry:\n  fallbackChains: "+tc.chains+"\n")
			r.cfg.RoleConfigFiles[r.c.Role] = []string{own}
			want, err := answer.ParseFallbackChains([]byte(tc.chains))
			if err != nil {
				t.Fatal(err)
			}
			if printed := r.printedChains(t, []string{own}); !reflect.DeepEqual(printed, want) {
				t.Fatalf("Oh My Pi read the overlay's chains %s as %v; the case needs each of its keys, in its order", tc.chains, printed)
			}
			// A files-store conversation of the stopped agent, in this test's own directory, on the
			// first model with a concrete thinking level so no classifier makes another model call.
			session := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":"2026-12-06T00:00:00.000Z","cwd":%q}`+"\n", r.c.Session, r.dir) +
				`{"id":"e0000001","parentId":null,"timestamp":"2026-12-06T00:00:00.000Z","type":"model_change","model":"openai/gpt-5.2"}` + "\n" +
				`{"id":"e0000002","parentId":"e0000001","timestamp":"2026-12-06T00:00:00.000Z","type":"thinking_level_change","thinkingLevel":"off"}` + "\n" +
				`{"id":"e0000003","parentId":"e0000002","timestamp":"2026-12-06T00:00:00.000Z","type":"message","message":{"role":"user","content":[{"type":"text","text":"Remember the test."}],"timestamp":1}}` + "\n" +
				`{"id":"e0000004","parentId":"e0000003","timestamp":"2026-12-06T00:00:00.000Z","type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Remembered."}],"api":"openai-responses","provider":"openai","model":"gpt-5.2","usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"stop","timestamp":2}}` + "\n"
			writeChainWiringFile(t, r.dir, filepath.Base(r.file), session)
			testbin.OMPHome(t, r.omp, filepath.Join(r.dir, "home"))
			host, err := answer.ReadHostOMP(t.Context(), r.cfg.OmpInvocation, func(name string) string { value, _ := envValue(r.environ, name); return value }, procgroup.NoReaper)
			if err != nil {
				t.Fatal(err)
			}
			engine, err := answer.New(answer.Config{OMP: host, Dir: r.dir, Answers: *r.cfg.Answers, Environ: r.environ, Start: r.w.answers.start, Log: r.w.log})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(engine.Close)
			posted := make(chan string, 1)
			client := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					t.Errorf("read the posted answer: %v", err)
				}
				posted <- string(body)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":"second-model-reply"}`)
			}))
			t.Cleanup(client.Close)
			loop := r.loop(t, engine.Answer, func(cfg *answerloop.Config) {
				cfg.Dispatch = dispatch.New(client.URL, dispatch.BearerTransport("test", nil))
			})
			receiveAnswerQuestion(t, loop, r.c, "refused-first-model")
			text := tc.model + answered
			testwait.Eventually(t, "the fallback model's answer posted", func() bool {
				id := answerloop.QuestionID(r.c.Project, "dispatch:refused-first-model", string(r.c.Token))
				q, found, err := r.st.Question(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if found && q.State == store.QuestionPassedOn {
					t.Fatalf("the answer was passed on instead of answered: %+v\n%s", q, r.log.String())
				}
				if !found || q.State != store.QuestionPosted {
					return false
				}
				if q.ReplyText != text {
					t.Fatalf("posted answer = %q, want %s's %q for the chains %s", q.ReplyText, tc.model, text, tc.chains)
				}
				return true
			})
			if body := testwait.Receive(t, "the fallback model's reply posted to Dispatch", posted); !strings.Contains(body, text) {
				t.Fatalf("Dispatch post = %s, want %s's %q", body, tc.model, text)
			}
			if firstCalls.Load() != 1 || secondCalls.Load() != 1 {
				t.Fatalf("model calls: first %d, fallback %d; want one refusal and one reply from %s", firstCalls.Load(), secondCalls.Load(), tc.model)
			}
		})
	}
}
