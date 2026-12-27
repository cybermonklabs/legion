package pidurabletrial

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

type memoryCalls struct {
	mu    sync.Mutex
	calls map[string]store.AnswerToolCall
}

func newMemoryCalls() *memoryCalls { return &memoryCalls{calls: map[string]store.AnswerToolCall{}} }

func callKey(question string, seq int) string { return fmt.Sprintf("%s.%d", question, seq) }

func (m *memoryCalls) StartAnswerToolCall(_ context.Context, call store.AnswerToolCall) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := callKey(call.Question, call.Seq)
	if _, ok := m.calls[key]; ok {
		return fmt.Errorf("%s call %s %w", call.Tool, key, store.ErrAnswerToolCallRecorded)
	}
	m.calls[key] = call
	return nil
}

func (m *memoryCalls) FinishAnswerToolCall(_ context.Context, question string, seq int, result string, exit *int, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := callKey(question, seq)
	call, ok := m.calls[key]
	if !ok || call.Result != nil {
		return fmt.Errorf("finish call %s: no started, unfinished call has that number", key)
	}
	call.Result, call.Exit, call.FinishedAt = &result, exit, &at
	m.calls[key] = call
	return nil
}

func (m *memoryCalls) AnswerToolCall(_ context.Context, question string, seq int) (store.AnswerToolCall, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	call, ok := m.calls[callKey(question, seq)]
	return call, ok, nil
}

type toolsConfig struct {
	toolConfig
	Question string
	Message  string
	Session  string
	Issue    string
	Role     string
}

type toolServer struct {
	opened openTools
	to     *destination
	log    *slog.Logger

	mu   sync.Mutex
	seq  int
	made map[string]int
}

func newToolServer(ctx context.Context, cfg toolsConfig, log *slog.Logger) (*toolServer, error) {
	box, err := newToolbox(cfg.toolConfig, newMemoryCalls(), log)
	if err != nil {
		return nil, err
	}
	facts := issueFacts()
	role := claim.Role(cfg.Role)
	agent := ghtool.Agent{Issue: cfg.Issue, Role: role, Session: cfg.Session, Phase: facts.Phase, Repository: facts.Repository,
		Head: facts.HandoffCommits[role], PullRequest: facts.PullRequest.Number}
	var place dispatchtool.Place
	if cfg.Message != "" {
		place.Comments = []string{cfg.Message}
	}
	opened, err := box.open(ctx, agent, cfg.Question, place)
	if err != nil {
		return nil, err
	}
	return &toolServer{opened: opened, log: log, made: map[string]int{}}, nil
}

func (s *toolServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthy)
	mux.HandleFunc("POST /call", s.call)
	return mux
}

func (s *toolServer) call(w http.ResponseWriter, r *http.Request) {
	var call struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
		CallID    string          `json:"callId"`
		Caller    string          `json:"caller"`
	}
	if !readJSON(w, r, &call) {
		return
	}
	run, offered := toolRuns[call.Tool]
	if !offered {
		http.Error(w, fmt.Sprintf("no tool %q is called here", call.Tool), http.StatusBadRequest)
		return
	}
	seq, n := s.number(call.Tool)
	s.log.Info("trial: call", "tool", call.Tool, "seq", seq, "callId", call.CallID, "caller", call.Caller)
	text, isError := run(context.WithoutCancel(r.Context()), s.opened, seq, n, call.Arguments)
	respond(w, s.log, http.StatusOK, struct {
		Text    string `json:"text"`
		IsError bool   `json:"isError"`
	}{text, isError})
}

func (s *toolServer) number(tool string) (seq, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	s.made[tool]++
	return s.seq, s.made[tool]
}

type toolRun func(ctx context.Context, opened openTools, seq, n int, input json.RawMessage) (text string, isError bool)

var toolRuns = map[string]toolRun{
	store.ToolGH: func(ctx context.Context, opened openTools, seq, n int, input json.RawMessage) (string, bool) {
		return commandText("gh", opened.gh.Run(ctx, answer.GHCall{Seq: seq, N: n, Args: argsOf(input)}))
	},
	store.ToolDispatch: func(ctx context.Context, opened openTools, seq, n int, input json.RawMessage) (string, bool) {
		var in struct {
			Stdin string `json:"stdin"`
		}
		_ = json.Unmarshal(input, &in)
		return commandText("dispatch", opened.dispatch.Run(ctx, dispatchtool.Call{Seq: seq, N: n, Args: argsOf(input), Stdin: in.Stdin}))
	},
	store.ToolWebSearch: func(ctx context.Context, opened openTools, seq, n int, input json.RawMessage) (string, bool) {
		result := opened.search.Run(ctx, websearch.Call{Seq: seq, N: n, Input: string(input)})
		return result.Output, result.IsError
	},
}

func argsOf(input json.RawMessage) string {
	var in struct {
		Args json.RawMessage `json:"args"`
	}
	if json.Unmarshal(input, &in) != nil || len(in.Args) == 0 {
		return string(input)
	}
	return string(in.Args)
}

func commandText(program string, result ghtool.Result) (text string, isError bool) {
	switch {
	case !result.Ran, result.Exit < 0:
		return result.Output, true
	case result.Exit != 0:
		return fmt.Sprintf("%s\n[%s exited %d]", result.Output, program, result.Exit), true
	default:
		return result.Output, false
	}
}
