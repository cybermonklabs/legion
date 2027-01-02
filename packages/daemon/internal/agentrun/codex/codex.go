// Package codex is the file of the agent program Codex: how it starts behind its ACP adapter
// (@agentclientprotocol/codex-acp), and what the messages of the two mean. Codex starts no turn itself
// over ACP version 1, so each turn is a prompt and its answer.
//
// The code relies on what Codex 0.171.0 did behind codex-acp 2.18.0:
//
// The row token_usage_record says that the model answered a request, which had each message before that row. At the end
// of a turn, Codex writes the messages that wait and asks the model nothing more. The request for the summary of a
// compaction writes the same row, and the row of the compaction comes some milliseconds later. The command /compact takes
// no instructions: Codex does not read them.
//
// When a command ends in the background, Codex tells the model with its next request only that it can collect the
// output. Codex 0.180.0 also names the commands that run on and those that ended, 16 at the most. Codex writes the end
// of a command into the conversation before it says that the command ended. It gives the code -1 to a command that it
// ended itself.
//
// codex-acp shows a command that searches, reads or lists files without a terminal, and its end has the output in the
// place of the exit code. When a turn starts, codex-acp forgets the terminal of each command, and then says only a
// status at its end.
//
// The result of a subagent is a row whose author is the path of the subagent, which the first row of its own file
// gives. Codex writes it before a request of the turn that runs, or of a later one. An idle agent gets it after the
// first tool call of its next turn, and some models make one up before that. The tool wait_agent gives no result
// itself, and some models let it wait for an hour. A person's stop also ends each subagent, and Codex does not tell the
// model.
//
// When Codex dies, codex-acp lives on and starts it again with the next request. It then says unknown of each subagent
// and failed of each command that the turn started and that still ran, and ends that turn with an error of its own. It
// says nothing of the commands that earlier turns left.
package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// Settings are what a start of Codex needs. Each path is absolute, as the program sees it.
//
// Adapter is the command of the ACP adapter, and Codex the binary of Codex. Environment is the
// environment of the role, to which the package adds its own variables. Directory is the directory that
// the agent works in. Home is Codex's own directory, with its conversations. Socket is the path of the
// agent's socket.
//
// RoleText is the file with the role's text. Model is the model and Effort how much it thinks, and each
// is empty for Codex's own choice. Gateway is where Codex reaches the model, and is empty for the provider
// that Codex or its config.toml names. ToolServers are the tool servers that the agent gets beside those
// of config.toml. Codex gives such a server only the environment that the request names, so the package
// adds the role's.
//
// Hooks are hooks as Codex's own settings have them. Codex runs a hook only when it is trusted, so a start that
// cannot have Hooks trusted fails.
type Settings struct {
	Adapter     []string
	Codex       string
	Environment []string
	Directory   string
	Home        string
	Socket      string
	RoleText    string
	Model       string
	Effort      string
	Gateway     Gateway
	ToolServers []acp.McpServer
	Hooks       map[string]any
}

// Gateway is a server of the Responses API at URL. Codex reads its key from TokenFile, or gets it from the
// shell command in CommandFile, and does so again while it runs.
type Gateway struct{ URL, TokenFile, CommandFile string }

// Codex is Codex behind its adapter, for one run. The runner calls its Update, Nested, Background and Ending
// one at a time.
type Codex struct {
	settings Settings
	jobs     jobs
	disk     rows.Disk
}

// Prepare makes the home and gives the program for one run.
func Prepare(settings Settings) (*Codex, error) {
	if err := rolefile.MakeDirectories(settings.Home, 0o700); err != nil {
		return nil, fmt.Errorf("make the home of Codex: %w", err)
	}
	c := &Codex{settings: settings, disk: rows.Disk{Sync: rows.Sync}}
	c.jobs.knows, c.jobs.heard = c.knows, c.heard
	return c, nil
}

// Skills names Codex's own directory of skills.
func (c *Codex) Skills() (host, directory string) {
	return "codex", filepath.Join(c.settings.Home, "skills")
}

// Capabilities ask codex-acp for the sessions of subagents, so that the end of a subagent that works
// on after its turn comes.
func (c *Codex) Capabilities() acp.ClientCapabilities {
	return acp.ClientCapabilities{Subagents: &acp.SubagentCapabilities{}}
}

type config struct {
	RoleText  string              `json:"model_instructions_file"`
	Model     string              `json:"model,omitempty"`
	Effort    string              `json:"model_reasoning_effort,omitempty"`
	Provider  string              `json:"model_provider,omitempty"`
	Providers map[string]provider `json:"model_providers,omitempty"`
	Approval  string              `json:"approval_policy"`
	Sandbox   string              `json:"sandbox_mode"`
	Profiles  bool                `json:"allow_login_shell"`
	Updates   bool                `json:"check_for_update_on_startup"`
	Features  features            `json:"features"`
	Tools     tools               `json:"tools"`
	Hooks     map[string]any      `json:"hooks,omitempty"`
}

type provider struct {
	Name     string       `json:"name"`
	URL      string       `json:"base_url"`
	Protocol string       `json:"wire_api"`
	Login    bool         `json:"requires_openai_auth"`
	Token    tokenCommand `json:"auth"`
}

type tokenCommand struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Refresh int      `json:"refresh_interval_ms"`
	Timeout int      `json:"timeout_ms,omitempty"`
}

const keyCommandTimeout = 30_000

func (g Gateway) token() tokenCommand {
	if g.CommandFile != "" {
		return tokenCommand{Command: "/bin/sh", Args: []string{g.CommandFile}, Refresh: 300_000, Timeout: keyCommandTimeout}
	}
	return tokenCommand{Command: "/bin/cat", Args: []string{g.TokenFile}, Refresh: 300_000}
}

type features struct {
	CodeMode  bool      `json:"code_mode"`
	Subagents subagents `json:"multi_agent_v2"`
}

type subagents struct {
	Enabled      bool `json:"enabled"`
	OnlyWithout  bool `json:"non_code_mode_only"`
	WaitForAgent bool `json:"wait_agent_enabled"`
}

type tools struct {
	Questions enabled `json:"experimental_request_user_input"`
}

type enabled struct {
	Enabled bool `json:"enabled"`
}

// Command starts the adapter, which starts Codex. Codex takes the role's text in place of its own instructions,
// because it reads that setting at each start. A text that is added to its instructions counts only for a
// conversation that begins with it, so after an upgrade the conversation would keep the earlier text. Codex uses
// each tool without a question, and the model has no tool that asks a person. Codex runs no command in a login
// shell: Debian's /etc/profile sets PATH again, and the shell then finds none of the role's own commands. Codex runs
// the second version of its subagents with each model: with the first one, it gives the model only the first result
// of a subagent (jobs). The adapter keeps no log of its own, which would hold the environment of each tool server.
func (c *Codex) Command() agentrun.Command {
	chosen := config{RoleText: c.settings.RoleText, Model: c.settings.Model, Effort: c.settings.Effort, Approval: "never", Sandbox: "danger-full-access", Hooks: c.settings.Hooks,
		Features: features{CodeMode: true, Subagents: subagents{Enabled: true, WaitForAgent: true}}}
	if gateway := c.settings.Gateway; gateway != (Gateway{}) {
		chosen.Provider = "legion"
		chosen.Providers = map[string]provider{chosen.Provider: {Name: "Legion Responses gateway", URL: gateway.URL, Protocol: "responses",
			Token: gateway.token()}}
	}
	settings, err := json.Marshal(chosen)
	if err != nil {
		panic(err)
	}
	return agentrun.Command{
		Argv: c.settings.Adapter,
		Environment: append(c.environment(),
			"CODEX_PATH="+c.settings.Codex,
			"CODEX_CONFIG="+string(settings),
			"CODEX_ACP_PROMPT_SUGGESTIONS=false",
			"NO_BROWSER=1",
			"APP_SERVER_LOGS=",
		),
		Directory: c.settings.Directory,
	}
}

func (c *Codex) environment() []string {
	return append(slices.Clone(c.settings.Environment), "CODEX_HOME="+c.settings.Home, launcherwire.SocketVariable+"="+c.settings.Socket)
}

func (c *Codex) toolServers() []acp.McpServer {
	servers := make([]acp.McpServer, 0, len(c.settings.ToolServers))
	for _, server := range c.settings.ToolServers {
		if server.Stdio == nil {
			servers = append(servers, server)
			continue
		}
		values := make(map[string]string)
		for _, pair := range c.environment() {
			name, value, _ := strings.Cut(pair, "=")
			values[name] = value
		}
		for _, given := range server.Stdio.Env {
			values[given.Name] = given.Value
		}
		stdio := *server.Stdio
		stdio.Env = make([]acp.EnvVariable, 0, len(values))
		for _, name := range slices.Sorted(maps.Keys(values)) {
			stdio.Env = append(stdio.Env, acp.EnvVariable{Name: name, Value: values[name]})
		}
		servers = append(servers, acp.McpServer{Stdio: &stdio})
	}
	return servers
}

// Open opens the conversation.
func (c *Codex) Open(ctx context.Context, conn *acpclient.Conn, id string) (*acpclient.Session, error) {
	if err := c.trustHooks(ctx, conn); err != nil {
		return nil, fmt.Errorf("have Codex trust the hooks of this start: %w", err)
	}
	servers := c.toolServers()
	if id == "" {
		return conn.New(ctx, acp.NewSessionRequest{Cwd: c.settings.Directory, McpServers: servers})
	}
	session, err := conn.Load(ctx, acp.SessionId(id), acpclient.ReopenRequest{Cwd: c.settings.Directory, McpServers: servers})
	if errors.Is(err, acpclient.ErrNoSession) {
		return nil, fmt.Errorf("%w: %w", agentrun.ErrConversationGone, err)
	}
	return session, err
}

const (
	listHooks  = "_codex/hooks/list"
	trustHooks = "_codex/hooks/trust"
	ownHooks   = "sessionFlags"
)

type hook struct {
	Key    string `json:"key"`
	Hash   string `json:"currentHash"`
	Source string `json:"source,omitempty"`
}

func (c *Codex) trustHooks(ctx context.Context, conn *acpclient.Conn) error {
	if c.settings.Hooks == nil {
		return nil
	}
	listed, err := conn.Call(ctx, listHooks, map[string]any{"cwd": c.settings.Directory})
	if err != nil {
		return err
	}
	var known struct {
		Hooks  []hook            `json:"hooks"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(listed, &known); err != nil {
		return fmt.Errorf("read its list of hooks: %w", err)
	}
	var own []hook
	for _, each := range known.Hooks {
		if each.Source == ownHooks {
			own = append(own, hook{Key: each.Key, Hash: each.Hash})
		}
	}
	if len(own) == 0 {
		return fmt.Errorf("its list of hooks has none of them, and the errors %s", known.Errors)
	}
	answer, err := conn.Call(ctx, trustHooks, map[string]any{"cwd": c.settings.Directory, "hooks": own})
	if err != nil {
		return err
	}
	var trusted struct {
		Trusted bool `json:"trusted"`
	}
	if err := json.Unmarshal(answer, &trusted); err != nil || !trusted.Trusted {
		return fmt.Errorf("it answered %s (%v)", answer, err)
	}
	return nil
}

// Ask asks for the list of the conversations, which the adapter reads from Codex. After several crashes
// the adapter does not start Codex again, and says so.
func (c *Codex) Ask(ctx context.Context, conn *acpclient.Conn, _ *acpclient.Session) error {
	_, err := conn.ListSessions(ctx, acp.ListSessionsRequest{Cwd: &c.settings.Directory})
	if isGone(err) {
		return fmt.Errorf("%w: %w", agentrun.ErrNoFurtherTurn, err)
	}
	return err
}

const (
	modeOption   = "mode"
	modeReadOnly = "read-only"
)

func (c *Codex) Forks(offered *acp.SessionForkCapabilities) bool { return offered != nil }

// Fork gives a copy in Codex's mode for reading alone. A command in it cannot write, and each command
// that asks for more rights, and each call of a tool server of Codex's own settings, asks the client
// first. The runner answers no. The adapter only logs a first setting that failed, so Fork reads the
// mode in the answer.
func (c *Codex) Fork(ctx context.Context, session *acpclient.Session) (*acpclient.Session, acp.UnstableForkSessionResponse, error) {
	copied, answer, err := session.Fork(ctx, acp.UnstableForkSessionRequest{
		Cwd: c.settings.Directory, McpServers: []acp.McpServer{},
		ConfigOptions: []acp.InitialSessionConfigOption{{ValueId: &acp.InitialSessionConfigOptionValueId{ConfigId: modeOption, Value: modeReadOnly}}},
	})
	if err != nil {
		return copied, answer, err
	}
	for _, option := range answer.ConfigOptions {
		if option.Select != nil && option.Select.Id == modeOption && option.Select.CurrentValue == modeReadOnly {
			return copied, answer, nil
		}
	}
	return nil, answer, errors.Join(errors.New("Codex gave a copy that can do more than read"), copied.Delete(ctx))
}

// Withholds names /plan, which turns Codex's plan mode on.
func (c *Codex) Withholds() map[string]string {
	return map[string]string{"plan": legionacp.ReasonPlanMode}
}

// Asks is false: Codex does not say when it asks the model, so each of its turns counts as asking it.
func (c *Codex) Asks() bool { return false }

// PlanSetting names Codex's setting for how it works together with a person.
func (c *Codex) PlanSetting() acp.SessionConfigId { return "collaboration_mode" }

// Takes leaves out a sound, which the adapter drops without a word, and a file that is neither a text nor
// a picture, which the adapter would write into the message in base64.
func (c *Codex) Takes(block acp.ContentBlock) bool {
	switch {
	case block.Text != nil, block.ResourceLink != nil, block.Image != nil:
		return true
	case block.Resource == nil:
		return false
	case block.Resource.Resource.TextResourceContents != nil:
		return true
	default:
		file := block.Resource.Resource.BlobResourceContents
		return file != nil && file.MimeType != nil && strings.HasPrefix(*file.MimeType, "image/")
	}
}

// Update gives the result of a background job that the model does not get from Codex, and says that Codex died.
// No turn begins or ends with an update.
func (c *Codex) Update(update acpclient.Update) agentrun.Signal {
	ended := c.jobs.read(update)
	signal := agentrun.Signal{Ended: append(c.jobs.ended, ended...), Died: c.jobs.died, Lost: c.jobs.lost}
	c.jobs.ended, c.jobs.died, c.jobs.lost = nil, false, nil
	return signal
}

// Background gives the commands and subagents that run. After the death of Codex, it gives those that nobody
// was told of yet, also the ones that had ended, so its length is no count of the jobs that run.
func (c *Codex) Background() []agentrun.Job { return c.jobs.background() }

// Keeps is false: Codex forgets what a stop left unread.
func (c *Codex) Keeps() bool { return false }

// Joins is false: Codex keeps each block of a request, and sends a message again under the ID of its item.
func (c *Codex) Joins() bool { return false }

// Busy is false: Background gives each job of Codex that runs.
func (c *Codex) Busy() bool { return false }

// Extension has nothing to say: codex-acp sends no notification of its own that starts or ends a turn.
func (c *Codex) Extension(string, json.RawMessage) agentrun.Signal { return agentrun.Signal{} }

// Nested says whether the update is one of a subagent's own session.
func (c *Codex) Nested(update acpclient.Update) bool { return nested(update) }

// Call gives the tool of a call, and for a tool server's tool the name of the server too. Codex gives the
// model an answer to each command after 30 seconds at the most, also while the command runs on, so no command
// holds a turn up. A call that names other threads of Codex waits for a subagent. codex-acp shows no time limit
// of a call.
func (c *Codex) Call(update acpclient.Update) agentrun.ToolCall {
	var params struct {
		Update struct {
			Name  string `json:"name"`
			Title string `json:"title"`
			Input struct {
				Server  string          `json:"server"`
				Tool    string          `json:"tool"`
				Threads json.RawMessage `json:"receiverThreadIds"`
				Thread  string          `json:"agentThreadId"`
			} `json:"rawInput"`
			Meta struct {
				Terminal json.RawMessage `json:"terminal_info"`
			} `json:"_meta"`
		} `json:"update"`
	}
	_ = json.Unmarshal(update.Raw, &params)
	read := params.Update
	waits := len(read.Input.Threads) > 0 || read.Input.Thread != ""
	name := read.Name
	switch {
	case name != "":
	case read.Input.Server != "":
		name = read.Input.Server + "." + read.Input.Tool
	case waits:
		name = "subagent"
	}
	return agentrun.ToolCall{Name: name, Waits: waits, Beside: read.Name == "exec_command" || read.Meta.Terminal != nil}
}

const codexUnavailable = 1001

type turnFailure struct {
	Message     string          `json:"message"`
	Kind        json.RawMessage `json:"codexErrorInfo"`
	Restartable *bool           `json:"restartable"`
}

func isGone(failure error) bool {
	refused, answered := errors.AsType[*acp.RequestError](failure)
	if !answered {
		return false
	}
	restartable := readFailure(refused).Restartable
	return restartable != nil && !*restartable
}

func readFailure(refused *acp.RequestError) turnFailure {
	var data turnFailure
	_ = json.Unmarshal(refused.Data, &data)
	return data
}

// Ending reads how a turn ended. When Codex itself died, the adapter starts it again with the next prompt,
// so a new try can help. After several crashes, or when Codex died before the conversation had a message,
// only a new run helps, and the turn is interrupted.
func (c *Codex) Ending(response acp.PromptResponse, failure error) journal.Ending {
	ending := journal.Ending{Model: model(response)}
	if refused, answered := errors.AsType[*acp.RequestError](failure); answered && refused.Code == codexUnavailable {
		c.jobs.die()
	}
	switch {
	case isGone(failure):
		ending.Reason = launcherwire.EndReasonInterrupted
	case failure != nil:
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, turnError(failure)
	case response.StopReason == acp.StopReasonCancelled:
		ending.Reason = launcherwire.EndReasonStopped
	default:
		ending.Reason = launcherwire.EndReasonCompleted
	}
	return ending
}

func model(response acp.PromptResponse) string {
	var quota struct {
		Models []struct {
			Name string `json:"model"`
		} `json:"model_usage"`
	}
	if response.Meta.Get("quota", &quota) != nil || len(quota.Models) == 0 {
		return ""
	}
	return quota.Models[0].Name
}

func turnError(failure error) journal.TurnError {
	refused, answered := errors.AsType[*acp.RequestError](failure)
	if !answered {
		return journal.TurnError{Message: failure.Error()}
	}
	data := readFailure(refused)
	read := journal.TurnError{Code: strconv.Itoa(refused.Code), Message: cmp.Or(data.Message, refused.Message), Retryable: data.Restartable}
	kind, status := errorKind(data.Kind)
	read.Code = cmp.Or(kind, read.Code)
	switch {
	case status != 0:
		read.Code, read.Retryable = strconv.Itoa(status), journal.Retryable(status)
	case slices.Contains([]string{"serverOverloaded", "internalServerError"}, kind):
		read.Retryable = new(true)
	case kind == "contextWindowExceeded":
		read.Code, read.Retryable = journal.CodeContextOverflow, new(false)
	case slices.Contains([]string{"cyberPolicy", "misalignmentPolicyViolation"}, kind):
		read.Code, read.Retryable = journal.CodeModelRefused, new(false)
	case kind == "badRequest":
		read.Retryable = new(false)
	}
	return read
}

func errorKind(raw json.RawMessage) (kind string, status int) {
	if json.Unmarshal(raw, &kind) == nil {
		return kind, 0
	}
	var detailed map[string]struct {
		Status int `json:"httpStatusCode"`
	}
	if json.Unmarshal(raw, &detailed) == nil {
		for kind, detail := range detailed {
			return kind, detail.Status
		}
	}
	return "", 0
}
