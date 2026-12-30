//go:build e2e && linux

package daemon

import (
	"bytes"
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
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenfd"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const answerBrowserModelID = "claude-sonnet-5-5"

func init() {
	if filepath.Base(os.Args[0]) != "answer-browser.test" || len(os.Args) < 2 {
		return
	}
	var serve func(context.Context) error
	switch os.Args[1] {
	case "proof-browser-daemon":
		serve = runAnswerBrowserDaemon
	case "proof-browser-model":
		serve = runAnswerBrowserModel
	default:
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	err := serve(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runAnswerBrowserDaemon(ctx context.Context) error {
	cfg, err := config.Load(os.Getenv("ANSWER_BROWSER_CONFIG"), nil)
	if err != nil {
		return err
	}
	if cfg.Runtime.Name != "tmux" || !cfg.DispatchTokenBroker || cfg.Answers != nil {
		return errors.New("the stock brokered tmux configuration must have answers off")
	}
	switch os.Getenv("ANSWER_BROWSER_ANSWERS") {
	case "", "on":
		fixture, err := config.Load(os.Getenv("ANSWER_BROWSER_FIXTURE_ANSWERS"), nil)
		if err != nil {
			return err
		}
		if fixture.Answers == nil || fixture.DispatchTokenBroker {
			return errors.New("browser fixture needs the answer settings resolved without the tmux broker restriction")
		}
		cfg.Answers = fixture.Answers
	case "off":
		if os.Getenv("ANSWER_BROWSER_FIXTURE_ANSWERS") != "" {
			return errors.New("answers-off control requires the answer settings to be absent")
		}
	default:
		return errors.New("browser fixture needs answers mode on or off")
	}
	expectedStore := os.Getenv("ANSWER_BROWSER_ARCHITECT_STORE")
	if expectedStore != "" && cfg.Runtime.Tmux.SessionStore() != expectedStore {
		return fmt.Errorf("the served fixture requires %s conversations, got %s", expectedStore, cfg.Runtime.Tmux.SessionStore())
	}

	legion, err := clikit.Sibling("legion")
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
	if err := seedAnswerArchitects(ctx, cfg); err != nil {
		return err
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets" {
			_, _ = io.WriteString(w, `{"full_name":"acme/widgets","default_branch":"main","visibility":"public"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}))
	defer github.Close()
	return run(ctx, cfg, log, overrides{
		listen:         handed(listener),
		paneLegion:     legion,
		githubAPI:      github.URL,
		workflowTokens: idleRigAppTokens{&workflowTokenRecorder{}},
		checkLaunch: func(_ context.Context, c supervise.Claim) error {
			log.Error("answer browser fixture: worker launch attempted", "claim", c.Token, "issue", c.Issue)
			if os.Getenv("ANSWER_BROWSER_ARCHITECTS") != "[]" {
				return nil
			}
			return errors.New("the stopped-answer browser fixture may start no worker")
		},
	})
}

func seedAnswerArchitects(ctx context.Context, cfg config.Config) error {
	var agents []struct{ Issue, Session, Path, Fact string }
	if err := json.Unmarshal([]byte(os.Getenv("ANSWER_BROWSER_ARCHITECTS")), &agents); err != nil {
		return fmt.Errorf("read the parked architects: %w", err)
	}
	if len(agents) == 0 {
		return nil
	}
	database, err := pgx.ParseConfig(cfg.PostgresDSN)
	if err != nil || database.Host != "127.0.0.1" || database.Database != "legion" || len(agents) != 2 {
		return errors.New("the architect fixture needs two conversations and its local disposable Legion database")
	}
	if agents[0].Issue != agents[1].Issue || agents[0].Session == agents[1].Session || agents[0].Path == agents[1].Path {
		return errors.New("the fixture needs two different saved sessions on the same issue")
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		return err
	}
	defer s.Close()
	s.Pool().UseProject(cfg.Project)
	if _, err := s.Migrate(ctx); err != nil {
		return err
	}
	if file := cfg.Runtime.Tmux.SessionDSN(); file != "" {
		dsn, err := ompsessions.ReadDSN(file)
		if err != nil {
			return err
		}
		address, err := pgx.ParseConfig(dsn)
		if err != nil || address.Host != database.Host || address.Port != database.Port || address.Database != "conversations" {
			return errors.New("the architect fixture needs its local disposable conversation database")
		}
		conversations, err := ompsessions.ConnectURL(ctx, dsn)
		if err != nil {
			return err
		}
		defer conversations.Close(context.Background())
		for _, agent := range agents {
			content, err := os.ReadFile(agent.Path)
			if err != nil {
				return err
			}
			if agent.Fact == "" || bytes.Count(content, []byte(agent.Fact)) != 1 {
				return fmt.Errorf("the PostgreSQL fixture needs one distinct saved fact for %s", agent.Session)
			}
			if _, err := ompsessions.Import(ctx, conversations, agent.Path, content, time.Now()); err != nil {
				return err
			}
			stored, found, err := ompsessions.Read(ctx, conversations, agent.Path)
			if err != nil {
				return err
			}
			if !found || !bytes.Equal(stored, content) {
				return fmt.Errorf("the PostgreSQL conversation does not match the saved transcript of %s", agent.Session)
			}
			decoy := bytes.Replace(content, []byte(agent.Fact), []byte("FACT-file-decoy"), 1)
			if err := os.WriteFile(agent.Path, decoy, 0o600); err != nil {
				return err
			}
		}
	}
	agent := agents[0]
	token, err := claim.NewToken(project, agent.Issue, claim.RoleArchitect)
	if err != nil {
		return err
	}
	if err := store.Transact(ctx, s.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, record.NewStore(), record.Issue{
			Key: agent.Issue, Tree: agent.Issue, Project: cfg.Project, Title: "Parked architect",
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1,
			Status: "backlog", DispatchStatus: "backlog",
		}, phase.Done)
		return err
	}); err != nil {
		return err
	}
	if _, err := s.OpenTreeLifecycle(ctx, project, agent.Issue, treelifecycle.AuthorityWorkflow); err != nil {
		return err
	}
	c, err := s.AdmitClaim(ctx, supervise.Claim{
		Token: token, Project: project, Tree: agent.Issue, Issue: agent.Issue, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateQueued, Session: agent.Session, SessionFile: agent.Path,
	})
	if err != nil {
		return err
	}
	if c.Over || !c.RunsNothing() || c.Locator != nil || c.Session != agent.Session {
		return fmt.Errorf("the seed is not the parked claim for %s's saved session", agent.Issue)
	}
	return nil
}

var answerBrowserSavedFact = regexp.MustCompile(`\b(?:A3-VIOLET-FINCH-17|A3-AMBER-KITE-42|FACT-architect|FACT-alternate|FACT-other-session|FACT-file-decoy)\b`)

func answerBrowserModel(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 16<<20)).Decode(&body); err != nil || body.Model != answerBrowserModelID {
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
	if fact != "" && (strings.Contains(string(question), "(browser proof ") ||
		strings.Contains(string(question), "(parked architect proof)")) {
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
	mux.HandleFunc("POST /v1/messages", answerBrowserModel)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	fmt.Printf("browser model listening url=http://%s\n", listener.Addr())
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func TestAnswerBrowserModelReadsTheSavedAssistantFact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, messages, fact string
	}{
		{"tester", `[{"role":"assistant","content":[{"type":"text","text":"A3-VIOLET-FINCH-17"}]},{"role":"user","content":"Question (browser proof positive)"}]`, "A3-VIOLET-FINCH-17"},
		{"alternate", `[{"role":"assistant","content":[{"type":"text","text":"A3-AMBER-KITE-42"}]},{"role":"user","content":"Question (browser proof control)"}]`, "A3-AMBER-KITE-42"},
		{"question alone", `[{"role":"user","content":"A3-VIOLET-FINCH-17 (browser proof control)"}]`, ""},
		{"mixed transcripts", `[{"role":"assistant","content":"A3-AMBER-KITE-42 A3-VIOLET-FINCH-17"},{"role":"user","content":"Question (browser proof control)"}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model":%q,"messages":%s,"tools":[{"name":"reply"}]}`, answerBrowserModelID, tc.messages)
			request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			response := httptest.NewRecorder()
			answerBrowserModel(response, request)
			output := response.Body.String()
			if tc.fact == "" {
				if response.Code != http.StatusBadRequest || strings.Contains(output, "toolu_a3_answer") {
					t.Fatalf("stand-in accepted a request without one saved fact: status=%d, body=%s", response.Code, output)
				}
				return
			}
			if response.Code != http.StatusOK || !strings.Contains(output, "toolu_a3_answer") || !strings.Contains(output, tc.fact) {
				t.Fatalf("stand-in response: status=%d, body=%s; want saved fact %q", response.Code, output, tc.fact)
			}
		})
	}
}
