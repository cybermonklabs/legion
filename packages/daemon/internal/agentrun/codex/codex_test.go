package codex_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const conversation = "01a2c573-8b4a-7872-a8e5-fb75faff5c7a"

func prepare(t *testing.T) (*codex.Codex, codex.Settings) {
	t.Helper()
	dir := t.TempDir()
	settings := codex.Settings{
		Adapter:     []string{"/opt/node/bin/node", "/opt/codex-acp/dist/index.js"},
		Codex:       "/opt/codex/bin/codex",
		Environment: []string{"HOME=/home/legion"},
		Directory:   filepath.Join(dir, "work"),
		Home:        filepath.Join(dir, "codex"),
		Socket:      "/tmp/a7/agent.sock",
		RoleText:    filepath.Join(dir, "role.md"),
		Model:       "openai/gpt-5.4-nano",
	}
	if err := os.WriteFile(settings.RoleText, []byte("You are the implementer."), 0o600); err != nil {
		t.Fatal(err)
	}
	program, err := codex.Prepare(settings)
	if err != nil {
		t.Fatal(err)
	}
	return program, settings
}

func TestCommandHoldsTheRolesSettings(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	command := program.Command()
	if !slices.Equal(command.Argv, settings.Adapter) || command.Directory != settings.Directory {
		t.Fatalf("got the command %+v", command)
	}
	for _, want := range []string{
		"HOME=/home/legion", "CODEX_HOME=" + settings.Home, "CODEX_PATH=/opt/codex/bin/codex", "ENVOY_LAUNCHER_SOCKET=/tmp/a7/agent.sock",
	} {
		if !slices.Contains(command.Environment, want) {
			t.Errorf("the environment %q lacks %s", command.Environment, want)
		}
	}
	const kept = `"approval_policy":"never","sandbox_mode":"danger-full-access","check_for_update_on_startup":false,` +
		`"features":{"code_mode":true,"multi_agent_v2":{"enabled":true,"non_code_mode_only":false,"wait_agent_enabled":true}},` +
		`"tools":{"experimental_request_user_input":{"enabled":false}}`
	wantConfig(t, command.Environment, `{"model":"openai/gpt-5.4-nano",`+kept+`}`)

	settings.Model, settings.Effort = "gpt-example", "xhigh"
	settings.Gateway = codex.Gateway{URL: "https://models.example/v1", TokenFile: "/var/run/operator/token"}
	program, err := codex.Prepare(settings)
	if err != nil {
		t.Fatal(err)
	}
	wantConfig(t, program.Command().Environment, `{"model":"gpt-example","model_reasoning_effort":"xhigh","model_provider":"legion","model_providers":{"legion":{`+
		`"name":"Legion Responses gateway","base_url":"https://models.example/v1","wire_api":"responses","requires_openai_auth":false,`+
		`"auth":{"command":"/bin/cat","args":["/var/run/operator/token"],"refresh_interval_ms":300000}}},`+kept+`}`)

	settings.Gateway = codex.Gateway{URL: "https://models.example/v1", CommandFile: "/run/7/key-command"}
	if program, err = codex.Prepare(settings); err != nil {
		t.Fatal(err)
	}
	wantConfig(t, program.Command().Environment, `{"model":"gpt-example","model_reasoning_effort":"xhigh","model_provider":"legion","model_providers":{"legion":{`+
		`"name":"Legion Responses gateway","base_url":"https://models.example/v1","wire_api":"responses","requires_openai_auth":false,`+
		`"auth":{"command":"/bin/sh","args":["/run/7/key-command"],"refresh_interval_ms":300000,"timeout_ms":30000}}},`+kept+`}`)
}

func wantConfig(t *testing.T, environment []string, want string) {
	t.Helper()
	for _, pair := range environment {
		got, found := strings.CutPrefix(pair, "CODEX_CONFIG=")
		if !found {
			continue
		}
		var held, wanted any
		if err := errors.Join(json.Unmarshal([]byte(got), &held), json.Unmarshal([]byte(want), &wanted)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(held, wanted) {
			t.Errorf("Codex is configured with\n%s\nwant\n%s", got, want)
		}
		return
	}
	t.Errorf("the environment %q configures nothing", environment)
}

func TestEachToolServerGetsTheEnvironmentOfTheRole(t *testing.T) {
	t.Parallel()
	_, settings := prepare(t)
	settings.ToolServers = []acp.McpServer{{Stdio: &acp.McpServerStdio{Name: "envoy", Command: "/opt/bun", Args: []string{"server.js"},
		Env: []acp.EnvVariable{{Name: "ENVOY_INBOUND", Value: "off"}, {Name: "HOME", Value: "/elsewhere"}}}}}
	program, err := codex.Prepare(settings)
	if err != nil {
		t.Fatal(err)
	}
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), ""); err != nil {
		t.Fatal(err)
	}
	var opened struct {
		Servers []acp.McpServer `json:"mcpServers"`
	}
	if err := json.Unmarshal(agent.Requests()[1].Params, &opened); err != nil {
		t.Fatal(err)
	}
	if len(opened.Servers) != 1 || opened.Servers[0].Stdio == nil {
		t.Fatalf("the program got the tool servers %+v", opened.Servers)
	}
	got := map[string]string{}
	for _, each := range opened.Servers[0].Stdio.Env {
		if _, twice := got[each.Name]; twice {
			t.Errorf("the tool server gets %s twice", each.Name)
		}
		got[each.Name] = each.Value
	}
	want := map[string]string{"ENVOY_INBOUND": "off", "HOME": "/elsewhere", "CODEX_HOME": settings.Home, "ENVOY_LAUNCHER_SOCKET": settings.Socket}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the tool server gets %v, want %v: Codex gives it nothing but what the request names", got, want)
	}
}

func TestAConversationOfAnotherHomeIsCopiedWhenThisHomeHoldsNone(t *testing.T) {
	t.Parallel()
	const name = "sessions/2026/12/31/rollout-2026-12-31T00-41-25-" + conversation + ".jsonl"
	for what, tc := range map[string]struct{ old, held, want string }{
		"a home without the conversation": {old: "old\n", want: "old\n"},
		"a home that went on with it":     {old: "old\n", held: "old\nnew\n", want: "old\nnew\n"},
		"a file that went with its pod":   {},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			_, settings := prepare(t)
			settings.Conversation = conversation
			settings.ConversationFile = filepath.Join(t.TempDir(), "codex", "claim", "1", name)
			put := func(file, content string) {
				if content == "" {
					return
				}
				if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(content), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			put(settings.ConversationFile, tc.old)
			put(filepath.Join(settings.Home, name), tc.held)
			if _, err := codex.Prepare(settings); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(settings.Home, name))
			if string(got) != tc.want || (err != nil) != (tc.want == "") {
				t.Errorf("the home holds the conversation %q (%v), want %q", got, err, tc.want)
			}
		})
	}
}

func TestOpenGivesTheRolesTextEachTime(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id     string
		method string
	}{
		"a new conversation":  {method: acp.AgentMethodSessionNew},
		"an old conversation": {id: conversation, method: acp.AgentMethodSessionLoad},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, settings := prepare(t)
			agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
			if tc.id != "" {
				agent.Put(tc.id, "an old message")
			}
			if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), tc.id); err != nil {
				t.Fatal(err)
			}
			requests := agent.Requests()
			if len(requests) != 2 || requests[1].Method != tc.method {
				t.Fatalf("the program got %+v", requests)
			}
			var opened struct {
				Cwd    string           `json:"cwd"`
				Prompt acp.SystemPrompt `json:"systemPrompt"`
			}
			if err := json.Unmarshal(requests[1].Params, &opened); err != nil {
				t.Fatal(err)
			}
			if opened.Cwd != settings.Directory || opened.Prompt.Mode != "append" || len(opened.Prompt.Content) != 1 ||
				opened.Prompt.Content[0].Text == nil || opened.Prompt.Content[0].Text.Text != "You are the implementer." {
				t.Errorf("the program got %s", requests[1].Params)
			}
		})
	}
}

func TestOpenOfAnUnknownConversationHasItsOwnError(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); !errors.Is(err, agentrun.ErrConversationGone) {
		t.Errorf("got %v, want ErrConversationGone", err)
	}
}

func TestEndingOfATurn(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	var answered acp.PromptResponse
	if err := json.Unmarshal([]byte(`{"stopReason":"end_turn","_meta":{"quota":{"token_count":{"totalTokens":10942},"model_usage":[{"model":"openai/gpt-5.4-nano","token_count":{"totalTokens":10942}}]}}}`), &answered); err != nil {
		t.Fatal(err)
	}
	refused := func(code int, message, data string) error {
		return &acp.RequestError{Code: code, Message: message, Data: json.RawMessage(data)}
	}
	for name, tc := range map[string]struct {
		response acp.PromptResponse
		failure  error
		want     journal.Ending
	}{
		"a completed turn": {
			response: answered,
			want:     journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: "openai/gpt-5.4-nano"},
		},
		"a cancelled turn": {
			response: acp.PromptResponse{StopReason: acp.StopReasonCancelled},
			want:     journal.Ending{Reason: launcherwire.EndReasonStopped},
		},
		"an overloaded model": {
			failure: refused(-32603, "Internal error", `{"message":"Codex turn failed.","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":529}}}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "529", Message: "Codex turn failed.", Retryable: &yes}},
		},
		"a rate limit": {
			failure: refused(-32603, "Internal error", `{"message":"Codex turn failed.","codexErrorInfo":{"responseTooManyFailedAttempts":{"httpStatusCode":429}}}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "429", Message: "Codex turn failed.", Retryable: &yes}},
		},
		"an error without a status": {
			failure: refused(-32603, "Internal error", `{"message":"Codex turn failed.","codexErrorInfo":"other"}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "other", Message: "Codex turn failed."}},
		},
		"a broken stream without a status": {
			failure: refused(-32603, "Internal error", `{"message":"Codex turn failed.","codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":null}}}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "responseStreamDisconnected", Message: "Codex turn failed."}},
		},
		"a full conversation": {
			failure: refused(-32603, "Internal error", `{"message":"Codex turn failed.","codexErrorInfo":"contextWindowExceeded"}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "context_overflow", Message: "Codex turn failed.", Retryable: &no}},
		},
		"a model that refuses": {
			failure: refused(-32603, "Internal error", `{"message":"Codex turn failed.","codexErrorInfo":"cyberPolicy"}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "model_refused", Message: "Codex turn failed.", Retryable: &no}},
		},
		"a model that refuses for another rule": {
			failure: refused(-32603, "Internal error", `{"message":"Codex turn failed.","codexErrorInfo":"misalignmentPolicyViolation"}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "model_refused", Message: "Codex turn failed.", Retryable: &no}},
		},
		"a request that the model's API refuses": {
			failure: refused(-32603, "Internal error", `{"message":"Codex turn failed.","codexErrorInfo":"badRequest"}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "badRequest", Message: "Codex turn failed.", Retryable: &no}},
		},
		"a refused login": {
			failure: refused(-32000, "Authentication required", ``),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "-32000", Message: "Authentication required"}},
		},
		"a Codex that was killed and starts again": {
			failure: refused(1001, "The Codex app-server was killed by SIGKILL.", `{"exitCode":null,"signal":"SIGKILL","restartable":true}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "1001", Message: "The Codex app-server was killed by SIGKILL.", Retryable: &yes}},
		},
		"a Codex that died before the conversation had a message": {
			failure: refused(1001, "Session 01a2 had no messages yet and was lost when the Codex app-server restarted. Start a new session.", `{"exitCode":null,"signal":null,"restartable":false}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonInterrupted},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			got, want := asJSON(t, program.Ending(tc.response, tc.failure)), asJSON(t, tc.want)
			if got != want {
				t.Errorf("got %s, want %s", got, want)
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

func keep(t *testing.T, settings codex.Settings, name string, rows ...string) {
	t.Helper()
	path := filepath.Join(settings.Home, "sessions", "2026", "12", "30", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

const (
	first  = "rollout-2026-12-30T05-36-53-" + conversation + ".jsonl"
	second = "rollout-2026-12-30T05-40-06-" + conversation + "_01a2c54c-5ff3-70c3-82e4-dc1eedbf5a78.jsonl"

	surroundings = `{"timestamp":"2026-12-30T05:36:54.199Z","ordinal":3,"type":"response_item","payload":{"type":"message","id":"msg_0","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/work</cwd>\n</environment_context>"}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":["environments.environment_context"]}}}`
	question     = `{"timestamp":"2026-12-30T05:36:54.204Z","ordinal":7,"type":"response_item","payload":{"type":"message","id":"msg_1","role":"user","content":[{"type":"input_text","text":"What is the role word?"}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":["user.text"]}}}`
	everything   = `{"timestamp":"2026-12-30T05:36:55.273Z","ordinal":17,"type":"response_item","payload":{"type":"message","id":"msg_2","role":"user","content":[{"type":"input_text","text":"Say PICTURE only."},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0K","detail":"high"},{"type":"input_text","text":"[@plan.md](file:///work/plan.md)"},{"type":"input_text","text":"[@note.md](file:///work/note.md)\n<context ref=\"file:///work/note.md\">\nThe note.\n</context>"},{"type":"input_text","text":"  Second text.\n"}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":["user.text","user.image","user.text","user.text","user.text"]}}}`
	steered      = `{"timestamp":"2026-12-30T05:37:05.810Z","ordinal":38,"type":"response_item","payload":{"type":"message","id":"msg_3","role":"user","content":[{"type":"input_text","text":"Say also the word STEER."}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":["user.text"]}}}`
	shown        = `{"timestamp":"2026-12-30T05:36:54.205Z","ordinal":8,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"item_1","content":[{"type":"text","text":"What is the role word?","text_elements":[]}]}}}`
	shownSteered = `{"timestamp":"2026-12-30T05:37:05.811Z","ordinal":39,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"item_3","client_id":"7a123c87","content":[{"type":"text","text":"Say also the word STEER.","text_elements":[]}]}}}`
	noted        = `{"timestamp":"2026-12-30T05:37:06.810Z","ordinal":39,"type":"response_item","payload":{"type":"message","id":"msg_4","role":"user","content":[{"type":"input_text","text":"The stop ended your background subagent 01a2c651-0368-7912-9598-5511a953b97f, so it does not run any more and gives no result."},{"type":"input_text","text":"Does it run?"}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":["user.text","user.text"]}}}`
	compacted    = `{"timestamp":"2026-12-30T05:38:45.708Z","ordinal":21,"type":"compacted","payload":{"message":"Another language model started to solve this problem"}}`
	requested    = `{"timestamp":"2026-12-30T05:37:06.410Z","ordinal":38,"type":"token_usage_record","payload":{"thread_id":"` + conversation + `","usage":{}}}`
)

func TestConversationShowsAMessage(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	text := func(text string) []acp.ContentBlock { return []acp.ContentBlock{acp.TextBlock(text)} }
	if found, err := program.Shows(conversation, agentrun.Sought{Blocks: text("What is the role word?")}); found || err != nil {
		t.Fatalf("a conversation without a file: %t, %v", found, err)
	}
	keep(t, settings, first, surroundings, question, everything, requested, compacted)
	keep(t, settings, second, steered, shownSteered, requested, noted)
	all := []acp.ContentBlock{
		acp.TextBlock("Say PICTURE only."), acp.ImageBlock("iVBORw0K", "image/png"), acp.ResourceLinkBlock("plan.md", "file:///work/plan.md"),
		acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///work/note.md", Text: "The note."}}),
		acp.TextBlock("  Second text.\n"),
	}
	at := time.Date(2026, 12, 30, 5, 36, 54, 204_000_000, time.UTC)
	none, last := agentrun.Place{}, agentrun.Place{Row: "msg_3", Later: 1, Message: "item_3"}
	for name, tc := range map[string]struct {
		sought agentrun.Sought
		want   bool
		place  agentrun.Place
	}{
		"a message of the older file":               {agentrun.Sought{Blocks: text("What is the role word?")}, true, none},
		"the same one, after a limit":               {agentrun.Sought{Blocks: text("What is the role word?"), Since: at}, false, none},
		"each kind of block":                        {agentrun.Sought{Blocks: all}, true, none},
		"the first block and any others":            {agentrun.Sought{Blocks: all[:1], More: true}, true, none},
		"the first block alone":                     {agentrun.Sought{Blocks: all[:1]}, false, none},
		"another picture":                           {agentrun.Sought{Blocks: []acp.ContentBlock{all[0], acp.ImageBlock("AAAA", "image/png")}, More: true}, false, none},
		"what Codex itself wrote for the model":     {agentrun.Sought{Blocks: text("<environment_context>\n  <cwd>/work</cwd>\n</environment_context>")}, false, none},
		"a message during a turn, in a new file":    {agentrun.Sought{Blocks: text("Say also the word STEER.")}, true, last},
		"the ID of its row":                         {agentrun.Sought{ID: "msg_3"}, true, last},
		"one with a request of the model after it":  {agentrun.Sought{Blocks: text("Say also the word STEER."), Seen: true}, true, last},
		"one with no request of the model after it": {agentrun.Sought{Blocks: text("Does it run?"), Seen: true}, false, agentrun.Place{Row: "msg_4", Block: 1, Blocks: 1}},
		"a message after the launcher's note":       {agentrun.Sought{Blocks: text("Does it run?")}, true, agentrun.Place{Row: "msg_4", Block: 1, Blocks: 1}},
		"the launcher's note itself": {agentrun.Sought{Blocks: text("The stop ended your background subagent 01a2c651-0368-7912-9598-5511a953b97f, so it does not run any more and gives no result."),
			More: true}, true, agentrun.Place{Row: "msg_4", Blocks: 1}},
		"one with only the request of a compaction after it": {agentrun.Sought{Blocks: text("What is the role word?"), Seen: true}, false, none},
		"nothing to look for":                                {agentrun.Sought{}, false, none},
	} {
		if found, err := program.Shows(conversation, tc.sought); found != tc.want || err != nil {
			t.Errorf("%s: shown %t (%v), want %t", name, found, err, tc.want)
		}
		if place, err := program.Place(conversation, tc.sought); place != tc.place || err != nil {
			t.Errorf("%s: the place %+v (%v), want %+v", name, place, err, tc.place)
		}
	}
}

func TestTheQuestionAsksForTheConversationsOfTheDirectory(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	_ = program.Ask(t.Context(), agentruntest.Connect(t, agent), nil)
	asked := agent.Requests()
	if last := asked[len(asked)-1]; last.Method != acp.AgentMethodSessionList || string(last.Params) != fmt.Sprintf(`{"cwd":%q}`, settings.Directory) {
		t.Fatalf("the program got %s %s, want the question for the conversations of %s", last.Method, last.Params, settings.Directory)
	}
}

func TestTheQuestionSaysWhenCodexIsNotStartedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refusal *acp.RequestError
		gone    bool
	}{
		"the adapter starts it no more": {&acp.RequestError{Code: 1001, Message: "The Codex app-server crashed 3 times in the last 5m, so the agent stopped restarting it.", Data: json.RawMessage(`{"exitCode":1,"signal":null,"restartable":false,"retryAfterMs":60000}`)}, true},
		"the adapter starts it again":   {&acp.RequestError{Code: 1001, Message: "The Codex app-server was killed by SIGKILL.", Data: json.RawMessage(`{"exitCode":null,"signal":"SIGKILL","restartable":true}`)}, false},
		"an error of Codex itself":      {&acp.RequestError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"message":"state db is locked"}`)}, false},
		"the list of the conversations": {nil, false},
	} {
		program, _ := prepare(t)
		conn := agentruntest.Connect(t, &agentruntest.Agent{ConfigDir: t.TempDir(), Answer: func() *acp.RequestError { return tc.refusal }})
		err := program.Ask(t.Context(), conn, nil)
		if gone := errors.Is(err, agentrun.ErrNoFurtherTurn); gone != tc.gone || (err == nil) != (tc.refusal == nil) {
			t.Errorf("%s: the question gave %v, want that the program can run no further turn: %t", name, err, tc.gone)
		}
	}
}

func TestPlaceCountsTheMessagesAfterIt(t *testing.T) {
	t.Parallel()
	sought := agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("What is the role word?")}}
	for name, tc := range map[string]struct {
		rows []string
		want agentrun.Place
	}{
		"two messages later":        {[]string{question, shown, surroundings, everything, steered, shownSteered}, agentrun.Place{Row: "msg_1", Message: "item_1", Later: 2}},
		"before a compaction":       {[]string{question, shown, compacted, steered}, agentrun.Place{}},
		"again after it":            {[]string{question, compacted, question, shown}, agentrun.Place{Row: "msg_1", Message: "item_1"}},
		"its ID is not written":     {[]string{question}, agentrun.Place{Row: "msg_1"}},
		"only the next one's ID is": {[]string{question, steered, shownSteered}, agentrun.Place{Row: "msg_1", Later: 1}},
	} {
		program, settings := prepare(t)
		keep(t, settings, first, tc.rows...)
		if place, err := program.Place(conversation, sought); place != tc.want || err != nil {
			t.Errorf("%s: the place %+v (%v), want %+v", name, place, err, tc.want)
		}
	}
}

func TestBlocksThatCodexGivesToTheModel(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	file := func(kind string) acp.ContentBlock {
		return acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA==", MimeType: &kind}})
	}
	for name, tc := range map[string]struct {
		block acp.ContentBlock
		want  bool
	}{
		"a text":         {acp.TextBlock("a"), true},
		"a link":         {acp.ResourceLinkBlock("a", "file:///a"), true},
		"a picture":      {acp.ImageBlock("AA==", "image/png"), true},
		"a file of text": {acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///a", Text: "a"}}), true},
		"a picture file": {file("image/png"), true},
		"a document":     {file("application/pdf"), false},
		"a sound":        {acp.AudioBlock("AA==", "audio/wav"), false},
	} {
		if got := program.Takes(tc.block); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}
