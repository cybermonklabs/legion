//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const answerKindBinary = "answer-kind.test"

// The live driver does not use TestMain's environment or database fixture. When the daemon
// re-execs itself (relay, shim or a pane's wrapper), run that subcommand of the image's real CLI.
// This preserves the production executable lookup and does not override any daemon launch path.
func init() {
	if filepath.Base(os.Args[0]) != answerKindBinary || len(os.Args) < 2 || strings.HasPrefix(os.Args[1], "-") {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	var err error
	switch os.Args[1] {
	case "proof-daemon":
		err = runAnswerKindDaemon(ctx, os.Getenv("ANSWER_KIND_CONFIG"), false)
	case "proof-browser-daemon":
		err = runAnswerKindDaemon(ctx, os.Getenv("ANSWER_KIND_CONFIG"), true)
	case "proof-browser-model":
		err = runAnswerBrowserModel(ctx)
	case "proof-model":
		err = runAnswerKindModel(ctx, os.Getenv("NATS_URLS"))
	case "proof-proxy":
		if len(os.Args) != 4 {
			err = fmt.Errorf("proof-proxy requires its socket and the real runner socket")
		} else {
			err = runAnswerKindProxy(ctx, os.Args[2], os.Args[3])
		}
	default:
		legion := "/opt/legion/bin/legion"
		if os.Getenv("ANSWER_BROWSER_LEGION_BIN") != "" {
			legion, err = answerBrowserCLI()
		}
		if err == nil {
			err = syscall.Exec(legion, append([]string{legion}, os.Args[1:]...), os.Environ())
		}
	}
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// Only this e2e test executable uses the host CLI path. The Kind entry still uses its image CLI.
func answerBrowserCLI() (string, error) {
	path := os.Getenv("ANSWER_BROWSER_LEGION_BIN")
	if !filepath.IsAbs(path) {
		return "", errors.New("ANSWER_BROWSER_LEGION_BIN must name the absolute path of the compiled Legion CLI")
	}
	file, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	self, err := os.Stat("/proc/self/exe")
	if err != nil {
		return "", err
	}
	if !file.Mode().IsRegular() || file.Mode()&0o111 == 0 || os.SameFile(file, self) {
		return "", errors.New("ANSWER_BROWSER_LEGION_BIN must be executable and distinct from the e2e test binary")
	}
	return path, nil
}

var answerBrowserSavedFact = regexp.MustCompile(`\bA3-(?:VIOLET-FINCH-17|AMBER-KITE-42)\b`)

func answerBrowserModel(w http.ResponseWriter, req *http.Request) {
	var body answerKindRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 16<<20)).Decode(&body); err != nil || body.Model != answerKindModel {
		writeInvalidRequest(w, anthropicRefusal("the browser proof serves only its fixture model"))
		return
	}
	var question json.RawMessage
	var fact string
	for _, message := range body.Messages {
		switch message.Role {
		case "user":
			question = message.Content
		case "assistant":
			for _, found := range answerBrowserSavedFact.FindAll(message.Content, -1) {
				if fact != "" && fact != string(found) {
					writeInvalidRequest(w, anthropicRefusal("the stopped transcript supplied both saved facts"))
					return
				}
				fact = string(found)
			}
		}
	}
	if fact != "" && strings.Contains(string(question), "(browser proof ") {
		for _, tool := range body.Tools {
			if tool.Name == "reply" {
				streamAnthropicBlocks(w, body.Model, "tool_use", anthropicToolUse("toolu_a3_answer", "reply", map[string]any{
					"kind": "answered", "text": "The saved marker is " + fact + ".", "needs": "",
				}))
				return
			}
		}
	}
	writeInvalidRequest(w, anthropicRefusal("the browser proof request has no saved fact, current question or reply tool"))
}

func runAnswerBrowserModel(ctx context.Context) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("POST /v1/messages", answerBrowserModel)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	fmt.Printf("browser model listening url=http://%s\n", listener.Addr())
	go func() { <-ctx.Done(); server.Close() }()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func TestAnswerBrowserModelReadsTheSavedAssistantFact(t *testing.T) {
	for _, tc := range []struct {
		name, messages, fact string
	}{
		{"tester", `[{"role":"assistant","content":[{"type":"text","text":"A3-VIOLET-FINCH-17"}]},{"role":"user","content":"Question (browser proof positive)"}]`, "A3-VIOLET-FINCH-17"},
		{"alternate", `[{"role":"assistant","content":[{"type":"text","text":"A3-AMBER-KITE-42"}]},{"role":"user","content":"Question (browser proof control)"}]`, "A3-AMBER-KITE-42"},
		{"question alone is not a saved fact", `[{"role":"user","content":"A3-VIOLET-FINCH-17 (browser proof control)"}]`, ""},
		{"mixed transcripts", `[{"role":"assistant","content":"A3-AMBER-KITE-42 A3-VIOLET-FINCH-17"},{"role":"user","content":"Question (browser proof control)"}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model":%q,"messages":%s,"tools":[{"name":"reply"}]}`, answerKindModel, tc.messages)
			request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			response := httptest.NewRecorder()
			answerBrowserModel(response, request)
			output := response.Body.String()
			answered := response.Code == http.StatusOK && strings.Contains(output, "toolu_a3_answer")
			if answered != (tc.fact != "") || (answered && !strings.Contains(output, tc.fact)) {
				t.Fatalf("stand-in response: status=%d, body=%s; want saved fact %q", response.Code, output, tc.fact)
			}
		})
	}
}

func runAnswerKindDaemon(ctx context.Context, file string, browser bool) error {
	cfg, err := config.Load(file, nil)
	if err != nil {
		return err
	}
	var fixture overrides
	if browser {
		fixture.paneLegion, err = answerBrowserCLI()
		if err != nil {
			return err
		}
		const listenVariable = "LEGION_LISTEN_FD"
		socket, err := listenfd.Inspect(listenVariable, os.Getenv(listenVariable))
		if err != nil {
			return err
		}
		if cfg.Bind != "127.0.0.1" || socket.Addr().IP.String() != cfg.Bind || socket.Addr().Port != cfg.Port {
			return fmt.Errorf("browser fixture requires a held loopback socket at the configured address, got %s", socket)
		}
		listener, err := listenfd.Adopt(socket)
		if err != nil {
			return err
		}
		defer listener.Close()
		if err := os.Unsetenv(listenVariable); err != nil {
			return err
		}
		fixture.listen = func(_, _ string) (net.Listener, error) { return listener, nil }
	}
	gh := httptest.NewServer(answerKindGitHub(cfg.StateDir))
	defer gh.Close()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	fixture.githubAPI = gh.URL
	fixture.workflowTokens = idleRigAppTokens{&workflowTokenRecorder{}}
	if !browser {
		fixture.supervising = func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			go answerKindRules(ctx, cfg.StateDir, sup, log)
		}
	}
	return run(ctx, cfg, log, fixture)
}

// answerKindRules is the fixture's way to raise the daemon's own rule resume, not an operator
// or controller resume. Requests arrive atomically through a file in the scratch daemon pod.
func answerKindRules(ctx context.Context, dir string, sup *supervisor, log *slog.Logger) {
	request := filepath.Join(dir, "answer-kind-rule-request")
	response := filepath.Join(dir, "answer-kind-rule-response")
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		raw, err := os.ReadFile(request)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			log.Error("kind rule fixture cannot read request", "err", err)
			return
		}
		if err := os.Remove(request); err != nil {
			log.Error("kind rule fixture cannot consume request", "err", err)
			return
		}
		var call struct {
			ID     string      `json:"id"`
			Claim  claim.Token `json:"claim"`
			Action string      `json:"action"`
		}
		if err := json.Unmarshal(raw, &call); err != nil {
			log.Error("kind rule fixture cannot decode request", "err", err)
			return
		}
		machine, ok := sup.Machine(call.Claim)
		var result string
		switch {
		case !ok:
			result = "unknown claim"
		case call.Action == "suspend":
			err = machine.Handle(ctx, supervise.RequestSuspend{Claim: call.Claim, By: supervise.SuspendedByDaemon, Reason: "answer runner Kind fixture"})
			if errors.Is(err, supervise.ErrSuspendHeld) {
				err = nil // The script still waits for the claim to publish suspended.
			}
		case call.Action == "resume":
			err = machine.Handle(ctx, supervise.RequestRuleResume{Claim: call.Claim, Reason: "answer runner Kind fixture"})
		default:
			result = "unknown rule action"
		}
		if err != nil {
			result = err.Error()
		}
		data, err := json.Marshal(map[string]string{"id": call.ID, "error": result})
		if err != nil {
			log.Error("kind rule fixture cannot encode response", "err", err)
			return
		}
		if err := os.WriteFile(response+".tmp", data, 0o600); err != nil {
			log.Error("kind rule fixture cannot write response", "err", err)
			return
		}
		if err := os.Rename(response+".tmp", response); err != nil {
			log.Error("kind rule fixture cannot publish response", "err", err)
			return
		}
	}
}

func answerKindGitHub(stateDir string) http.Handler {
	const repo = "/repos/acme/widgets"
	const mainRef = repo + "/git/ref/heads/main"
	const architectRole = repo + "/contents/.legion/roles/architect.md"
	gitDir := filepath.Join(stateDir, "repos", "github.com", "acme", "widgets", ".git")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == repo {
			io.WriteString(w, `{"full_name":"acme/widgets","default_branch":"main","visibility":"public"}`)
			return
		}
		if r.Method == http.MethodGet && (r.URL.Path == mainRef || r.URL.Path == architectRole) {
			// The kind script creates this local clone only after the daemon is ready.
			out, err := exec.CommandContext(r.Context(), "git", "--git-dir="+gitDir, "rev-parse", "--verify", "refs/heads/main").Output()
			if err != nil {
				slog.Error("kind GitHub fixture cannot read the seed branch", "err", err)
				http.Error(w, "cannot read the seed branch", http.StatusInternalServerError)
				return
			}
			seed := strings.TrimSpace(string(out))
			switch {
			case r.URL.Path == mainRef && r.URL.RawQuery == "":
				fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, seed)
				return
			case r.URL.Path == architectRole && r.URL.RawQuery == "ref="+seed:
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
		}
		// Do not forward an unhandled call to GitHub.
		slog.Info("kind GitHub fixture refusal", "method", r.Method, "path", r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
}

func TestAnswerRunnerKindGitHubServesSeedRoleLookup(t *testing.T) {
	stateDir := t.TempDir()
	handler := answerKindGitHub(stateDir)
	repo := filepath.Join(stateDir, "repos", "github.com", "acme", "widgets")
	git := fixturegit.Isolated(t, stateDir)
	git.Run(stateDir, fixturegit.InitWorkTree(repo, "main")...)
	git.Run(repo, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "seed")
	seed := git.Run(repo, "git", "rev-parse", "HEAD")
	call := func(method, target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(method, target, nil))
		return w
	}

	const headPath = "/repos/acme/widgets/git/ref/heads/main"
	const rolePath = "/repos/acme/widgets/contents/.legion/roles/architect.md"
	t.Run("seed branch", func(t *testing.T) {
		w := call(http.MethodGet, headPath)
		var ref struct {
			Ref    string `json:"ref"`
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &ref); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || ref.Ref != "refs/heads/main" || ref.Object.SHA != seed {
			t.Fatalf("GET %s = %d %s; want main at seed %s", headPath, w.Code, w.Body, seed)
		}
	})
	t.Run("missing architect role at seed", func(t *testing.T) {
		w := call(http.MethodGet, rolePath+"?ref="+seed)
		if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") != "application/json" ||
			strings.TrimSpace(w.Body.String()) != `{"message":"Not Found"}` {
			t.Fatalf("GET %s at seed = %d %s %s; want the GitHub JSON 404 for a missing role file", rolePath, w.Code, w.Header().Get("Content-Type"), w.Body)
		}
	})
	t.Run("unrelated requests remain refused", func(t *testing.T) {
		for _, req := range []struct{ method, target string }{
			{http.MethodGet, "/repos/acme/other/git/ref/heads/main"},
			{http.MethodGet, rolePath + "?ref=main"},
			{http.MethodGet, "/repos/acme/widgets/contents/.legion/roles/tester.md?ref=" + seed},
			{http.MethodPost, headPath},
		} {
			w := call(req.method, req.target)
			if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") == "application/json" {
				t.Errorf("%s %s = %d %s %s; want the fixture's refusal", req.method, req.target, w.Code, w.Header().Get("Content-Type"), w.Body)
			}
		}
	})
}

const answerKindAsker = "answer-kind-asker"
const answerKindModel = "claude-sonnet-5-5"
const answerKindWarm = "A27 seed turn complete."

// Each answer carries its own marker. The most recent marked user message is the question,
// not a marker that remains in the resumed session from a previous batch.
var answerKindMarker = regexp.MustCompile(`\bA27-(four|oom|after|watch|cancel|blocked|fenceprobe|crash)-[1-4]\b`)

type answerKindRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Name string `json:"name"`
	} `json:"tools"`
}

func (r answerKindRequest) marker() string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == "user" {
			if id := answerKindMarker.Find(r.Messages[i].Content); id != nil {
				return string(id)
			}
		}
	}
	return ""
}

type answerKindCall struct {
	Active int `json:"active"`
	Total  int `json:"total"`
}

type answerKindModelRig struct {
	mu           sync.Mutex
	calls        map[string]answerKindCall
	release      chan struct{}
	once         sync.Once
	replies      []listenerwire.Envelope
	watchRelease chan struct{}
	watchOnce    sync.Once
}

func (m *answerKindModelRig) call(id string, delta int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	call := m.calls[id]
	call.Active += delta
	if delta > 0 {
		call.Total++
	}
	m.calls[id] = call
}

func (m *answerKindModelRig) messages(w http.ResponseWriter, req *http.Request) {
	var body answerKindRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 16<<20)).Decode(&body); err != nil || body.Model != answerKindModel {
		writeInvalidRequest(w, anthropicRefusal("the kind proof serves only its fixture model"))
		return
	}
	// The panes get an ordinary text turn. The engine must supply both its question and a reply
	// tool, so a missing/corrupted question cannot accidentally satisfy the barrier.
	if req.URL.Path == "/pane/v1/messages" {
		streamAnthropicBlocks(w, body.Model, "end_turn", anthropicText(answerKindWarm))
		return
	}
	id := body.marker()
	hasReply := false
	for _, tool := range body.Tools {
		hasReply = hasReply || tool.Name == "reply"
	}
	if id == "" || !hasReply {
		writeInvalidRequest(w, anthropicRefusal("the answer has no A27 question marker or reply tool"))
		return
	}
	m.call(id, 1)
	defer m.call(id, -1)
	switch {
	case strings.HasPrefix(id, "A27-four-"):
		select {
		case <-m.release:
		case <-req.Context().Done():
			return
		}
	case strings.HasPrefix(id, "A27-watch-") && id != "A27-watch-1":
		select {
		case <-m.watchRelease:
		case <-req.Context().Done():
			return
		}
	case strings.HasPrefix(id, "A27-oom-"), strings.HasPrefix(id, "A27-crash-"), id == "A27-watch-1", id == "A27-cancel-1":
		// No success or error is sent for this batch. The container exit must break the request.
		<-req.Context().Done()
		return
	}
	streamAnthropicBlocks(w, body.Model, "tool_use", anthropicToolUse("toolu_"+id, "reply", map[string]any{
		"kind": "answered", "text": "Answered " + id, "needs": "",
	}))
}

func (m *answerKindModelRig) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, prefix := range []string{"/pane", "/answer"} {
		mux.HandleFunc("POST "+prefix+"/v1/messages", m.messages)
		mux.HandleFunc("POST "+prefix+"/v1/messages/count_tokens", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"input_tokens":1000}`)
		})
	}
	mux.HandleFunc("GET /calls", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		json.NewEncoder(w).Encode(m.calls)
	})
	mux.HandleFunc("POST /release", func(w http.ResponseWriter, _ *http.Request) {
		m.once.Do(func() { close(m.release) })
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /release-watch", func(w http.ResponseWriter, _ *http.Request) {
		m.watchOnce.Do(func() { close(m.watchRelease) })
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /replies", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		json.NewEncoder(w).Encode(m.replies)
	})
	return mux
}

func newAnswerKindModel() *answerKindModelRig {
	return &answerKindModelRig{
		calls: make(map[string]answerKindCall), replies: []listenerwire.Envelope{},
		release: make(chan struct{}), watchRelease: make(chan struct{}),
	}
}

func runAnswerKindModel(ctx context.Context, natsURL string) error {
	m := newAnswerKindModel()
	nc, err := nats.Connect(natsURL, nats.Timeout(5*time.Second))
	if err != nil {
		return err
	}
	defer nc.Close()
	// Read the asker copy the real Envoy listener relays. Count by the original send's event ID,
	// never by a reply's text or by the daemon's self-report.
	if _, err := nc.Subscribe("notifications.envoy.deliver."+answerKindAsker, func(msg *nats.Msg) {
		// The listener requires this acknowledgement for connection probes and deliveries.
		// Record the envelope before acknowledging it, as the live proof's inbox does.
		defer func() {
			if msg.Reply != "" {
				msg.Respond([]byte("done"))
			}
		}()
		var reply listenerwire.Envelope
		if err := json.Unmarshal(msg.Data, &reply); err != nil || reply.InReplyTo == "" {
			return
		}
		m.mu.Lock()
		m.replies = append(m.replies, reply)
		m.mu.Unlock()
	}); err != nil {
		return err
	}
	if err := nc.FlushTimeout(5 * time.Second); err != nil {
		return err
	}
	server := &http.Server{Addr: ":9080", Handler: m.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { <-ctx.Done(); server.Close() }()
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func TestAnswerRunnerKindModelUsesNewestQuestion(t *testing.T) {
	t.Parallel()
	var req answerKindRequest
	if err := json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"A27-four-1"},{"role":"user","content":[{"type":"text","text":"A27-oom-2"}]},{"role":"assistant","content":"A27-four-1"}]}`), &req); err != nil {
		t.Fatal(err)
	}
	if got := req.marker(); got != "A27-oom-2" {
		t.Fatalf("question marker = %q, want the current user's question A27-oom-2", got)
	}
}

func holdAnswerKindModelCall(t *testing.T, model *answerKindModelRig, handler http.Handler, ctx context.Context, id string) <-chan string {
	t.Helper()
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%q}],"tools":[{"name":"reply"}]}`, answerKindModel, id)
	req := httptest.NewRequestWithContext(ctx, "POST", "/answer/v1/messages", strings.NewReader(body))
	done := make(chan string, 1)
	go func() {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		done <- w.Body.String()
	}()
	testwait.Eventually(t, id+" to be held", func() bool {
		model.mu.Lock()
		defer model.mu.Unlock()
		return model.calls[id] == (answerKindCall{Active: 1, Total: 1})
	})
	return done
}

func TestAnswerRunnerKindModelHoldsUntilReleaseOrDisconnect(t *testing.T) {
	t.Parallel()
	model := newAnswerKindModel()
	handler := model.handler()
	released := holdAnswerKindModelCall(t, model, handler, t.Context(), "A27-four-1")
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	interrupted := holdAnswerKindModelCall(t, model, handler, ctx, "A27-oom-1")
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/release", nil))
	if body := testwait.Receive(t, "the released Anthropic stream", released); !strings.Contains(body, "Answered A27-four-1") || !strings.Contains(body, "event: message_stop") {
		t.Fatalf("the released response does not contain the reply tool call and message_stop:\n%s", body)
	}
	disconnect()
	if body := testwait.Receive(t, "the disconnected handler to return", interrupted); body != "" {
		t.Fatalf("the interrupted response wrote bytes: %q", body)
	}
}

func TestAnswerRunnerKindModelWatchReleasesOnlyPeers(t *testing.T) {
	t.Parallel()
	model := newAnswerKindModel()
	handler := model.handler()
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	target := holdAnswerKindModelCall(t, model, handler, ctx, "A27-watch-1")
	peer := holdAnswerKindModelCall(t, model, handler, t.Context(), "A27-watch-2")
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/release", nil))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/release-watch", nil))
	if body := testwait.Receive(t, "the released watch peer", peer); !strings.Contains(body, "Answered A27-watch-2") || !strings.Contains(body, "event: message_stop") {
		t.Fatalf("the watch peer did not receive a reply tool call and message_stop:\n%s", body)
	}
	disconnect()
	if body := testwait.Receive(t, "the disconnected watch target", target); body != "" {
		t.Fatalf("the watch target received a reply without a runner stop: %q", body)
	}
}
