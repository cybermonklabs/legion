package claudecode_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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
	dir := t.TempDir()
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
		known  bool
		method string
	}{
		"a new one":  {method: acp.AgentMethodSessionNew},
		"an old one": {known: true, method: acp.AgentMethodSessionLoad},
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
			session, err := claude.Open(t.Context(), agentruntest.Connect(t, agent), id)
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
				len(options.Plugins) != 2 || options.Plugins[0]["path"] != settings.Plugins[0] || options.Plugins[0]["type"] != "local" {
				t.Fatalf("the program got %s", requests[1].Params)
			}
			for _, message := range []string{
				`{"type":"command_lifecycle","state":"started"}`,
				`{"type":"result","subtype":"success"}`,
				`{"type":"system","subtype":"session_state_changed","state":"running"}`,
				`{"type":"system","subtype":"api_retry"}`,
				`{"type":"system","subtype":"status","status":"requesting"}`,
				`{"type":"system","subtype":"background_tasks_changed","tasks":[]}`,
			} {
				if !passesOn(t, opened.Meta.Claude.Raw, message) {
					t.Errorf("the adapter does not pass on %s, so the launcher never reads it", message)
				}
			}
			var option struct{ ConfigID, Value string }
			if err := json.Unmarshal(requests[2].Params, &option); err != nil || option.ConfigID != "mode" || option.Value != "bypassPermissions" {
				t.Fatalf("the program got the option %s (%v)", requests[2].Params, err)
			}
		})
	}
}

// passesOn is the adapter's rule for Claude Code's own messages: one of the asked ones has the same type, and
// the same subtype when it names one.
func passesOn(t *testing.T, asked []map[string]string, message string) bool {
	t.Helper()
	var said struct{ Type, Subtype string }
	if err := json.Unmarshal([]byte(message), &said); err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(asked, func(one map[string]string) bool {
		return one["type"] == said.Type && (one["subtype"] == "" || one["subtype"] == said.Subtype)
	})
}

func TestOpenOfAnUnknownConversationHasItsOwnError(t *testing.T) {
	t.Parallel()
	claude, settings := prepare(t)
	agent := &agentruntest.Agent{ConfigDir: settings.ConfigDir}
	if _, err := claude.Open(t.Context(), agentruntest.Connect(t, agent), conversation); !errors.Is(err, agentrun.ErrConversationGone) {
		t.Errorf("got %v, want ErrConversationGone", err)
	}
}

// requesting is what Claude Code sends right before each request of the agent to the model. The end of a job is in
// the next one after it.
const requesting = `{"type":"system","subtype":"status","status":"requesting"}`

func TestTheBackgroundJobsAreThoseOfTheLastList(t *testing.T) {
	t.Parallel()
	claude, _ := prepare(t)
	const command = `{"task_id":"btcmzsq2v","task_type":"local_bash","description":"Sleep"}`
	list := func(tasks string) []agentrun.Job {
		raw(claude, `{"type":"system","subtype":"background_tasks_changed","tasks":[`+tasks+`]}`)
		return claude.Background()
	}
	const subagent = `{"task_id":"acca1d51b32894221","task_type":"local_agent","description":"Look"}`
	ofASubagent := `{"task_id":"b2","task_type":"local_bash","description":"Other","parent_task_id":"acca1d51b32894221"}`
	ofClaudeCode := `{"task_id":"b3","task_type":"local_bash","description":"Watch","ambient":true}`
	for _, tc := range []struct {
		tasks string
		want  []string
	}{
		{command + "," + ofASubagent + "," + subagent + "," + ofClaudeCode, []string{"Sleep (btcmzsq2v)", "Look (acca1d51b32894221)"}},
		{command + "," + ofASubagent, []string{"Sleep (btcmzsq2v)", "Other (b2) of the subagent acca1d51b32894221"}},
		{command + "," + ofASubagent + "," + subagent, []string{"Sleep (btcmzsq2v)", "Look (acca1d51b32894221)"}},
		{command, []string{"Sleep (btcmzsq2v)"}},
	} {
		list(tc.tasks)
		raw(claude, requesting) // The model hears of the jobs that ended.
		var got []string
		for _, job := range claude.Background() {
			got = append(got, job.Name)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("after the list %s the jobs are %q, want %q", tc.tasks, got, tc.want)
		}
	}
	running := claude.Background()
	list("")
	for _, message := range []string{
		`{"type":"system","subtype":"status","status":"compacting"}`,
		`{"type":"system","subtype":"session_state_changed","state":"running"}`,
		`{"type":"result","subtype":"success","num_turns":0,"origin":{"kind":"task-notification"}}`,
	} {
		raw(claude, message)
		if got := claude.Background(); len(got) != 1 || got[0].ID != running[0].ID {
			t.Errorf("after %s the model does not have the job's result yet: the jobs are %+v, want %+v", message, got, running)
		}
	}
	if signal := raw(claude, requesting); !signal.Running || len(claude.Background()) != 0 {
		t.Errorf("with the request that has the result, the program works: %t, and the jobs are %+v", signal.Running, claude.Background())
	}
}

// Without a request after its end, a job would count as running for good.
func TestAnIdleEndsAJobThatTheModelNeverHearsOf(t *testing.T) {
	t.Parallel()
	const (
		starts  = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"btcmzsq2v","task_type":"local_bash","description":"Sleep"}]}`
		ends    = `{"type":"system","subtype":"background_tasks_changed","tasks":[]}`
		running = `{"type":"system","subtype":"session_state_changed","state":"running"}`
		result  = `{"type":"result","subtype":"success","num_turns":0,"origin":{"kind":"task-notification"}}`
		idle    = `{"type":"system","subtype":"session_state_changed","state":"idle"}`
	)
	for name, tc := range map[string]struct {
		messages []string
		want     int
	}{
		"it ends before the last result":                           {[]string{starts, ends, running, result, idle}, 0},
		"it ends between the result and the idle, and is due next": {[]string{starts, running, result, ends, idle}, 1},
		"and the idle after that one":                              {[]string{starts, running, result, ends, idle, running, result, idle}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, _ := prepare(t)
			for _, message := range tc.messages {
				raw(claude, message)
			}
			if got := claude.Background(); len(got) != tc.want {
				t.Errorf("Claude Code is idle, and the jobs are %+v, want %d", got, tc.want)
			}
		})
	}
}

// Claude Code gives a subagent the same task ID again when the agent sends it a further task.
func TestEachRunOfASubagentIsAJobOfItsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		claude, _ := prepare(t)
		const subagent = `{"task_id":"aa89f045239e935d6","task_type":"local_agent","description":"Read"}`
		list := func(tasks string) string {
			time.Sleep(time.Second)
			raw(claude, `{"type":"system","subtype":"background_tasks_changed","tasks":[`+tasks+`]}`)
			if jobs := claude.Background(); len(jobs) > 0 {
				return jobs[0].ID
			}
			return ""
		}
		first := list(subagent)
		if got := list(subagent + `,{"task_id":"b3","task_type":"local_bash","description":"Other"}`); got != first {
			t.Errorf("while the subagent runs, its job changed from %q to %q", first, got)
		}
		list("")
		raw(claude, requesting)
		if got := list(subagent); got == first {
			t.Errorf("a further task of the subagent is the job %q again", got)
		}
	})
}

// An idle names no turn. The one of a result can come after the first output of the next turn that Claude Code
// starts itself. While a subagent runs, Claude Code is not idle after a result, and says so once after the last one.
func TestTheIdleOfAnEarlierResultEndsNoLaterTurn(t *testing.T) {
	t.Parallel()
	const (
		idle      = `{"type":"system","subtype":"session_state_changed","state":"idle"}`
		result    = `{"type":"result","subtype":"success"}`
		subagents = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","task_type":"local_agent","description":"Read"}]}`
		output    = "output"
	)
	for name, tc := range map[string]struct {
		messages []string
		ends     []bool // for each idle, whether it ends the turn that runs
	}{
		"in its time":                              {[]string{result, idle}, []bool{true}},
		"in the next turn":                         {[]string{result, output, idle, output, result, idle}, []bool{false, true}},
		"after the request of the next turn":       {[]string{result, requesting, idle, output, result, idle}, []bool{false, true}},
		"in a next turn that never gets a result":  {[]string{result, output, idle, output, idle}, []bool{false, true}},
		"while a subagent runs, for the next turn": {[]string{subagents, result, output, idle}, []bool{true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, _ := prepare(t)
			var ends []bool
			for _, message := range tc.messages {
				if message == output {
					claude.Update(acpclient.Update{SessionID: conversation, Kind: "agent_message_chunk", Raw: json.RawMessage(`{"sessionId":"` + conversation + `","update":{"sessionUpdate":"agent_message_chunk"}}`)})
				} else if signal := raw(claude, message); message == idle {
					ends = append(ends, signal.Idle)
				}
			}
			if !slices.Equal(ends, tc.ends) {
				t.Errorf("the idles end the turn that runs: %t, want %t", ends, tc.ends)
			}
		})
	}
}

func TestMessagesOfClaudeCode(t *testing.T) {
	t.Parallel()
	for message, want := range map[string]agentrun.Signal{
		`{"type":"system","subtype":"session_state_changed","state":"running"}`: {Running: true},
		`{"type":"system","subtype":"session_state_changed","state":"idle"}`:    {Idle: true},
		requesting: {Running: true},
		`{"type":"system","subtype":"status","status":"requesting","user_message_uuids":["67df848a-03fd-4c51-96e2-652c033f3e11"]}`: {},
		`{"type":"system","subtype":"status","status":"compacting"}`:                                                               {},
		`{"type":"system","subtype":"status","status":null}`:                                                                       {},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"queued"}`:                      {},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"started"}`:                     {Took: "67df848a-03fd-4c51-96e2-652c033f3e11"},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"completed"}`:                   {},
		`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"error_status":529,"error":"overloaded"}`:             {},
		`{"type":"result","origin":{"kind":"human"},"user_message_uuids":["67df848a-03fd-4c51-96e2-652c033f3e11"]}`:                {Took: "67df848a-03fd-4c51-96e2-652c033f3e11", Result: true},
		`{"type":"result","uuid":"c98f5731-0889-4df8-95a7-ffeeeae3a0f8","origin":{"kind":"human"}}`:                                {Took: "c98f5731-0889-4df8-95a7-ffeeeae3a0f8", Result: true},
		`{"type":"result","uuid":"c98f5731-0889-4df8-95a7-ffeeeae3a0f8","origin":{"kind":"task-notification"}}`:                    {Result: true},
	} {
		claude, _ := prepare(t)
		if got := raw(claude, message); !reflect.DeepEqual(got, want) {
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
				Code: "529", Message: "API Error: 529 Overloaded.", Retryable: &yes,
			}},
		},
		"a refused login": {
			messages: []string{retry401, failed},
			failure:  &acp.RequestError{Code: -32000, Message: "Authentication required"},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "401", Message: "Authentication required",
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
				Code: "400", Message: "prompt is too long", Retryable: &no,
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
		"a turn of its own that a stop cut off": {
			messages: []string{`{"type":"result","subtype":"error_during_execution","is_error":true,"total_cost_usd":0.5,"terminal_reason":"aborted_streaming","origin":{"kind":"task-notification"}}`},
			want:     journal.Ending{Reason: launcherwire.EndReasonStopped, CostUSD: 0.5},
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

func asJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestTheQuestionSaysWhenClaudeCodeHasEnded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer *acp.RequestError
		gone   bool
	}{
		"it has ended":      {agentruntest.Gone(), true},
		"another refusal":   {acp.NewInvalidParams(map[string]string{"error": "Invalid Mode"}), false},
		"it takes the mode": {nil, false},
	} {
		claude, settings := prepare(t)
		agent := &agentruntest.Agent{ConfigDir: settings.ConfigDir}
		conn := agentruntest.Connect(t, agent)
		session, err := claude.Open(t.Context(), conn, "")
		if err != nil {
			t.Fatal(err)
		}
		agent.Answer = func() *acp.RequestError { return tc.answer }
		err = claude.Ask(t.Context(), conn, session)
		if gone := errors.Is(err, agentrun.ErrNoFurtherTurn); gone != tc.gone || (err == nil) != (tc.answer == nil) {
			t.Errorf("%s: the question gave %v, want that the program can run no further turn: %t", name, err, tc.gone)
		}
	}
}

func TestCostAndModelAreThoseOfTheTurn(t *testing.T) {
	t.Parallel()
	claude, settings := prepare(t)
	keep(t, settings, `{"type":"cost-state","totalCostUSD":1.5}`)
	if _, err := claude.Open(t.Context(), agentruntest.Connect(t, &agentruntest.Agent{ConfigDir: settings.ConfigDir}), conversation); err != nil {
		t.Fatal(err)
	}
	claude.Update(acpclient.Update{SessionID: conversation, Kind: "usage_update", Raw: json.RawMessage(`{"sessionId":"` + conversation + `","update":{"sessionUpdate":"usage_update","used":18149,"size":1000000,"_meta":{"_claude/model":"anthropic/claude-haiku-5-5"}}}`)})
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

func TestTheQuestionSetsTheModeThatClaudeCodeHas(t *testing.T) {
	t.Parallel()
	claude, settings := prepare(t)
	agent := &agentruntest.Agent{ConfigDir: settings.ConfigDir}
	conn := agentruntest.Connect(t, agent)
	session, err := claude.Open(t.Context(), conn, "")
	if err != nil {
		t.Fatal(err)
	}
	opened := agent.Requests()
	if err := claude.Ask(t.Context(), conn, session); err != nil {
		t.Fatal(err)
	}
	asked := agent.Requests()[len(opened):]
	if last := opened[len(opened)-1]; len(asked) != 1 || asked[0].Method != acp.AgentMethodSessionSetConfigOption || string(asked[0].Params) != string(last.Params) {
		t.Fatalf("the program got %s, want only its mode again, as at the start: %s", asked, last)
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

func TestAnUpdateOnASubagentsSessionIsNoWorkOfTheAgent(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]string{"in a new conversation": "", "in an old conversation": conversation} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, settings := prepare(t)
			agent := &agentruntest.Agent{ConfigDir: settings.ConfigDir}
			if id != "" {
				agent.Put(id, "an old message")
			}
			session, err := claude.Open(t.Context(), agentruntest.Connect(t, agent), id)
			if err != nil {
				t.Fatal(err)
			}
			for from, own := range map[acp.SessionId]bool{session.ID(): true, "a2db4d4e510b4de55": false} {
				update := acpclient.Update{SessionID: from, Kind: "tool_call", Raw: json.RawMessage(`{"update":{"sessionUpdate":"tool_call"}}`)}
				if nested, signal := claude.Nested(update), claude.Update(update); nested == own || signal.Working != own {
					t.Errorf("a tool call on the session %s: nested %t, working %t, want it to be the agent's own: %t", from, nested, signal.Working, own)
				}
			}
		})
	}
}
