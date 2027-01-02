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
		Environment: []string{"HOME=/home/legion", "APP_SERVER_LOGS=/tmp/logs"},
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

func TestTheSkillsGoIntoCodexsHome(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	want := filepath.Join(settings.Home, "skills")
	if host, got := program.Skills(); host != "codex" || got != want {
		t.Errorf("the skills of %s go to %s, want those of codex in %s", host, got, want)
	}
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
	logs := slices.DeleteFunc(slices.Clone(command.Environment), func(pair string) bool { return !strings.HasPrefix(pair, "APP_SERVER_LOGS=") })
	if len(logs) == 0 || logs[len(logs)-1] != "APP_SERVER_LOGS=" {
		t.Errorf("the adapter gets %q, want no log: it writes the environment of each tool server into it", logs)
	}
	kept := `"model_instructions_file":"` + settings.RoleText + `","approval_policy":"never","sandbox_mode":"danger-full-access","allow_login_shell":false,"check_for_update_on_startup":false,` +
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
	want := map[string]string{"ENVOY_INBOUND": "off", "HOME": "/elsewhere", "CODEX_HOME": settings.Home, "ENVOY_LAUNCHER_SOCKET": settings.Socket,
		"APP_SERVER_LOGS": "/tmp/logs"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the tool server gets %v, want %v: Codex gives it nothing but what the request names", got, want)
	}
}

func TestAConversationOfCodexIsNamedByItsID(t *testing.T) {
	t.Parallel()
	_, settings := prepare(t)
	keep(t, settings, first, "{}")
	for _, id := range []string{"", "*", "01a2c573", "../" + conversation} {
		if files, err := codex.Files(settings.Home, id); err == nil {
			t.Errorf("the conversation %q has the files %q, want an error", id, files)
		}
	}
	files, err := codex.Files(settings.Home, conversation)
	if err != nil || len(files) != 1 {
		t.Fatalf("the conversation has the files %q (%v), want one", files, err)
	}
	const other = "01a2c573-8b4a-7872-a8e5-fb75faff5c7b"
	for path, want := range map[string]bool{
		files[0]:                            true,
		filepath.Join(settings.Home, first): false,
		filepath.Join(settings.Home+"-2", "sessions", "2026", "12", "30", first): false,
		filepath.Dir(files[0]) + "/../30/" + first:                               false,
		strings.ReplaceAll(files[0], conversation, other):                        false,
		filepath.Join(filepath.Dir(files[0]), "notes-"+conversation+".jsonl"):    false,
	} {
		if got := codex.Keeps(settings.Home, path, conversation); got != want {
			t.Errorf("Codex keeps the conversation in %s: %t, want %t", path, got, want)
		}
	}
}

// Codex takes a text that a request adds only for a conversation that begins with it, so the role's text comes with
// the settings of each start (TestCommandHoldsTheRolesSettings).
func TestOpenAddsNothingToCodexsInstructions(t *testing.T) {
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
			var opened map[string]any
			if err := json.Unmarshal(requests[1].Params, &opened); err != nil {
				t.Fatal(err)
			}
			if _, added := opened["systemPrompt"]; added || opened["cwd"] != settings.Directory {
				t.Errorf("the program got %s, want the directory and no text", requests[1].Params)
			}
		})
	}
}

func TestCodexOpensNoConversationUntilItTrustsTheHooksOfTheStart(t *testing.T) {
	t.Parallel()
	const listed = `{"cwd":"/work","hooks":[{"key":"/home/config.toml:stop:0:0","currentHash":"sha256:b","source":"user","trustStatus":"untrusted"},` +
		`{"key":"/<session-flags>/config.toml:session_start:0:0","currentHash":"sha256:a","source":"sessionFlags","trustStatus":"untrusted"}],"warnings":[],"errors":[]}`
	for name, tc := range map[string]struct {
		answers map[string]string
		refusal string
	}{
		"it trusts them":             {answers: map[string]string{"_codex/hooks/list": listed, "_codex/hooks/trust": `{"trusted":true}`}},
		"it knows no hooks":          {refusal: "Method not found"},
		"it did not read them":       {answers: map[string]string{"_codex/hooks/list": `{"hooks":[],"errors":["bad hook"]}`}, refusal: "bad hook"},
		"it does not trust them":     {answers: map[string]string{"_codex/hooks/list": listed, "_codex/hooks/trust": `{"trusted":false}`}, refusal: `{"trusted":false}`},
		"it has no way to trust one": {answers: map[string]string{"_codex/hooks/list": listed}, refusal: "Method not found"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, settings := prepare(t)
			settings.Hooks = agentrun.GoalHooks()
			program, err := codex.Prepare(settings)
			if err != nil {
				t.Fatal(err)
			}
			agent := &agentruntest.Agent{ConfigDir: t.TempDir(), Extensions: tc.answers}
			_, err = program.Open(t.Context(), agentruntest.Connect(t, agent), "")
			var opened, trusted bool
			for _, request := range agent.Requests() {
				opened = opened || request.Method == acp.AgentMethodSessionNew
				if request.Method == "_codex/hooks/trust" {
					trusted = true
					var asked, want any
					if err := errors.Join(json.Unmarshal(request.Params, &asked), json.Unmarshal([]byte(`{"cwd":"`+settings.Directory+
						`","hooks":[{"key":"/<session-flags>/config.toml:session_start:0:0","currentHash":"sha256:a"}]}`), &want)); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(asked, want) {
						t.Errorf("Codex is asked to trust %s, want the hook of this start alone", request.Params)
					}
				}
			}
			if tc.refusal == "" {
				if err != nil || !opened || !trusted {
					t.Errorf("the conversation is open: %t, the hooks are trusted: %t (%v)", opened, trusted, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) || opened {
				t.Errorf("the conversation is open: %t, with the error %v, want none and %q", opened, err, tc.refusal)
			}
		})
	}
}

func TestCodexGetsTheHooksOfTheStart(t *testing.T) {
	t.Parallel()
	_, settings := prepare(t)
	settings.Model, settings.Hooks = "", map[string]any{"SessionStart": []string{"a hook"}}
	program, err := codex.Prepare(settings)
	if err != nil {
		t.Fatal(err)
	}
	environment := strings.Join(program.Command().Environment, "\n")
	if !strings.Contains(environment, `"hooks":{"SessionStart":["a hook"]}`) {
		t.Errorf("Codex gets %s, want its hooks", environment)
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
	shown        = `{"timestamp":"2026-12-30T05:36:54.205Z","ordinal":8,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"item_1","client_id":"f46f58b9","content":[{"type":"text","text":"What is the role word?","text_elements":[]}]}}}`
	shownSteered = `{"timestamp":"2026-12-30T05:37:05.811Z","ordinal":39,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"item_3","client_id":"7a123c87","content":[{"type":"text","text":"Say also the word STEER.","text_elements":[]}]}}}`
	noted        = `{"timestamp":"2026-12-30T05:37:06.810Z","ordinal":39,"type":"response_item","payload":{"type":"message","id":"msg_4","role":"user","content":[{"type":"input_text","text":"The stop ended your background subagent 01a2c651-0368-7912-9598-5511a953b97f, so it does not run any more and gives no result."},{"type":"input_text","text":"Does it run?"}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":["user.text","user.text"]}}}`
	compacted    = `{"timestamp":"2026-12-30T05:38:45.708Z","ordinal":21,"type":"compacted","payload":{"message":"Another language model started to solve this problem"}}`
	shownPicture = `{"timestamp":"2026-12-31T09:17:32.336Z","ordinal":106,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"item_2","client_id":"9b4cb217","content":[{"type":"text","text":"Answer OK only.","text_elements":[]},{"type":"image","image_url":"data:image/png;base64,iVBORw0KGgo="}]},"started_at_ms":1798708652335,"completed_at_ms":1798708652336}}`
	broken       = `{"timestamp":"2026-12-31T07:36:39.514Z","ordinal":7,"type":"response_item","payload":{"type":"message","id":"msg_5","role":"user","content":[{"type":"input_text","text":"Look."},{"type":"input_text","text":"image content omitted because it could not be processed"}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":["user.text","images.preparation_error"]}}}`
	begun        = `{"timestamp":"2026-12-30T05:38:40.100Z","ordinal":18,"type":"event_msg","payload":{"type":"task_started","turn_id":"01a2c54c-0001"}}`
	completed    = `{"timestamp":"2026-12-30T05:38:42.100Z","ordinal":20,"type":"event_msg","payload":{"type":"task_complete","turn_id":"01a2c54c-0001","last_agent_message":null}}`
	toolEnded    = `{"timestamp":"2026-12-30T05:38:41.900Z","ordinal":20,"type":"response_item","payload":{"type":"function_call_output","call_id":"call_1","output":"done"}}`
	aborted      = `{"timestamp":"2026-12-30T05:38:41.100Z","ordinal":19,"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`
	requested    = `{"timestamp":"2026-12-30T05:37:06.410Z","ordinal":38,"type":"token_usage_record","payload":{"thread_id":"` + conversation + `","usage":{}}}`
)

func TestAConversationIsReadWithoutASymlink(t *testing.T) {
	t.Parallel()
	for at, want := range map[string]string{"nothing": "", "day": "sessions/2026/12/30", "a linked directory": "sessions/2026/12/31", "file": "sessions/2026/12/30/" + first} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			program, settings := prepare(t)
			keep(t, settings, first, question, shown)
			if err := os.Mkdir(filepath.Join(settings.Home, "sessions/2026/12/31"), 0o700); err != nil {
				t.Fatal(err)
			}
			if want != "" {
				path, apart := filepath.Join(settings.Home, want), filepath.Join(t.TempDir(), "apart")
				if err := errors.Join(os.Rename(path, apart), os.Symlink(apart, path)); err != nil {
					t.Fatal(err)
				}
				want = path + " is a symlink"
			}
			found, err := program.Shows(conversation, []string{"f46f58b9"})
			if want == "" && (found.ID == "" || err != nil) || want != "" && (found.ID != "" || err == nil || err.Error() != want) {
				t.Errorf("shown %+v (%v), want the error %q", found, err, want)
			}
		})
	}
}

func TestConversationShowsAMessageUnderItsID(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	want := func(when string, want agentrun.Shown, sent ...string) {
		t.Helper()
		if got, err := program.Shows(conversation, sent); !reflect.DeepEqual(got, want) || err != nil {
			t.Errorf("%s: %+v, %v, want %+v", when, got, err, want)
		}
	}
	none := agentrun.Shown{}
	want("a conversation without a file", none, "f46f58b9")
	keep(t, settings, first, surroundings, question, shown, requested, toolEnded, everything, shownPicture, requested, compacted)
	want("the row with the words alone", none, "7a123c87")
	keep(t, settings, second, steered, shownSteered)
	want("a message of the older file", agentrun.Shown{ID: "f46f58b9", Message: "item_1", Blocks: 1, Read: true}, "f46f58b9", "a later try")
	want("one that came during a turn, with no request after it", agentrun.Shown{ID: "7a123c87", Message: "item_3", Blocks: 1}, "7a123c87")
	want("the row of a message", none, "msg_3")
	want("no ID", none)
	keep(t, settings, second, steered, shownSteered, requested, toolEnded, noted)
	want("one that the model answered", agentrun.Shown{ID: "7a123c87", Message: "item_3", Blocks: 1, Read: true}, "7a123c87")
	want("one with only the request of a compaction after it, and one of a later file", agentrun.Shown{ID: "9b4cb217", Message: "item_2", Blocks: 2}, "9b4cb217")
}

func TestOnlyAnAnswerToTheAgentReadsAMessage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rows []string
		want bool
	}{
		"nothing after it":                          {[]string{begun, requested, shownSteered, completed}, false},
		"an answer after it":                        {[]string{begun, shownSteered, requested, completed}, true},
		"an answer that runs a tool":                {[]string{begun, shownSteered, requested, toolEnded}, true},
		"an answer, and a person stops the tool":    {[]string{begun, shownSteered, requested, aborted}, true},
		"the next turn began":                       {[]string{begun, requested, shownSteered, completed, begun}, false},
		"a person stopped the request":              {[]string{begun, shownSteered, aborted}, false},
		"a compaction before its own row":           {[]string{shownSteered, begun, requested}, false},
		"it dies before its own row":                {[]string{shownSteered, begun, requested, begun, completed}, false},
		"a compaction asks once":                    {[]string{shownSteered, begun, requested, compacted, completed}, false},
		"it asks twice":                             {[]string{shownSteered, begun, requested, requested, compacted, completed}, false},
		"the turn after it reads the message":       {[]string{shownSteered, begun, requested, requested, compacted, completed, begun, requested, completed}, true},
		"the model had the message before":          {[]string{begun, shownSteered, requested, completed, begun, requested, requested, compacted, completed}, true},
		"inside a turn, before the next request":    {[]string{begun, requested, toolEnded, shownSteered, requested, requested, compacted}, false},
		"inside a turn, after the next request":     {[]string{begun, shownSteered, requested, requested, compacted, requested, completed}, true},
		"inside a turn, after an answer":            {[]string{begun, shownSteered, requested, toolEnded, requested, compacted}, true},
		"no row says that its turn began":           {[]string{shownSteered, requested, compacted}, false},
		"no such row, the model had it before":      {[]string{shownSteered, requested, toolEnded, requested, compacted}, true},
		"two compactions, and nothing between them": {[]string{shownSteered, begun, requested, compacted, completed, begun, requested, compacted, completed}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, settings := prepare(t)
			keep(t, settings, first, tc.rows...)
			shown, err := program.Shows(conversation, []string{"7a123c87"})
			if shown.ID != "7a123c87" || shown.Read != tc.want || err != nil {
				t.Errorf("shown as %+v (%v), want it read: %t", shown, err, tc.want)
			}
		})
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

func TestPlaceOfAMessage(t *testing.T) {
	t.Parallel()
	blocks := func(blocks ...acp.ContentBlock) agentrun.Sought { return agentrun.Sought{Blocks: blocks} }
	text := blocks(acp.TextBlock("What is the role word?"))
	rows := []string{question, shown, surroundings, everything, steered, shownSteered}
	for name, tc := range map[string]struct {
		sought agentrun.Sought
		rows   []string
		want   agentrun.Place
	}{
		"two messages later":     {text, rows, agentrun.Place{Row: "msg_1", Later: 2}},
		"before a compaction":    {text, []string{question, shown, compacted, steered}, agentrun.Place{}},
		"again after it":         {text, []string{question, compacted, question, shown}, agentrun.Place{Row: "msg_1"}},
		"the ID of its row":      {agentrun.Sought{ID: "msg_2"}, rows, agentrun.Place{Row: "msg_2", Later: 1}},
		"in the same moment":     {agentrun.Sought{Blocks: text.Blocks, Since: time.Date(2026, 12, 30, 5, 36, 54, 204_000_000, time.UTC)}, rows, agentrun.Place{}},
		"a part of a message":    {blocks(acp.TextBlock("Say PICTURE only.")), rows, agentrun.Place{}},
		"nothing to look for":    {agentrun.Sought{}, rows, agentrun.Place{}},
		"what Codex wrote":       {blocks(acp.TextBlock("<environment_context>\n  <cwd>/work</cwd>\n</environment_context>")), rows, agentrun.Place{}},
		"a picture that is lost": {blocks(acp.TextBlock("Look."), acp.ImageBlock("iVBORw0K", "image/png")), append(slices.Clone(rows), broken), agentrun.Place{Row: "msg_5"}},
		"each kind of block": {blocks(acp.TextBlock("Say PICTURE only."), acp.ImageBlock("AAAA", "image/png"), acp.ResourceLinkBlock("plan.md", "file:///work/plan.md"),
			acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///work/note.md", Text: "The note."}}),
			acp.TextBlock("  Second text.\n")), rows, agentrun.Place{Row: "msg_2", Later: 1}},
	} {
		program, settings := prepare(t)
		keep(t, settings, first, tc.rows...)
		if place, err := program.Place(conversation, tc.sought); place != tc.want || err != nil {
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

func TestACopyOnlyReadsBeforeItGetsItsFirstPrompt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode string
		want bool
	}{
		"the program takes the mode":     {want: true},
		"the program keeps its own mode": {mode: "agent-full-access"},
		"the answer does not say a mode": {mode: "none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, settings := prepare(t)
			agent := &agentruntest.Agent{
				ConfigDir: t.TempDir(),
				Settings:  map[string]string{"mode": "agent-full-access"},
				Copies: func(copied *agentruntest.Copy) {
					if tc.mode == "none" {
						copied.Settings = nil
					} else if tc.mode != "" {
						copied.Settings["mode"] = tc.mode
					}
				},
			}
			session, err := program.Open(t.Context(), agentruntest.Connect(t, agent), "")
			if err != nil {
				t.Fatal(err)
			}
			copied, _, err := program.Fork(t.Context(), session)
			var methods []string
			for _, request := range agent.Requests()[2:] {
				methods = append(methods, request.Method)
			}
			if !tc.want {
				if err == nil || copied != nil || !slices.Equal(methods, []string{acp.AgentMethodSessionFork, acp.AgentMethodSessionDelete}) {
					t.Fatalf("got the copy %v (%v) after %q, want none, and that the program deletes it", copied, err, methods)
				}
				return
			}
			if err != nil || copied.ID() == session.ID() || !slices.Equal(methods, []string{acp.AgentMethodSessionFork}) {
				t.Fatalf("got the copy %v (%v) after %q", copied, err, methods)
			}
			var asked any
			if err := json.Unmarshal(agent.Requests()[2].Params, &asked); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf(`{"configOptions":[{"configId":"mode","value":"read-only"}],"cwd":%q,"sessionId":%q}`, settings.Directory, session.ID())
			if got := asJSON(t, asked); got != want {
				t.Fatalf("the program got\n%s\nwant\n%s", got, want)
			}
		})
	}
}
