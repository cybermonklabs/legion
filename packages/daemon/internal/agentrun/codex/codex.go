// Package codex is the file of the agent program Codex: how it starts behind its ACP adapter
// (@agentclientprotocol/codex-acp), and what the messages of the two mean. Codex starts no turn itself
// over ACP version 1, so each turn is a prompt and its answer.
package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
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
// ConversationFile is the file of Conversation in another home of Codex. Prepare copies it when Home holds
// no file of the conversation.
type Settings struct {
	Adapter          []string
	Codex            string
	Environment      []string
	Directory        string
	Home             string
	Socket           string
	RoleText         string
	Model            string
	Effort           string
	Gateway          Gateway
	ToolServers      []acp.McpServer
	Conversation     string
	ConversationFile string
}

// Gateway is a server of the Responses API at URL. Codex reads its key from TokenFile, or gets it from the
// shell command in CommandFile, and does so again while it runs.
type Gateway struct{ URL, TokenFile, CommandFile string }

// Codex is Codex behind its adapter, for one run. The runner calls its Update, Nested, Background and Ending
// one at a time.
type Codex struct {
	settings Settings
	roleText string
	jobs     jobs
}

// Prepare reads the role's text, makes the home and gives the program for one run.
func Prepare(settings Settings) (*Codex, error) {
	file, err := rolefile.OpenFile(settings.RoleText, unix.O_RDONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("open the text of the role: %w", err)
	}
	defer func() { _ = file.Close() }()
	text, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read the text of the role: %w", err)
	}
	if err := rolefile.MakeDirectories(settings.Home, 0o700); err != nil {
		return nil, fmt.Errorf("make the home of Codex: %w", err)
	}
	if err := bringConversation(settings); err != nil {
		return nil, fmt.Errorf("bring the conversation %s from %s: %w", settings.Conversation, settings.ConversationFile, err)
	}
	c := &Codex{settings: settings, roleText: string(text)}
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
	Model     string              `json:"model,omitempty"`
	Effort    string              `json:"model_reasoning_effort,omitempty"`
	Provider  string              `json:"model_provider,omitempty"`
	Providers map[string]provider `json:"model_providers,omitempty"`
	Approval  string              `json:"approval_policy"`
	Sandbox   string              `json:"sandbox_mode"`
	Updates   bool                `json:"check_for_update_on_startup"`
	Features  features            `json:"features"`
	Tools     tools               `json:"tools"`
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

// Command starts the adapter, which starts Codex. Codex uses each tool without a question, and the model
// has no tool that asks a person. Codex runs the second version of its subagents with each model: with the
// first one, it gives the model only the first result of a subagent (jobs). The adapter keeps no log of its
// own, which would hold the environment of each tool server.
func (c *Codex) Command() agentrun.Command {
	chosen := config{Model: c.settings.Model, Effort: c.settings.Effort, Approval: "never", Sandbox: "danger-full-access",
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

// Open opens the conversation, with the role's text after Codex's own instructions.
func (c *Codex) Open(ctx context.Context, conn *acpclient.Conn, id string) (*acpclient.Session, error) {
	servers := c.toolServers()
	role := &acp.SystemPrompt{Mode: acp.SystemPromptModeAppend, Content: []acp.ContentBlock{acp.TextBlock(c.roleText)}}
	if id == "" {
		return conn.New(ctx, acp.NewSessionRequest{Cwd: c.settings.Directory, McpServers: servers, SystemPrompt: role})
	}
	session, err := conn.Load(ctx, acp.SessionId(id), acpclient.ReopenRequest{Cwd: c.settings.Directory, McpServers: servers, SystemPrompt: role})
	if errors.Is(err, acpclient.ErrNoSession) {
		return nil, fmt.Errorf("%w: %w", agentrun.ErrConversationGone, err)
	}
	return session, err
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

// Withholds names /plan, which turns Codex's plan mode on.
func (c *Codex) Withholds() map[string]string {
	return map[string]string{"plan": legionacp.ReasonPlanMode}
}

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

// Extension has nothing to say: codex-acp sends no notification of its own that starts or ends a turn.
func (c *Codex) Extension(string, json.RawMessage) agentrun.Signal { return agentrun.Signal{} }

// Nested says whether the update is one of a subagent's own session.
func (c *Codex) Nested(update acpclient.Update) bool { return nested(update) }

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
