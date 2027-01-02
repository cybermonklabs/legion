package claudecode_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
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
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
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
		Environment: []string{"HOME=/home/legion", "LEGION_CLAUDE_INBOX=/run/inbox.sock"},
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
		"ENVOY_LAUNCHER_SOCKET=/tmp/a7/agent.sock",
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

func TestTheTextOfTheRoleIsReadThroughNoSymlink(t *testing.T) {
	t.Parallel()
	_, settings := prepare(t)
	text := settings.RoleText
	settings.RoleText += ".link"
	if err := os.Symlink(text, settings.RoleText); err != nil {
		t.Fatal(err)
	}
	if _, err := claudecode.Prepare(settings); err == nil || !strings.Contains(err.Error(), settings.RoleText+" is a symlink") {
		t.Errorf("Prepare with a symlink at the text of the role = %v, want a refusal that names it", err)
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
						Append   string `json:"append"`
						Snapshot *bool  `json:"snapshot"`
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
			if opened.Cwd != settings.Directory || len(opened.Servers) != 0 || !strings.HasPrefix(opened.Meta.SystemPrompt.Append, "You are the implementer.\n\nWhen a person stops your work, ") ||
				!options.Strict || options.Permissions != "none" || options.Model != settings.Model ||
				len(options.Plugins) != 2 || options.Plugins[0]["path"] != settings.Plugins[0] || options.Plugins[0]["type"] != "local" || len(opened.Meta.Claude.Raw) != 9 {
				t.Fatalf("the program got %s", requests[1].Params)
			}
			for _, message := range []string{
				`{"type":"command_lifecycle","state":"started"}`,
				`{"type":"result","subtype":"success"}`,
				`{"type":"system","subtype":"session_state_changed","state":"running"}`,
				`{"type":"system","subtype":"api_retry"}`,
				`{"type":"system","subtype":"status","status":"requesting"}`,
				`{"type":"system","subtype":"background_tasks_changed","tasks":[]}`,
				`{"type":"system","subtype":"task_notification","task_id":"b1"}`,
				`{"type":"system","subtype":"task_started","task_id":"a1"}`,
				`{"type":"system","subtype":"task_updated","task_id":"a1"}`,
			} {
				if !passesOn(t, opened.Meta.Claude.Raw, message) {
					t.Errorf("the adapter does not pass on %s, so the launcher never reads it", message)
				}
			}
			if kept := opened.Meta.SystemPrompt.Snapshot; kept == nil || *kept {
				t.Errorf("the program keeps the first system prompt of the conversation: %s", requests[1].Params)
			}
			var option struct{ ConfigID, Value string }
			if err := json.Unmarshal(requests[2].Params, &option); err != nil || option.ConfigID != "mode" || option.Value != "bypassPermissions" {
				t.Fatalf("the program got the option %s (%v)", requests[2].Params, err)
			}
		})
	}
}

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

// TestBusyFollowsTheListOfBackgroundTasks gives Claude Code's lists of its background tasks, each of which names all
// that run: a task that is not ambient makes the program busy, and a start of the program forgets the last list,
// because Claude Code sends none when it starts. A broken list never frees the actor: one with no array of tasks
// changes nothing, and a task that does not say plainly that it is ambient counts.
func TestBusyFollowsTheListOfBackgroundTasks(t *testing.T) {
	t.Parallel()
	const (
		command  = `{"task_id":"b1","task_type":"local_bash","description":"sleep 45"}`
		subagent = `{"task_id":"a1","task_type":"local_agent","subagent_type":"general-purpose","description":"Look"}`
		watcher  = `{"task_id":"m1","task_type":"monitor_mcp","description":"watch","ambient":true}`
		unclear  = `{"task_id":"m2","task_type":"monitor_mcp","description":"watch","ambient":"true"}`
	)
	list := func(tasks ...string) string {
		return `{"type":"system","subtype":"background_tasks_changed","tasks":[` + strings.Join(tasks, ",") + `],"uuid":"u","session_id":"` + conversation + `"}`
	}
	claude, settings := prepare(t)
	if claude.Busy() {
		t.Fatal("the program is busy before Claude Code named a task")
	}
	for _, step := range []struct {
		message string
		busy    bool
	}{
		{list(command), true},
		{list(command, subagent), true},
		{list(subagent), true},
		{list(watcher), false},
		{list(watcher, subagent), true},
		{`{"type":"system","subtype":"background_tasks_changed","uuid":"u","session_id":"` + conversation + `"}`, true},
		{`{"type":"system","subtype":"background_tasks_changed","tasks":null,"uuid":"u","session_id":"` + conversation + `"}`, true},
		{`{"type":"system","subtype":"background_tasks_changed","tasks":"a1","uuid":"u","session_id":"` + conversation + `"}`, true},
		{`{"type":"user","subtype":"background_tasks_changed","tasks":[],"uuid":"u","session_id":"` + conversation + `"}`, true},
		{list(), false},
		{list("null"), true},
		{list(), false},
		{list(unclear), true},
		{list(), false},
		{list(command), true},
	} {
		if signal := raw(claude, step.message); !reflect.ValueOf(signal).IsZero() {
			t.Errorf("the message %s says %+v of the turn, want nothing", step.message, signal)
		}
		if got := claude.Busy(); got != step.busy {
			t.Fatalf("after the message %s the program is busy: %t, want %t", step.message, got, step.busy)
		}
	}
	if _, err := claude.Open(t.Context(), agentruntest.Connect(t, &agentruntest.Agent{ConfigDir: settings.ConfigDir}), ""); err != nil {
		t.Fatal(err)
	}
	if claude.Busy() {
		t.Error("a new start of Claude Code has the list of the one before")
	}
}

// TestBusyHoldsTheEndOfATaskUntilClaudeCodeTakesItUp plays the messages of Claude Code 2.1.355 at the end of a
// background task, in the order in which it sent them: the word of the end, then a list without the task, then its
// turn for the end. A command ends while Claude Code is idle, so a turn starts (running). A subagent ends while
// Claude Code still runs, since it does not go idle while a background subagent runs, so the end goes into that
// run. Either is over at the next idle, and the program stays busy until then: also right after running, which the
// runner reads only after this program, so that a read of the gate in between finds the end still owed.
func TestBusyHoldsTheEndOfATaskUntilClaudeCodeTakesItUp(t *testing.T) {
	t.Parallel()
	message := func(body string) string {
		return `{"type":"system",` + body + `,"uuid":"u","session_id":"` + conversation + `"}`
	}
	state := func(s string) string { return message(`"subtype":"session_state_changed","state":"` + s + `"`) }
	list := func(tasks string) string {
		return message(`"subtype":"background_tasks_changed","tasks":[` + tasks + `]`)
	}
	ended := func(task, more string) string {
		return message(`"subtype":"task_notification","task_id":"` + task + `","status":"completed","output_file":"/tmp/o","summary":"done"` + more)
	}
	const (
		command  = `{"task_id":"b1","task_type":"local_bash","description":"sleep 45"}`
		subagent = `{"task_id":"a1","task_type":"local_agent","subagent_type":"general-purpose","description":"Look"}`
	)
	claude, settings := prepare(t)
	for _, step := range []struct {
		message string
		busy    bool
	}{
		{state("idle"), false},
		{list(command), true},
		{ended("b1", ""), true},
		{list(""), true},
		{state("running"), true},
		{state("idle"), false},

		{state("running"), false},
		{list(subagent), true},
		{ended("a1", ""), true},
		{list(""), true},
		{state("requires_action"), true},
		{state("idle"), false},

		{ended("b2", `,"reason":"unfinished_at_resume","status":"stopped"`), false},
		{ended("m1", `,"ambient":true`), false},
		{ended("b3", `,"reason":""`), true},
		{state("running"), true},
		{ended("b4", `,"reason":7`), true},
		{state("idle"), false},
		{ended("b5", ""), true},
	} {
		raw(claude, step.message)
		if got := claude.Busy(); got != step.busy {
			t.Fatalf("after the message %s the program is busy: %t, want %t", step.message, got, step.busy)
		}
	}
	if _, err := claude.Open(t.Context(), agentruntest.Connect(t, &agentruntest.Agent{ConfigDir: settings.ConfigDir}), ""); err != nil {
		t.Fatal(err)
	}
	if claude.Busy() {
		t.Error("a new start of Claude Code owes the turn that the one before owed")
	}
}

func TestOpenGivesTheModelRouteAsSettings(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		route claudelaunch.ModelRouteSettings
		want  string
	}{
		"in a file": {claudelaunch.ModelRouteSettings{File: "/tmp/a7/route.json"}, `"/tmp/a7/route.json"`},
		"in words":  {claudelaunch.ModelRouteSettings{Inline: `{"env":{"A":"0"}}`}, `{"env":{"A":"0"}}`},
		"none":      {},
	} {
		for _, id := range []string{"", conversation} {
			t.Run(name+" with the conversation "+strconv.Quote(id), func(t *testing.T) {
				t.Parallel()
				_, settings := prepare(t)
				claude, err := claudecode.Prepare(settings)
				if err != nil {
					t.Fatal(err)
				}
				claude.UseModelRoute(tc.route, settings.Environment)
				agent := &agentruntest.Agent{ConfigDir: settings.ConfigDir}
				if id != "" {
					agent.Put(id, "an old message")
				}
				if _, err := claude.Open(t.Context(), agentruntest.Connect(t, agent), id); err != nil {
					t.Fatal(err)
				}
				var opened struct {
					Meta struct {
						Claude struct {
							Options struct {
								Settings json.RawMessage `json:"settings"`
							} `json:"options"`
						} `json:"claudeCode"`
					} `json:"_meta"`
				}
				params := agent.Requests()[1].Params
				if err := json.Unmarshal(params, &opened); err != nil {
					t.Fatal(err)
				}
				if got := string(opened.Meta.Claude.Options.Settings); got != tc.want {
					t.Errorf("the program got the settings %s, want %s", got, tc.want)
				}
			})
		}
	}
}

func TestOpenOfAnUnknownConversationHasItsOwnError(t *testing.T) {
	t.Parallel()
	claude, settings := prepare(t)
	agent := &agentruntest.Agent{ConfigDir: settings.ConfigDir}
	if _, err := claude.Open(t.Context(), agentruntest.Connect(t, agent), conversation); !errors.Is(err, agentrun.ErrConversationGone) {
		t.Errorf("got %v, want ErrConversationGone", err)
	}
}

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
		raw(claude, requesting)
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

// An idle names no turn. The one of a result can come after the first request of the next turn that Claude Code
// starts itself. While a subagent runs, Claude Code is not idle after a result, and says so once after the last one.
// Text is no request: the adapter sends the text of a result once more after it, before the idle.
func TestTheIdleOfAnEarlierResultEndsNoLaterTurn(t *testing.T) {
	t.Parallel()
	const (
		idle       = `{"type":"system","subtype":"session_state_changed","state":"idle"}`
		result     = `{"type":"result","subtype":"success"}`
		subagents  = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","task_type":"local_agent","description":"Read"}]}`
		compacting = `{"type":"system","subtype":"status","status":"compacting"}`
		output     = "output"
	)
	for name, tc := range map[string]struct {
		messages []string
		ends     []bool
	}{
		"in its time":                              {[]string{result, idle}, []bool{true}},
		"after the text of its result once more":   {[]string{result, output, idle}, []bool{true}},
		"after the request of the next turn":       {[]string{result, requesting, idle, output, result, idle}, []bool{false, true}},
		"after the compaction of the next turn":    {[]string{result, compacting, idle, result, idle}, []bool{false, true}},
		"in a next turn that never gets a result":  {[]string{result, requesting, output, idle, output, idle}, []bool{false, true}},
		"while a subagent runs, for the next turn": {[]string{subagents, result, requesting, idle}, []bool{true}},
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
		requesting: {Running: true, Asked: true},
		`{"type":"system","subtype":"status","status":"requesting","user_message_uuids":["67df848a-03fd-4c51-96e2-652c033f3e11"]}`: {Asked: true},
		`{"type":"system","subtype":"status","status":"compacting"}`:                                                               {Running: true, Asked: true},
		`{"type":"system","subtype":"status","status":null}`:                                                                       {},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"queued"}`:                      {},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"started"}`:                     {Took: "67df848a-03fd-4c51-96e2-652c033f3e11"},
		`{"type":"command_lifecycle","command_uuid":"67df848a-03fd-4c51-96e2-652c033f3e11","state":"completed"}`:                   {},
		`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"error_status":529,"error":"overloaded"}`:             {Asked: true},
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

func TestTheWaitForASubagentIsACallThatOnlyClaudeCodeTellsOf(t *testing.T) {
	t.Parallel()
	started := func(kind, more string) string {
		return `{"type":"system","subtype":"task_started","task_id":"a653ec4b9c392e659","run_id":"0mwvsm1ex-bde9aa8a","description":"Run the check","task_type":"` + kind + `","prompt":"Check."` + more + `}`
	}
	updated := func(patch string) string {
		return `{"type":"system","subtype":"task_updated","task_id":"a653ec4b9c392e659","run_id":"0mwvsm1ex-bde9aa8a","patch":` + patch + `}`
	}
	const (
		call  = `,"tool_use_id":"toolu_1"`
		ended = `{"type":"system","subtype":"task_notification","task_id":"a653ec4b9c392e659","run_id":"0mwvsm1ex-bde9aa8a","tool_use_id":"toolu_1","status":"completed","output_file":"","summary":"done"}`
	)
	type step struct {
		message string
		want    agentrun.HiddenCall
	}
	list := func(tasks string) string {
		return `{"type":"system","subtype":"background_tasks_changed","tasks":[` + tasks + `]}`
	}
	again := func(message string) string {
		return strings.Replace(message, "0mwvsm1ex-bde9aa8a", "0mwvsn2fy-bde9aa8b", 1)
	}
	began := step{started("local_agent", call+`,"is_backgrounded":false`), agentrun.HiddenCall{ID: "toolu_1", Name: "Agent", Title: "Run the check"}}
	over := agentrun.HiddenCall{ID: "toolu_1", Over: true}
	for name, steps := range map[string][]step{
		"its end is told":               {began, {ended, over}, {ended, agentrun.HiddenCall{}}},
		"its end is told twice":         {began, {updated(`{"status":"completed","end_time":1795591156942}`), over}, {ended, agentrun.HiddenCall{}}},
		"it failed":                     {began, {updated(`{"status":"failed","error":"no"}`), over}},
		"it was stopped":                {began, {updated(`{"status":"killed"}`), over}},
		"it goes to the background":     {began, {updated(`{"is_backgrounded":true}`), over}, {ended, agentrun.HiddenCall{}}},
		"it goes on":                    {began, {updated(`{"status":"running"}`), agentrun.HiddenCall{}}, {updated(`{"description":"Run it"}`), agentrun.HiddenCall{}}, {ended, over}},
		"nothing of the background":     {{started("local_agent", call), began.want}, {ended, over}},
		"a subagent in the background":  {{started("local_agent", call+`,"is_backgrounded":true`), agentrun.HiddenCall{}}, {ended, agentrun.HiddenCall{}}},
		"the subagent of a subagent":    {{started("local_agent", call+`,"is_backgrounded":false,"parent_task_id":"a1"`), agentrun.HiddenCall{}}, {ended, agentrun.HiddenCall{}}},
		"a subagent at a greater depth": {{started("local_agent", call+`,"is_backgrounded":false,"spawn_depth":2`), agentrun.HiddenCall{}}, {ended, agentrun.HiddenCall{}}},
		"a subagent while a workflow runs": {
			{list(`{"task_id":"w1","task_type":"local_workflow","description":"Look"}`), agentrun.HiddenCall{}},
			{began.message, agentrun.HiddenCall{}}, {ended, agentrun.HiddenCall{}}, {list(""), agentrun.HiddenCall{}},
			{again(began.message), began.want}, {again(ended), over},
		},
		"an earlier run of it ends late": {began, {updated(`{"status":"completed"}`), over}, {again(began.message), began.want}, {ended, agentrun.HiddenCall{}}, {again(ended), over}},
		"a command":                      {{started("local_bash", call+`,"is_backgrounded":false`), agentrun.HiddenCall{}}, {ended, agentrun.HiddenCall{}}},
		"a subagent without a tool call": {{started("local_agent", `,"is_backgrounded":false`), agentrun.HiddenCall{}}, {ended, agentrun.HiddenCall{}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, _ := prepare(t)
			for _, step := range steps {
				if got := raw(claude, step.message); !reflect.DeepEqual(got, agentrun.Signal{Call: step.want}) {
					t.Fatalf("%s says %+v, want the call %+v and nothing else", step.message, got, step.want)
				}
			}
		})
	}
}

func TestEndingOfATurn(t *testing.T) {
	t.Parallel()
	const (
		retry529  = `{"type":"system","subtype":"api_retry","attempt":10,"max_retries":10,"error_status":529,"error":"overloaded"}`
		retry401  = `{"type":"system","subtype":"api_retry","attempt":10,"max_retries":10,"error_status":401,"error":"authentication_failed"}`
		failed    = `{"type":"result","subtype":"success","is_error":true,"total_cost_usd":0,"terminal_reason":"api_error","origin":{"kind":"human"}}`
		failed529 = `{"type":"result","subtype":"success","is_error":true,"api_error_status":529,"total_cost_usd":0,"terminal_reason":"api_error","origin":{"kind":"human"}}`
		failed401 = `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"total_cost_usd":0,"terminal_reason":"api_error","origin":{"kind":"human"}}`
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
		"a provider refusal retried within a completed turn": {
			messages: []string{retry529, succeeded}, response: acp.PromptResponse{StopReason: acp.StopReasonEndTurn},
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted, CostUSD: 0.5},
		},
		"a cancelled turn": {
			messages: []string{succeeded}, response: acp.PromptResponse{StopReason: acp.StopReasonCancelled},
			want: journal.Ending{Reason: launcherwire.EndReasonStopped, CostUSD: 0.5},
		},
		"an overloaded model": {
			messages: []string{retry529, failed529},
			failure:  &acp.RequestError{Code: -32603, Message: "Internal error: API Error: 529 Overloaded.", Data: json.RawMessage(`{"errorKind":"server_error"}`)},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "529", Message: "API Error: 529 Overloaded.", Retryable: &yes,
			}},
		},
		"a refused login": {
			messages: []string{retry401, failed401},
			failure:  &acp.RequestError{Code: -32000, Message: "Authentication required"},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "401", Message: "Authentication required",
			}},
		},
		"a retried 529 that ends in a refused login": {
			messages: []string{retry529, failed},
			failure:  &acp.RequestError{Code: -32000, Message: "Authentication required"},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "-32000", Message: "Authentication required",
			}},
		},
		"an overloaded model whose result names no status": {
			messages: []string{retry529, failed},
			failure:  &acp.RequestError{Code: -32603, Message: "Internal error: API Error: 529 Overloaded.", Data: json.RawMessage(`{"errorKind":"server_error"}`)},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "server_error", Message: "API Error: 529 Overloaded.",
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
		"a full conversation": {
			messages: []string{`{"type":"result","subtype":"success","is_error":true,"api_error_status":400,"total_cost_usd":0,"terminal_reason":"prompt_too_long"}`},
			failure:  &acp.RequestError{Code: -32603, Message: "Internal error: Prompt is too long"},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "context_overflow", Message: "Prompt is too long", Retryable: &no,
			}},
		},
		"a full conversation that Claude Code sends to no model": {
			messages: []string{`{"type":"result","subtype":"success","is_error":true,"result":"Prompt is too long","total_cost_usd":0,"terminal_reason":"blocking_limit"}`},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "context_overflow", Message: "Prompt is too long", Retryable: &no,
			}},
		},
		"a conversation that is full again after each compaction": {
			messages: []string{`{"type":"result","subtype":"success","is_error":true,"result":"Autocompact is thrashing","total_cost_usd":0,"terminal_reason":"rapid_refill_breaker"}`},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
				Code: "context_overflow", Message: "Autocompact is thrashing", Retryable: &no,
			}},
		},
		"a model that refuses": {
			messages: []string{`{"type":"result","subtype":"success","is_error":true,"stop_reason":"refusal","result":"This request was refused.","total_cost_usd":0.5}`},
			response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, CostUSD: 0.5, Error: journal.TurnError{
				Code: "model_refused", Message: "This request was refused.", Retryable: &no,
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

// The rows are those of Claude Code 2.1.355, without what the launcher does not read.
func TestConversationShowsAPromptUnderItsID(t *testing.T) {
	t.Parallel()
	const (
		prompt = `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"text","text":"Code word WF41CB485. Say HERON only."},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]},"uuid":"0eb10362-6839-4491-a4af-ee04804b3801","timestamp":"2026-12-31T09:15:32.422Z","origin":{"kind":"human"},"promptSource":"sdk"}`
		queued = `{"isSidechain":false,"attachment":{"type":"queued_command","prompt":[{"type":"text","text":"Look here."},{"type":"text","text":"[Image could not be processed: Unable to resize image — the file is incomplete, damaged or 0 pixels wide or high. If it is still being written, read it again later. If not, get a new copy.]"}],"source_uuid":"6e10167d-7900-4903-ba45-b28cc9fd8fc7","delivery_id":"306a7250-c860-468f-8c31-48b5a39913c8","commandMode":"prompt","origin":{"kind":"human"}},"type":"attachment","uuid":"33fec0ef-e494-4f94-b2db-66ce0b2a6754","timestamp":"2026-12-31T09:15:36.866Z"}`
		result = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"Read: MANGO","tool_use_id":"toolu_01"}]},"uuid":"c639248a-631d-4f02-86d1-184c2225f883","timestamp":"2026-12-27T07:16:33.302Z"}`
		joined = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"text","text":"Say also TEAL.\n"},{"type":"text","text":"Say also TEAL."}]},"uuid":"7553f632-499a-4075-8899-3270941d8efa","mergedSendUuids":["ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0a7"],"timestamp":"2026-12-31T09:17:08.159Z","origin":{"kind":"human"},"promptSource":"sdk"}`
		during = `{"isSidechain":false,"attachment":{"type":"queued_command","prompt":"Reply with DELTA.","source_uuid":"ec8041b5-bac5-46f3-8fb9-6570a9c5eeb7","commandMode":"prompt","origin":{"kind":"plugin","name":"claude-envoy","asUser":true}},"type":"attachment","uuid":"47211d9e-2d47-47d4-9885-b751bba73f22","timestamp":"2026-12-27T07:21:04.279Z"}`
		filed  = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"text","text":"Read [@c.pdf](file:///work/c.pdf)"},{"type":"text","text":"[@c.pdf](file:///work/c.pdf)"},{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERg=="}},{"type":"text","text":"Yes."}]},"uuid":"7553f632-499a-4075-8899-3270941d8efb","mergedSendUuids":["ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0a8"],"timestamp":"2026-12-31T09:15:41.000Z","origin":{"kind":"human"}}`
		tagged = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"text","text":"Look."},{"type":"text","text":" <system-reminder>x</system-reminder>\n"},{"type":"text","text":"Yes."}]},"uuid":"7553f632-499a-4075-8899-3270941d8efc","mergedSendUuids":["ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0a9"],"timestamp":"2026-12-31T09:15:42.000Z","origin":{"kind":"human"}}`
		blank  = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"text","text":"Look."},{"type":"text","text":"\u00a0\n"},{"type":"text","text":"Yes."}]},"uuid":"7553f632-499a-4075-8899-3270941d8efd","mergedSendUuids":["ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0aa"],"timestamp":"2026-12-31T09:15:43.000Z","origin":{"kind":"human"}}`
		alone  = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"text","text":"Look."},{"type":"text","text":"<system-reminder>x</system-reminder>"}]},"uuid":"7553f632-499a-4075-8899-3270941d8efe","timestamp":"2026-12-31T09:15:44.000Z","origin":{"kind":"human"}}`
		own    = `{"isSidechain":false,"type":"user","message":{"role":"user","content":"<command-name>/compact</command-name>"},"uuid":"ee17b2aa-4b80-4378-9d04-6c14f6a82a06","timestamp":"2026-12-31T09:17:22.534Z","rowSource":"local"}`
	)
	const (
		answer    = `{"isSidechain":false,"type":"assistant","message":{"role":"assistant","model":"claude-opus-4-8","content":[{"type":"text","text":"HERON"}]},"uuid":"5e1c2a90-3a63-4b63-8a5b-6e0c2f2c1d11","timestamp":"2026-12-31T09:15:40.000Z"}`
		failed    = `{"isSidechain":false,"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 529"}]},"uuid":"5e1c2a90-3a63-4b63-8a5b-6e0c2f2c1d12","timestamp":"2026-12-31T09:15:41.000Z"}`
		loaded    = `{"isSidechain":false,"type":"assistant","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]},"uuid":"5e1c2a90-3a63-4b63-8a5b-6e0c2f2c1d13","timestamp":"2026-12-31T10:13:01.605Z"}`
		subagent  = `{"isSidechain":true,"type":"assistant","message":{"role":"assistant","model":"claude-opus-4-8","content":[{"type":"text","text":"TEAL"}]},"uuid":"5e1c2a90-3a63-4b63-8a5b-6e0c2f2c1d14","timestamp":"2026-12-31T10:13:02.000Z"}`
		cancelled = `{"isSidechain":false,"type":"user","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]},"rowSource":"harness","uuid":"e91709b5-cf31-4e60-8fc3-695ba2785a01","timestamp":"2026-12-31T10:12:01.952Z","interruptedByCancel":true}`
	)
	none := agentrun.Shown{}
	claude, settings := prepare(t)
	want := func(when string, want agentrun.Shown, sent ...string) {
		t.Helper()
		if got, err := claude.Shows(conversation, sent); !reflect.DeepEqual(got, want) || err != nil {
			t.Errorf("%s: %+v, %v, want %+v", when, got, err, want)
		}
	}
	want("a conversation without a file", none, "0eb10362-6839-4491-a4af-ee04804b3801")
	keep(t, settings, prompt, "", queued, result, during, own, answer)
	const first, last = "ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0a7", "7553f632-499a-4075-8899-3270941d8efa"
	want("a prompt that did not come yet", none, first)
	want("a prompt", agentrun.Shown{ID: "0eb10362-6839-4491-a4af-ee04804b3801", Message: "0eb10362-6839-4491-a4af-ee04804b3801", Blocks: 2, After: []string{}, Read: true},
		"0eb10362-6839-4491-a4af-ee04804b3801", "e2b4a9a1-1d1c-4a52-9a53-1ff0c6a0d1c7")
	want("a prompt that went into a turn, with a picture that it cannot use", agentrun.Shown{ID: "6e10167d-7900-4903-ba45-b28cc9fd8fc7", Message: "6e10167d-7900-4903-ba45-b28cc9fd8fc7", Blocks: 2, After: []string{}, Read: true},
		"6e10167d-7900-4903-ba45-b28cc9fd8fc7")
	want("the row of that prompt", none, "33fec0ef-e494-4f94-b2db-66ce0b2a6754")
	want("the result of a tool", none, "c639248a-631d-4f02-86d1-184c2225f883")
	want("a prompt of the plugin", none, "ec8041b5-bac5-46f3-8fb9-6570a9c5eeb7")
	want("a command of the program", none, "ee17b2aa-4b80-4378-9d04-6c14f6a82a06")
	want("no ID", none)
	keep(t, settings, joined, failed, loaded, subagent)
	want("the first of two with one text in one row", agentrun.Shown{ID: first, Message: last, Blocks: 2, After: []string{last}}, first)
	want("the last of them, with no answer of the model after it", agentrun.Shown{ID: last, Message: last, Blocks: 2, After: []string{}}, last)
	keep(t, settings, filed)
	want("one with a document, which a load of the conversation leaves out",
		agentrun.Shown{ID: "ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0a8", Message: "7553f632-499a-4075-8899-3270941d8efb", Blocks: 3, After: []string{"7553f632-499a-4075-8899-3270941d8efb"}},
		"ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0a8")
	keep(t, settings, tagged, blank, alone)
	for what, ids := range map[string][2]string{
		"one beside a text that is only a tag": {"ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0a9", "7553f632-499a-4075-8899-3270941d8efc"},
		"one beside a blank text":              {"ec0b7e2e-54f8-4f0b-a4f1-6f9f3fd1f0aa", "7553f632-499a-4075-8899-3270941d8efd"},
	} {
		want(what+", so nobody can tell whose block is whose", agentrun.Shown{ID: ids[0], Message: ids[1], After: ids[1:]}, ids[0])
	}
	want("one with such a text, alone in its row", agentrun.Shown{ID: "7553f632-499a-4075-8899-3270941d8efe", Message: "7553f632-499a-4075-8899-3270941d8efe", Blocks: 2, After: []string{}},
		"7553f632-499a-4075-8899-3270941d8efe")
	keep(t, settings, cancelled)
	want("one after which a person stopped the request", agentrun.Shown{ID: last, Message: last, Blocks: 2, After: []string{}}, last)
}

func TestOnlyAnAnswerToARequestAfterItReadsAMessage(t *testing.T) {
	t.Parallel()
	const message = `{"type":"attachment","uuid":"d3a7c1f0-0000-4000-8000-000000000001","attachment":{"type":"queued_command","prompt":"Use main.","source_uuid":"b87bdde4-0c8a-4d45-bf5c-fef89b10a88b","origin":{"kind":"human"}}}`
	answer := func(id, more string) string {
		return `{"type":"assistant","message":{"id":"` + id + `","role":"assistant","content":[]}` + more + `}`
	}
	for name, tc := range map[string]struct {
		rows []string
		want bool
	}{
		"nothing after it":                        {[]string{answer("msg_1", ""), message}, false},
		"an answer after it":                      {[]string{answer("msg_1", ""), message, answer("msg_2", "")}, true},
		"the rest of an answer from before it":    {[]string{answer("msg_1", ""), message, answer("msg_1", "")}, false},
		"that rest, and then an answer":           {[]string{answer("msg_1", ""), message, answer("msg_1", ""), answer("msg_2", "")}, true},
		"the row of a failed request":             {[]string{message, answer("msg_2", `,"isApiErrorMessage":true`)}, false},
		"a row that Claude Code wrote by itself":  {[]string{message, strings.Replace(answer("msg_2", ""), `"role"`, `"model":"<synthetic>","role"`, 1)}, false},
		"an answer to a subagent":                 {[]string{message, answer("msg_2", `,"isSidechain":true`)}, false},
		"a person stopped the request":            {[]string{message, `{"type":"user","uuid":"d3a7c1f0-0000-4000-8000-000000000002","interruptedByCancel":true,"message":{"role":"user","content":"[Request interrupted by user]"}}`}, false},
		"another message with an answer, then it": {[]string{strings.ReplaceAll(message, "b87bdde4", "c87bdde4"), answer("msg_1", ""), message}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, settings := prepare(t)
			keep(t, settings, tc.rows...)
			const id = "b87bdde4-0c8a-4d45-bf5c-fef89b10a88b"
			shown, err := claude.Shows(conversation, []string{id})
			if shown.ID != id || shown.Read != tc.want || err != nil {
				t.Errorf("shown as %+v (%v), want it read: %t", shown, err, tc.want)
			}
		})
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
	const unusable = `{"type":"attachment","attachment":{"type":"queued_command","prompt":[{"type":"text","text":"Look here."},{"type":"text","text":"[Image could not be processed: Unable to resize image — the file is incomplete, damaged or 0 pixels wide or high. If it is still being written, read it again later. If not, get a new copy.]"}],"source_uuid":"s4","commandMode":"prompt","origin":{"kind":"human"}},"uuid":"r6","timestamp":"2026-12-27T07:19:00.000Z"}`
	joined := row("j1", `[{"type":"text","text":"One."},{"type":"text","text":"More of it.\n"},{"type":"text","text":"Two."}]`)
	for name, tc := range map[string]struct {
		later  []string
		sought agentrun.Sought
		want   agentrun.Place
	}{
		"the newest of two with one text": {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}}, want: agentrun.Place{Row: "r2", Later: 3}},
		"a message that went into a turn": {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Stop it.")}}, want: agentrun.Place{Row: "r3", Later: 2}},
		"the ID of a row":                 {sought: agentrun.Sought{ID: "r1"}, want: agentrun.Place{Row: "r1", Later: 4}},
		"a picture":                       {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Look."), acp.ImageBlock("QUJD", "image/png")}}, want: agentrun.Place{Row: "r4", Later: 1}},
		"a picture that it made smaller":  {sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Look."), acp.ImageBlock("QUJE", "image/png")}}, want: agentrun.Place{Row: "r4", Later: 1}},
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
		"a picture that it cannot use":        {later: []string{unusable}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Look here."), acp.ImageBlock("QUJD", "image/png")}}, want: agentrun.Place{Row: "r6"}},
		"a text in the place of its text":     {later: []string{unusable}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Look here."), acp.TextBlock("And here.")}}},
		"a text like that of a lost picture":  {later: []string{row("r6", `[{"type":"text","text":"[Image could not be processed: why?"}]`)}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("[Image could not be processed: why?")}}, want: agentrun.Place{Row: "r6"}},
		"the first message of a row":          {later: []string{joined}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("One."), acp.TextBlock("More of it.")}}, want: agentrun.Place{Row: "j1"}},
		"the last message of a row":           {later: []string{joined}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Two.")}}, want: agentrun.Place{Row: "j1"}},
		"a message with one line break less":  {later: []string{row("r6", `[{"type":"text","text":"Stop it.\n"}]`)}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Stop it.")}}, want: agentrun.Place{Row: "r3", Later: 3}},
		"parts of two messages of a row":      {later: []string{joined}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("One."), acp.TextBlock("Two.")}}},
		"the same message after a compaction": {later: []string{compact, row("r6", `[{"type":"text","text":"Do it."}]`)}, sought: agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}}, want: agentrun.Place{Row: "r6"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, settings := prepare(t)
			keep(t, settings, append(slices.Clone(rows), tc.later...)...)
			place, err := claude.Place(conversation, tc.sought)
			if place != tc.want || err != nil {
				t.Fatalf("got the place %+v (%v), want %+v", place, err, tc.want)
			}
		})
	}
}

func TestBlocksThatTheAdapterPassesOn(t *testing.T) {
	t.Parallel()
	pdf, page, zip := "application/pdf", "text/html", "application/zip"
	claude, _ := prepare(t)
	for name, tc := range map[string]struct {
		block acp.ContentBlock
		want  bool
		size  int
	}{
		"a text":          {acp.TextBlock("a"), true, 1},
		"a link":          {acp.ResourceLinkBlock("a", "file:///a"), true, 1},
		"a picture":       {acp.ImageBlock("AA==", "image/png"), true, 1},
		"an empty one":    {acp.ImageBlock("", "image/png"), true, 0},
		"a drawing":       {acp.ImageBlock("AA==", "image/svg+xml"), false, 0},
		"a sound":         {acp.AudioBlock("AA==", "audio/wav"), false, 0},
		"a file of text":  {acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///a", Text: "a"}}), true, 2},
		"a document":      {acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA==", MimeType: &pdf}}), true, 1},
		"a page":          {acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA==", MimeType: &page}}), true, 2},
		"an archive":      {acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA==", MimeType: &zip}}), false, 0},
		"an unknown file": {acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA=="}}), false, 0},
	} {
		if got := claude.Takes(tc.block); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
		if got := claude.Size([]acp.ContentBlock{acp.TextBlock("before"), tc.block}); tc.want && got != 1+tc.size {
			t.Errorf("%s after a text: %d blocks, want %d", name, got, 1+tc.size)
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

func TestTheUpdatesOfASubagentAreNested(t *testing.T) {
	t.Parallel()
	const child = "ac41f0feab8be2990"
	for name, tc := range map[string]struct {
		session, kind, update string
		nested                bool
	}{
		"with the mark":                     {conversation, "tool_call", `{"sessionUpdate":"tool_call","_meta":{"claudeCode":{"parentToolUseId":"toolu_1"}}}`, true},
		"on its own session":                {child, "agent_message_chunk", `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"CHILD"}}`, true},
		"the use of its own session":        {child, "usage_update", `{"sessionUpdate":"usage_update","_meta":{"_claude/model":"claude-of-the-child"}}`, true},
		"a tool call of the agent":          {conversation, "tool_call", `{"sessionUpdate":"tool_call","_meta":{"claudeCode":{"toolName":"Bash"}}}`, false},
		"a text of the agent":               {conversation, "agent_message_chunk", `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"MAIN"}}`, false},
		"the end of the subagent":           {conversation, "subagent_update", `{"sessionUpdate":"subagent_update","sessionId":"` + child + `","state":{"state":"idle","stopReason":"end_turn"}}`, false},
		"the start of a compaction":         {conversation, "compaction_update", `{"sessionUpdate":"compaction_update","compactionId":"c-1","status":"in_progress"}`, false},
		"the end of a compaction":           {conversation, "compaction_update", `{"sessionUpdate":"compaction_update","compactionId":"c-1","status":"completed"}`, false},
		"a message of the agent's own user": {conversation, "user_message_chunk", `{"sessionUpdate":"user_message_chunk","messageId":"u1"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, _ := prepare(t)
			update := func(session, kind, text string) acpclient.Update {
				return acpclient.Update{SessionID: acp.SessionId(session), Kind: kind, Raw: json.RawMessage(`{"sessionId":"` + session + `","update":` + text + `}`)}
			}
			claude.Update(update(conversation, "usage_update", `{"sessionUpdate":"usage_update","_meta":{"_claude/model":"claude-of-the-agent"}}`))
			claude.Update(update(conversation, "subagent_update", `{"sessionUpdate":"subagent_update","sessionId":"`+child+`","state":{"state":"running"}}`))
			u := update(tc.session, tc.kind, tc.update)
			if nested, says := claude.Nested(u), claude.Update(u); nested != tc.nested || !reflect.DeepEqual(says, agentrun.Signal{}) {
				t.Errorf("nested %t, and the update says %+v; want %t, and nothing of the turn", nested, says, tc.nested)
			}
			if model := claude.Ending(acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil).Model; model != "claude-of-the-agent" {
				t.Errorf("the turn has the model %q, want the agent's own", model)
			}
		})
	}
}

func TestACopyHasNoToolAndRunsNoHook(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		route claudelaunch.ModelRouteSettings
		want  string
	}{
		"the role's own route":    {want: `{"disableAllHooks":true}`},
		"the route holds the key": {claudelaunch.ModelRouteSettings{Inline: `{"env":{"A":"0"}}`}, `{"disableAllHooks":true,"env":{"A":"0"}}`},
		"a command gives the key": {claudelaunch.ModelRouteSettings{File: "/tmp/a7/route.json", QuietFile: "/tmp/a7/quiet.json"}, `"/tmp/a7/quiet.json"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, settings := prepare(t)
			claude.UseModelRoute(tc.route, settings.Environment)
			agent := &agentruntest.Agent{
				ConfigDir: settings.ConfigDir,
				Settings:  map[string]string{"mode": "default", "model": settings.Model},
				Copies:    func(*agentruntest.Copy) {},
			}
			session, err := claude.Open(t.Context(), agentruntest.Connect(t, agent), "")
			if err != nil {
				t.Fatal(err)
			}
			var changed acp.SessionNotification
			if err := json.Unmarshal([]byte(`{"sessionId":"`+string(session.ID())+`","update":{"sessionUpdate":"config_option_update","configOptions":[
				{"id":"model","name":"Model","type":"select","currentValue":"haiku","options":[]}]}}`), &changed); err != nil {
				t.Fatal(err)
			}
			claude.Update(acpclient.Update{SessionID: session.ID(), Kind: "config_option_update", Typed: &changed})
			copied, _, err := claude.Fork(t.Context(), session)
			if err != nil || copied.ID() == session.ID() {
				t.Fatalf("got the copy %v (%v)", copied, err)
			}
			requests := agent.Requests()
			asked := requests[len(requests)-1]
			const want = `{"_meta":{"claudeCode":{"options":{"model":"haiku","permissionPrompts":"none","settings":%s,"strictMcpConfig":true,"tools":[]}},` +
				`"systemPrompt":{"append":"You are the implementer."}},"cwd":"%s","sessionId":"%s"}`
			var got any
			if err := json.Unmarshal(asked.Params, &got); err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf(want, tc.want, settings.Directory, session.ID()); asked.Method != acp.AgentMethodSessionFork || asJSON(t, got) != want {
				t.Fatalf("the program got %s\n%s\nwant\n%s", asked.Method, asJSON(t, got), want)
			}
		})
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
				shown        agentrun.Shown
				place        agentrun.Place
				shows, found error
			}
			done := make(chan answer, 1)
			go func() {
				var got answer
				got.shown, got.shows = claude.Shows(conversation, []string{"r1"})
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
				if got.shown.ID != "r1" || got.shows != nil || got.place.Row != "r1" || got.found != nil {
					t.Errorf("with %s: shown %+v (%v), place %+v (%v), want the prompt r1", at, got.shown, got.shows, got.place, got.found)
				}
				return
			}
			if got.shown.ID != "" || got.place != (agentrun.Place{}) {
				t.Errorf("with %s: shown %+v, place %+v, want nothing of the file there", at, got.shown, got.place)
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
		if shown, err := claude.Shows(id, []string{"r1"}); shown.ID != "" || err == nil || err.Error() != want {
			t.Errorf("Shows of the ID %q = %+v, %v, want no prompt and the error %q", id, shown, err, want)
		}
		if place, err := claude.Place(id, agentrun.Sought{ID: "r1"}); place != (agentrun.Place{}) || err == nil || err.Error() != want {
			t.Errorf("Place of the ID %q = %+v, %v, want no place and the error %q", id, place, err, want)
		}
	}
	if shown, err := claude.Shows(conversation, []string{"r1"}); shown.ID != "r1" || err != nil {
		t.Errorf("Shows of the conversation's own ID = %+v, %v, want the prompt", shown, err)
	}
}

func TestCallSaysWhatTheAdapterTellsOfATool(t *testing.T) {
	t.Parallel()
	const tool = `"_meta":{"claudeCode":{"toolName":"%s"}}`
	for name, tc := range map[string]struct {
		update string
		want   agentrun.ToolCall
	}{
		"the start of a command": {`{"sessionUpdate":"tool_call","toolCallId":"toolu_1","rawInput":{},"status":"pending","title":"Terminal","kind":"execute",` + fmt.Sprintf(tool, "Bash") + `}`, agentrun.ToolCall{Name: "Bash"}},
		"its input":              {`{"sessionUpdate":"tool_call_update","toolCallId":"toolu_1","rawInput":{"command":"make","timeout":600000},` + fmt.Sprintf(tool, "Bash") + `}`, agentrun.ToolCall{Name: "Bash", Deadline: 10 * time.Minute}},
		"a limit without end":    {`{"sessionUpdate":"tool_call_update","toolCallId":"toolu_1","rawInput":{"command":"make","timeout":1e300},` + fmt.Sprintf(tool, "Bash") + `}`, agentrun.ToolCall{Name: "Bash", Deadline: 24 * time.Hour}},
		"a negative limit":       {`{"sessionUpdate":"tool_call_update","toolCallId":"toolu_1","rawInput":{"command":"make","timeout":-5},` + fmt.Sprintf(tool, "Bash") + `}`, agentrun.ToolCall{Name: "Bash"}},
		"a subagent":             {`{"sessionUpdate":"tool_call","toolCallId":"toolu_1","rawInput":{},` + fmt.Sprintf(tool, "Agent") + `}`, agentrun.ToolCall{Name: "Agent", Waits: true}},
		"a wait for a job":       {`{"sessionUpdate":"tool_call_update","toolCallId":"toolu_1","rawInput":{"task_id":"b1","block":true,"timeout":30000},` + fmt.Sprintf(tool, "TaskOutput") + `}`, agentrun.ToolCall{Name: "TaskOutput", Waits: true, Deadline: 30 * time.Second}},
		"a tool of a server":     {`{"sessionUpdate":"tool_call_update","toolCallId":"toolu_1","rawInput":{"timeout":5},` + fmt.Sprintf(tool, "mcp__db__query") + `}`, agentrun.ToolCall{Name: "mcp__db__query"}},
		"another form of input":  {`{"sessionUpdate":"tool_call_update","toolCallId":"toolu_1","rawInput":{"timeout":"soon"},` + fmt.Sprintf(tool, "Bash") + `}`, agentrun.ToolCall{Name: "Bash"}},
		"an answer":              {`{"sessionUpdate":"tool_call_update","toolCallId":"toolu_1","status":"completed"}`, agentrun.ToolCall{}},
	} {
		claude, _ := prepare(t)
		if got := claude.Call(acpclient.Update{Raw: json.RawMessage(`{"sessionId":"c-1","update":` + tc.update + `}`)}); got != tc.want {
			t.Errorf("%s says %+v, want %+v", name, got, tc.want)
		}
	}
}
