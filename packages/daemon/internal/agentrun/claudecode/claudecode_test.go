package claudecode_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const conversation = "162655f5-d0d9-4808-a794-129605d48102"

func prepare(t *testing.T) (*claudecode.Claude, claudecode.Settings) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	settings := claudecode.Settings{
		Adapter:     []string{"/opt/node/bin/node", "/opt/adapter/dist/index.js"},
		Claude:      "/opt/claude/bin/claude",
		Environment: []string{"HOME=/home/legion", "ANTHROPIC_API_KEY=x", "LEGION_CLAUDE_INBOX=/run/inbox.sock"},
		Directory:   filepath.Join(dir, "work"),
		ConfigDir:   filepath.Join(dir, "config"),
		Temporary:   "/tmp/a7",
		Socket:      "/tmp/a7/agent.sock",
		RoleText:    filepath.Join(dir, "role.md"),
		Model:       "claude-opus-5-5",
		Plugins:     []string{"/opt/plugins/legion", "/opt/plugins/superpowers"},
	}
	if err := os.WriteFile(settings.RoleText, []byte("You are the implementer."), 0o600); err != nil {
		t.Fatal(err)
	}
	claude, err := claudecode.Prepare(settings)
	if err != nil {
		t.Fatal(err)
	}
	return claude, settings
}

func raw(claude *claudecode.Claude, message string) agentrun.Signal {
	return claude.Extension("_claude/sdkMessage", json.RawMessage(`{"sessionId":"`+conversation+`","message":`+message+`}`))
}

func TestCommandHoldsTheRolesSettings(t *testing.T) {
	t.Parallel()
	claude, settings := prepare(t)
	command := claude.Command()
	if !slices.Equal(command.Argv, settings.Adapter) || command.Directory != settings.Directory {
		t.Fatalf("got the command %+v", command)
	}
	for _, want := range []string{
		"HOME=/home/legion", "CLAUDE_CODE_EXECUTABLE=/opt/claude/bin/claude", "CLAUDE_CONFIG_DIR=" + settings.ConfigDir,
		"CLAUDE_CODE_DISABLE_CRON=1", "CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH=65536", "CLAUDE_CODE_THINKING_DISPLAY=summarized", "CLAUDE_CODE_TMPDIR=/tmp/a7",
		"CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=1", "ENVOY_LAUNCHER_SOCKET=/tmp/a7/agent.sock",
	} {
		if !slices.Contains(command.Environment, want) {
			t.Errorf("the environment lacks %s", want)
		}
	}
	for _, entry := range command.Environment {
		if strings.HasPrefix(entry, "LEGION_CLAUDE_INBOX=") {
			t.Error("the environment has the inbox of the old way beside the launcher's socket")
		}
	}
}

func TestOpenAsksForTheConversation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		known   bool
		history bool
		method  string
	}{
		"a new one":                  {method: acp.AgentMethodSessionNew},
		"an old one":                 {known: true, method: acp.AgentMethodSessionResume},
		"an old one and its history": {known: true, history: true, method: acp.AgentMethodSessionLoad},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, settings := prepare(t)
			agent := &agentruntest.Agent{ConfigDir: settings.ConfigDir}
			id := ""
			if tc.known {
				id = conversation
				agent.Put(id, "an old message")
			}
			session, err := claude.Open(t.Context(), connect(t, agent), id, tc.history)
			if err != nil {
				t.Fatal(err)
			}
			if tc.known && string(session.ID()) != id {
				t.Fatalf("opened the conversation %s, want %s", session.ID(), id)
			}
			requests := agent.Requests()
			if len(requests) != 3 || requests[1].Method != tc.method || requests[2].Method != acp.AgentMethodSessionSetConfigOption {
				t.Fatalf("the program got %+v", requests)
			}
			var opened struct {
				Cwd     string `json:"cwd"`
				Servers []any  `json:"mcpServers"`
				Meta    struct {
					SystemPrompt struct {
						Append string `json:"append"`
					} `json:"systemPrompt"`
					Claude struct {
						Options struct {
							Plugins     []map[string]string `json:"plugins"`
							Strict      bool                `json:"strictMcpConfig"`
							Permissions string              `json:"permissionPrompts"`
							Model       string              `json:"model"`
						} `json:"options"`
						Raw []map[string]string `json:"emitRawSDKMessages"`
					} `json:"claudeCode"`
				} `json:"_meta"`
			}
			if err := json.Unmarshal(requests[1].Params, &opened); err != nil {
				t.Fatal(err)
			}
			options := opened.Meta.Claude.Options
			if opened.Cwd != settings.Directory || len(opened.Servers) != 0 || opened.Meta.SystemPrompt.Append != "You are the implementer." ||
				!options.Strict || options.Permissions != "none" || options.Model != settings.Model ||
				len(options.Plugins) != 2 || options.Plugins[0]["path"] != settings.Plugins[0] || options.Plugins[0]["type"] != "local" || len(opened.Meta.Claude.Raw) != 4 {
				t.Fatalf("the program got %s", requests[1].Params)
			}
			var option struct{ ConfigID, Value string }
			if err := json.Unmarshal(requests[2].Params, &option); err != nil || option.ConfigID != "mode" || option.Value != "bypassPermissions" {
				t.Fatalf("the program got the option %s (%v)", requests[2].Params, err)
			}
		})
	}
}

func TestOpenOfAnUnknownConversationHasItsOwnError(t *testing.T) {
	t.Parallel()
	for _, history := range []bool{false, true} {
		claude, settings := prepare(t)
		agent := &agentruntest.Agent{ConfigDir: settings.ConfigDir}
		if _, err := claude.Open(t.Context(), connect(t, agent), conversation, history); !errors.Is(err, agentrun.ErrConversationGone) {
			t.Errorf("with the history %t, got %v, want ErrConversationGone", history, err)
		}
	}
}

type deaf struct{}

func (deaf) Update(acpclient.Update) {}

func (deaf) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, errors.New("nobody answers here")
}

func (deaf) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

func connect(t *testing.T, agent *agentruntest.Agent) *acpclient.Conn {
	t.Helper()
	client, served := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = agent.Serve(served)
	}()
	conn, err := acpclient.Connect(t.Context(), client, acpclient.Options{
		Client: acp.Implementation{Name: "test", Version: "1"}, Handler: deaf{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		_ = served.Close()
		<-done
	})
	return conn
}

func TestMessagesOfClaudeCode(t *testing.T) {
	t.Parallel()
	for message, want := range map[string]agentrun.Signal{
		`{"type":"system","subtype":"session_state_changed","state":"running"}`:                                        {Running: true},
		`{"type":"system","subtype":"session_state_changed","state":"idle"}`:                                           {Idle: true},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"queued"}`:          {},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"started"}`:         {Took: "67df848a-03fd-4c51-96e2-652c033f3e11"},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"completed"}`:       {},
		`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"error_status":529,"error":"overloaded"}`: {},
		`{"type":"result","origin":{"kind":"human"},"user_message_uuids":["67df848a-03fd-4c51-96e2-652c033f3e11"]}`:    {Took: "67df848a-03fd-4c51-96e2-652c033f3e11", Result: true},
		`{"type":"result","uuid":"c98f5731-0889-4df8-95a7-ffeeeae3a0f8","origin":{"kind":"human"}}`:                    {Took: "c98f5731-0889-4df8-95a7-ffeeeae3a0f8", Result: true},
		`{"type":"result","uuid":"c98f5731-0889-4df8-95a7-ffeeeae3a0f8","origin":{"kind":"task-notification"}}`:        {Result: true},
	} {
		claude, _ := prepare(t)
		if got := raw(claude, message); got != want {
			t.Errorf("%s says %+v, want %+v", message, got, want)
		}
	}
}

func TestEndingOfATurn(t *testing.T) {
	t.Parallel()
	const (
		retry529  = `{"type":"system","subtype":"api_retry","attempt":10,"max_retries":10,"error_status":529,"error":"overloaded"}`
		retry401  = `{"type":"system","subtype":"api_retry","attempt":10,"max_retries":10,"error_status":401,"error":"authentication_failed"}`
		failed    = `{"type":"result","subtype":"success","is_error":true,"total_cost_usd":0,"terminal_reason":"api_error","origin":{"kind":"human"}}`
		succeeded = `{"type":"result","subtype":"success","is_error":false,"total_cost_usd":0.5,"origin":{"kind":"human"}}`
	)
	yes, no := true, false
	resets := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		messages []string
		response acp.PromptResponse
		failure  error
		want     journal.Ending
	}{
		"a completed turn": {
			messages: []string{succeeded}, response: acp.PromptResponse{StopReason: acp.StopReasonEndTurn},
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted, CostUSD: 0.5},
		},
		"a cancelled turn": {
			messages: []string{succeeded}, response: acp.PromptResponse{StopReason: acp.StopReasonCancelled},
			want: journal.Ending{Reason: launcherwire.EndReasonStopped, CostUSD: 0.5},
		},
		"an overloaded model": {
			messages: []string{retry529, failed},
			failure:  &acp.RequestError{Code: -32603, Message: "Internal error: API Error: 529 Overloaded.", Data: json.RawMessage(`{"errorKind":"server_error"}`)},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "529", Message: "API Error: 529 Overloaded.", ProviderCode: true, Retryable: &yes,
			}},
		},
		"a refused login": {
			messages: []string{retry401, failed},
			failure:  &acp.RequestError{Code: -32000, Message: "Authentication required"},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "401", Message: "Authentication required", ProviderCode: true,
			}},
		},
		"a used up limit": {
			messages: []string{failed},
			failure:  &acp.RequestError{Code: -32003, Message: "You have reached your limit.", Data: json.RawMessage(`{"errorKind":"rate_limit","resetsAt":"2026-12-27T09:00:00Z"}`)},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "rate_limit", Message: "You have reached your limit.", RetryAt: resets,
			}},
		},
		"a prompt that the model's API refuses": {
			messages: []string{`{"type":"result","subtype":"success","is_error":true,"api_error_status":400,"total_cost_usd":0}`},
			failure:  &acp.RequestError{Code: -32603, Message: "Internal error: prompt is too long"},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "400", Message: "prompt is too long", ProviderCode: true, Retryable: &no,
			}},
		},
		"an end of Claude Code that the adapter calls an end of the turn": {
			response: acp.PromptResponse{StopReason: acp.StopReasonEndTurn},
			want:     journal.Ending{Reason: launcherwire.EndReasonInterrupted},
		},
		"an end of Claude Code that the adapter reports": {
			failure: &acp.RequestError{Code: -32603, Message: "The Claude Agent process exited unexpectedly. Please start a new session."},
			want:    journal.Ending{Reason: launcherwire.EndReasonInterrupted},
		},
		"a turn that Claude Code started itself": {
			messages: []string{succeeded},
			want:     journal.Ending{Reason: launcherwire.EndReasonCompleted, CostUSD: 0.5},
		},
		"a turn of its own without a result": {
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, _ := prepare(t)
			for _, message := range tc.messages {
				raw(claude, message)
			}
			got := claude.Ending(tc.response, tc.failure)
			if gotJSON, wantJSON := asJSON(t, got), asJSON(t, tc.want); gotJSON != wantJSON {
				t.Fatalf("got %s, want %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestOnlyTerminalProviderEvidenceQualifiesTheCode(t *testing.T) {
	t.Parallel()
	const (
		retry429   = `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"error_status":429}`
		last529    = `{"type":"system","subtype":"api_retry","attempt":10,"max_retries":10,"error_status":529}`
		failedAPI  = `{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error"}`
		failedTool = `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming"}`
		succeeded  = `{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed"}`
	)
	for _, tc := range []struct {
		name     string
		messages []string
		failure  error
		reason   launcherwire.EndReason
		code     string
	}{
		{"reported terminal status wins over retry", []string{last529, `{"type":"result","is_error":true,"api_error_status":429}`}, nil, launcherwire.EndReasonFailed, "429"},
		{"exhausted retry and terminal API error", []string{last529, failedAPI}, nil, launcherwire.EndReasonFailed, "529"},
		{"hidden retries followed by success", []string{retry429, succeeded}, nil, launcherwire.EndReasonCompleted, ""},
		{"protocol number only", nil, &acp.RequestError{Code: 429, Message: "request refused"}, launcherwire.EndReasonFailed, ""},
		{"capacity label only", []string{failedAPI}, &acp.RequestError{Code: -32003, Message: "account limit", Data: json.RawMessage(`{"errorKind":"rate_limit"}`)}, launcherwire.EndReasonFailed, ""},
		{"early retry and terminal API error without status", []string{retry429, failedAPI}, nil, launcherwire.EndReasonFailed, ""},
		{"exhausted retry and unrelated terminal error", []string{last529, failedTool}, nil, launcherwire.EndReasonFailed, ""},
		{"exhausted retry and protocol error without terminal result", []string{last529}, &acp.RequestError{Code: 529, Message: "request refused"}, launcherwire.EndReasonFailed, ""},
		{"exhausted retry from a previous turn", []string{last529, `{"type":"system","subtype":"session_state_changed","state":"running"}`, failedAPI}, nil, launcherwire.EndReasonFailed, ""},
		{"retry lookalike outside a system message", []string{`{"type":"user","subtype":"api_retry","attempt":10,"max_retries":10,"error_status":529}`, failedAPI}, nil, launcherwire.EndReasonFailed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			claude, _ := prepare(t)
			for _, message := range tc.messages {
				raw(claude, message)
			}
			got := claude.Ending(acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, tc.failure)
			var providerCode string
			if got.Error.ProviderCode {
				providerCode = got.Error.Code
			}
			if got.Reason != tc.reason || providerCode != tc.code {
				t.Fatalf("ending = %s, want reason %q with terminal provider code %q", asJSON(t, got), tc.reason, tc.code)
			}
		})
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCostAndModelAreThoseOfTheTurn(t *testing.T) {
	t.Parallel()
	claude, settings := prepare(t)
	keep(t, settings, `{"type":"cost-state","totalCostUSD":1.5}`)
	if _, err := claude.Open(t.Context(), connect(t, &agentruntest.Agent{ConfigDir: settings.ConfigDir}), conversation, false); err != nil {
		t.Fatal(err)
	}
	claude.Update(acpclient.Update{Kind: "usage_update", Raw: json.RawMessage(`{"sessionId":"` + conversation + `","update":{"sessionUpdate":"usage_update","used":18149,"size":1000000,"_meta":{"_claude/model":"anthropic/claude-haiku-5-5"}}}`)})
	for i, tc := range []struct {
		total string
		cost  float64
		model string
	}{{"1.75", 0.25, "anthropic/claude-haiku-5-5"}, {"2.25", 0.5, ""}} {
		raw(claude, `{"type":"result","subtype":"success","is_error":false,"total_cost_usd":`+tc.total+`}`)
		if got := claude.Ending(acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil); got.CostUSD != tc.cost || got.Model != tc.model {
			t.Errorf("turn %d cost %v with the model %q, want %v and %q", i+1, got.CostUSD, got.Model, tc.cost, tc.model)
		}
	}
}

func TestResultsAreReadInTheirOrder(t *testing.T) {
	t.Parallel()
	claude, _ := prepare(t)
	for _, total := range []string{"1", "3", "7"} {
		raw(claude, `{"type":"system","subtype":"session_state_changed","state":"running"}`)
		claude.Update(acpclient.Update{Kind: "usage_update", Raw: json.RawMessage(`{"update":{"_meta":{"_claude/model":"model ` + total + `"}}}`)})
		raw(claude, `{"type":"result","is_error":false,"total_cost_usd":`+total+`}`)
	}
	for i, want := range []journal.Ending{{CostUSD: 1, Model: "model 1"}, {CostUSD: 2, Model: "model 3"}, {CostUSD: 4, Model: "model 7"}} {
		if got := claude.Ending(acp.PromptResponse{}, nil); got.CostUSD != want.CostUSD || got.Model != want.Model {
			t.Errorf("the turn %d cost %v with the model %q, want %v and %q", i+1, got.CostUSD, got.Model, want.CostUSD, want.Model)
		}
	}
}

func keep(t *testing.T, settings claudecode.Settings, rows ...string) {
	t.Helper()
	path := filepath.Join(settings.ConfigDir, "projects", "-scripted", conversation+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(strings.Join(rows, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestConversationShowsAPrompt(t *testing.T) {
	t.Parallel()
	const (
		prompt = `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"text","text":"Remember this code word: WALRUS7."}]},"uuid":"aa658bf9-a72d-45b8-b6ed-3f449443e1d1","timestamp":"2026-12-27T07:12:28.469Z","origin":{"kind":"human"}}`
		queued = `{"isSidechain":false,"attachment":{"type":"queued_command","prompt":[{"type":"text","text":"Reply with BANANA"}],"source_uuid":"b87bdde4-0c8a-4d45-bf5c-fef89b10a88b","origin":{"kind":"human"}},"type":"attachment","uuid":"010deece-1c7f-4985-9de6-ff796671b4ac","timestamp":"2026-12-27T07:14:51.266Z"}`
		result = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"Read: MANGO","tool_use_id":"toolu_01"}]},"uuid":"c639248a-631d-4f02-86d1-184c2225f883","timestamp":"2026-12-27T07:16:33.302Z"}`
		notice = `{"isSidechain":false,"type":"user","message":{"role":"user","content":"<task-notification>done</task-notification>"},"uuid":"709fe037-1abb-4672-b9ce-8f555b02f38e","timestamp":"2026-12-27T07:18:56.817Z","origin":{"kind":"task-notification"}}`
	)
	const (
		given  = `{"parentUuid":"fea850c8-b6e8-4657-acf6-6c8b3adf85e7","isSidechain":false,"type":"user","message":{"role":"user","content":"Reply with the word PING."},"uuid":"702a2fa0-e8c6-4453-bf14-e245245f56e7","timestamp":"2026-12-27T07:20:11.375Z","origin":{"kind":"plugin","name":"claude-envoy","asUser":true},"promptSource":"system"}`
		during = `{"isSidechain":false,"attachment":{"type":"queued_command","prompt":"Reply with DELTA.","source_uuid":"ec8041b5-bac5-46f3-8fb9-6570a9c5eeb7","delivery_id":"c0bdb4e0-40cf-46ec-9d2d-52ca6b43e47f","commandMode":"prompt","origin":{"kind":"plugin","name":"claude-envoy","asUser":true},"timestamp":"2026-12-27T07:21:04.279Z","sentAs":"system"},"type":"attachment","uuid":"47211d9e-2d47-47d4-9885-b751bba73f22","timestamp":"2026-12-27T07:21:04.279Z"}`
	)
	at := func(minute int) time.Time { return time.Date(2026, 12, 27, 7, minute, 0, 0, time.UTC) }
	blocks := func(text string) []acp.ContentBlock { return []acp.ContentBlock{acp.TextBlock(text)} }
	claude, settings := prepare(t)
	if found, err := claude.Shows(conversation, agentrun.Sought{ID: "aa658bf9-a72d-45b8-b6ed-3f449443e1d1"}); found || err != nil {
		t.Fatalf("a conversation without a file: %t, %v", found, err)
	}
	keep(t, settings, prompt, "", queued, result, notice, given, during)
	for name, tc := range map[string]struct {
		sought agentrun.Sought
		want   bool
	}{
		"the ID of a prompt":                   {agentrun.Sought{ID: "aa658bf9-a72d-45b8-b6ed-3f449443e1d1"}, true},
		"the ID of a prompt during a turn":     {agentrun.Sought{ID: "b87bdde4-0c8a-4d45-bf5c-fef89b10a88b"}, true},
		"another ID":                           {agentrun.Sought{ID: "c639248a-631d-4f02-86d1-184c2225f883"}, false},
		"the text of a prompt":                 {agentrun.Sought{Blocks: blocks("Remember this code word: WALRUS7."), Since: at(12)}, true},
		"the text of an older prompt":          {agentrun.Sought{Blocks: blocks("Remember this code word: WALRUS7."), Since: at(13)}, false},
		"the text of a prompt during a turn":   {agentrun.Sought{Blocks: blocks("Reply with BANANA"), Since: at(13)}, true},
		"a text that only a tool wrote":        {agentrun.Sought{Blocks: blocks("MANGO")}, false},
		"a text that the plugin wrote":         {agentrun.Sought{Blocks: blocks("Reply with the word PING.")}, false},
		"one that it wrote during a turn":      {agentrun.Sought{Blocks: blocks("Reply with DELTA.")}, false},
		"the ID of a prompt of the plugin":     {agentrun.Sought{ID: "ec8041b5-bac5-46f3-8fb9-6570a9c5eeb7"}, false},
		"a prompt after the limit":             {agentrun.Sought{Blocks: blocks("Remember this code word: WALRUS7."), Until: at(12)}, false},
		"a part of the text":                   {agentrun.Sought{Blocks: blocks("WALRUS7.")}, false},
		"the text and a second one":            {agentrun.Sought{Blocks: append(blocks("Remember this code word: WALRUS7."), acp.TextBlock("Now."))}, false},
		"neither an ID nor a content":          {agentrun.Sought{Since: at(12)}, false},
		"a message without a text to look for": {agentrun.Sought{Blocks: []acp.ContentBlock{acp.ImageBlock("", "image/png")}}, false},
	} {
		if found, err := claude.Shows(conversation, tc.sought); found != tc.want || err != nil {
			t.Errorf("%s: %t, %v, want %t", name, found, err, tc.want)
		}
	}
	keep(t, settings, strings.ReplaceAll(prompt, "aa658bf9", "bb658bf9"))
	if found, err := claude.Shows(conversation, agentrun.Sought{ID: "bb658bf9-a72d-45b8-b6ed-3f449443e1d1"}); !found || err != nil {
		t.Errorf("a prompt that came later: %t, %v", found, err)
	}
}

func TestPlaceOfAMessage(t *testing.T) {
	t.Parallel()
	row := func(id, content string) string {
		return `{"type":"user","message":{"role":"user","content":` + content + `},"uuid":"` + id + `","timestamp":"2026-12-27T07:12:28.469Z","origin":{"kind":"human"}}`
	}
	const (
		queued  = `{"type":"attachment","attachment":{"type":"queued_command","prompt":[{"type":"text","text":"Stop it."}],"source_uuid":"s1","origin":{"kind":"human"}},"uuid":"r3","timestamp":"2026-12-27T07:14:51.266Z"}`
		compact = `{"type":"system","subtype":"compact_boundary","uuid":"c1","timestamp":"2026-12-27T07:15:00.000Z"}`
		given   = `{"type":"user","message":{"role":"user","content":"Go on."},"uuid":"p1","timestamp":"2026-12-27T07:16:00.000Z","origin":{"kind":"plugin","name":"claude-envoy","asUser":true}}`
		during  = `{"type":"attachment","attachment":{"type":"queued_command","prompt":"And this.","source_uuid":"s2","commandMode":"prompt","sentAs":"system","origin":{"kind":"plugin","name":"claude-envoy","asUser":true}},"uuid":"p2","timestamp":"2026-12-27T07:17:00.000Z"}`
		notice  = `{"type":"attachment","attachment":{"type":"queued_command","prompt":"<task-notification>done</task-notification>","source_uuid":"s3","commandMode":"task-notification","origin":{"kind":"task-notification"}},"uuid":"p3","timestamp":"2026-12-27T07:18:00.000Z"}`
	)
	at := time.Date(2026, 12, 27, 7, 12, 28, 469_000_000, time.UTC)
	file := acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///work/plan.md", Text: "The plan."}})
	rows := []string{
		row("r1", `[{"type":"text","text":"Do it."}]`),
		row("r2", `"Do it."`),
		queued,
		row("r4", `[{"type":"text","text":"Look."},{"type":"image","source":{"type":"base64","data":"QUJD","media_type":"image/png"}}]`),
		row("r5", `[{"type":"text","text":"Read [@plan.md](file:///work/plan.md)"},{"type":"text","text":"[@plan.md](file:///work/plan.md)"},{"type":"text","text":"\n<context ref=\"file:///work/plan.md\">\nThe plan.\n</context>"}]`),
	}
	for name, tc := range map[string]struct {
		later  []string
		sought agentrun.Sought
		want   agentrun.Place
	}{
		"the newest of two with one text": {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}}, want: agentrun.Place{Row: "r2", Later: 3}},
		"a message that went into a turn": {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Stop it.")}}, want: agentrun.Place{Row: "r3", Later: 2}},
		"the ID of a row":                 {sought: agentrun.Sought{ID: "r1"}, want: agentrun.Place{Row: "r1", Later: 4}},
		"a picture":                       {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Look."), acp.ImageBlock("QUJD", "image/png")}}, want: agentrun.Place{Row: "r4", Later: 1}},
		"another picture":                 {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Look."), acp.ImageBlock("QUJE", "image/png")}}},
		"a file":                          {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Read [@plan.md](file:///work/plan.md)"), file}}, want: agentrun.Place{Row: "r5"}},
		"a message in the millisecond of the limit": {
			sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}, Since: at.Add(400 * time.Microsecond)},
		},
		"a message a millisecond after the limit": {
			sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}, Since: at.Add(-600 * time.Microsecond)}, want: agentrun.Place{Row: "r2", Later: 3},
		},
		"a message that the plugin gave":      {later: []string{given, during, notice}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Go on.")}}, want: agentrun.Place{Row: "p1", Later: 1}},
		"one that it gave during a turn":      {later: []string{given, during, notice}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("And this.")}}, want: agentrun.Place{Row: "p2"}},
		"a message before two of the plugin":  {later: []string{given, during, notice}, sought: agentrun.Sought{ID: "r5"}, want: agentrun.Place{Row: "r5", Later: 2}},
		"a message before a compaction":       {later: []string{compact}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}}},
		"its row before a compaction":         {later: []string{compact}, sought: agentrun.Sought{ID: "r1"}},
		"the same message after a compaction": {later: []string{compact, row("r6", `[{"type":"text","text":"Do it."}]`)}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}}, want: agentrun.Place{Row: "r6"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, settings := prepare(t)
			keep(t, settings, append(slices.Clone(rows), tc.later...)...)
			if place, err := claude.Place(conversation, tc.sought); place != tc.want || err != nil {
				t.Fatalf("got the place %+v (%v), want %+v", place, err, tc.want)
			}
		})
	}
}

func TestBlocksThatTheAdapterPassesOn(t *testing.T) {
	t.Parallel()
	pdf, zip := "application/pdf", "application/zip"
	claude, _ := prepare(t)
	for name, tc := range map[string]struct {
		block acp.ContentBlock
		want  bool
	}{
		"a text":          {acp.TextBlock("a"), true},
		"a link":          {acp.ResourceLinkBlock("a", "file:///a"), true},
		"a picture":       {acp.ImageBlock("AA==", "image/png"), true},
		"a drawing":       {acp.ImageBlock("AA==", "image/svg+xml"), false},
		"a sound":         {acp.AudioBlock("AA==", "audio/wav"), false},
		"a file of text":  {acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///a", Text: "a"}}), true},
		"a document":      {acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA==", MimeType: &pdf}}), true},
		"an archive":      {acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA==", MimeType: &zip}}), false},
		"an unknown file": {acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA=="}}), false},
	} {
		if got := claude.Takes(tc.block); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

func TestUpdateOfASubagentIsNested(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{
		`{"update":{"sessionUpdate":"user_message_chunk","_meta":{"claudeCode":{"parentToolUseId":"toolu_1"}}}}`: true,
		`{"update":{"sessionUpdate":"user_message_chunk","messageId":"u1"}}`:                                     false,
		`{"update":{"sessionUpdate":"tool_call","_meta":{"claudeCode":{"toolName":"Bash"}}}}`:                    false,
	} {
		if got := new(claudecode.Claude).Nested(acpclient.Update{Raw: json.RawMessage(raw)}); got != want {
			t.Errorf("Nested(%s) = %t, want %t", raw, got, want)
		}
	}
}

func TestTheConversationIsReadThroughNoSymlinkAndNoFifo(t *testing.T) {
	t.Parallel()
	const prompt = `{"type":"user","message":{"role":"user","content":"Do it."},"uuid":"r1","timestamp":"2026-12-27T07:12:28.469Z","origin":{"kind":"human"}}`
	for _, at := range []string{"a symlink at its name", "a symlink at projects", "a fifo at its name", "a symlink beside the directory that holds it"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			claude, settings := prepare(t)
			projects := filepath.Join(settings.ConfigDir, "projects")
			name := filepath.Join(projects, "-scripted", conversation+".jsonl")
			apart := t.TempDir()
			if err := os.WriteFile(filepath.Join(apart, conversation+".jsonl"), []byte(prompt+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			want := ""
			switch at {
			case "a symlink at its name":
				if err = os.MkdirAll(filepath.Dir(name), 0o700); err == nil {
					err = os.Symlink(filepath.Join(apart, conversation+".jsonl"), name)
				}
				want = name + " is a symlink"
			case "a symlink at projects":
				keep(t, settings, prompt)
				if err = os.Rename(projects, filepath.Join(apart, "projects")); err == nil {
					err = os.Symlink(filepath.Join(apart, "projects"), projects)
				}
				want = projects + " is a symlink"
			case "a fifo at its name":
				if err = os.MkdirAll(filepath.Dir(name), 0o700); err == nil {
					err = syscall.Mkfifo(name, 0o600)
				}
				want = name + " is a fifo"
			default:
				keep(t, settings, prompt)
				err = os.Symlink(apart, filepath.Join(projects, "-a"))
			}
			if err != nil {
				t.Fatal(err)
			}
			type answer struct {
				shown        bool
				place        agentrun.Place
				shows, found error
			}
			done := make(chan answer, 1)
			go func() {
				var got answer
				got.shown, got.shows = claude.Shows(conversation, agentrun.Sought{ID: "r1"})
				got.place, got.found = claude.Place(conversation, agentrun.Sought{ID: "r1"})
				done <- got
			}()
			var got answer
			select {
			case got = <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("with %s the conversation is still being read after 10s", at)
			}
			if want == "" {
				if !got.shown || got.shows != nil || got.place.Row != "r1" || got.found != nil {
					t.Errorf("with %s: shown %t (%v), place %+v (%v), want the prompt r1", at, got.shown, got.shows, got.place, got.found)
				}
				return
			}
			if got.shown || got.place != (agentrun.Place{}) {
				t.Errorf("with %s: shown %t, place %+v, want nothing of the file there", at, got.shown, got.place)
			}
			for _, failed := range []error{got.shows, got.found} {
				if failed == nil || failed.Error() != want {
					t.Errorf("with %s the conversation is read with the error %v, want %q", at, failed, want)
				}
			}
		})
	}
}

func TestAnIDThatIsNoSessionIDNamesNoConversation(t *testing.T) {
	t.Parallel()
	const prompt = `{"type":"user","message":{"role":"user","content":"Do it."},"uuid":"r1","timestamp":"2026-12-27T07:12:28.469Z","origin":{"kind":"human"}}`
	claude, settings := prepare(t)
	keep(t, settings, prompt)
	if err := os.WriteFile(filepath.Join(settings.ConfigDir, "notes.jsonl"), []byte(prompt+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "notes", "../../notes"} {
		want := fmt.Sprintf("%q is no ID of a Claude Code conversation", id)
		if shown, err := claude.Shows(id, agentrun.Sought{ID: "r1"}); shown || err == nil || err.Error() != want {
			t.Errorf("Shows of the ID %q = %t, %v, want no prompt and the error %q", id, shown, err, want)
		}
		if place, err := claude.Place(id, agentrun.Sought{ID: "r1"}); place != (agentrun.Place{}) || err == nil || err.Error() != want {
			t.Errorf("Place of the ID %q = %+v, %v, want no place and the error %q", id, place, err, want)
		}
	}
	if shown, err := claude.Shows(conversation, agentrun.Sought{ID: "r1"}); !shown || err != nil {
		t.Errorf("Shows of the conversation's own ID = %t, %v, want the prompt", shown, err)
	}
}
