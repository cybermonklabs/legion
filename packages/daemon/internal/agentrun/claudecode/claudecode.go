// Package claudecode is the file of the agent program Claude Code: how it starts behind its ACP
// adapter (@agentclientprotocol/claude-agent-acp), and what the messages of the two mean.
//
// The code relies on what Claude Code 2.1.355 did: it writes rows of an assistant by itself, with the model
// "<synthetic>", when a request failed and when it loads a conversation after a death. All parts of one answer have the
// same message ID. The turn of the command /compact ends with end_turn also when nothing was compacted. After a stop,
// a turn can need more than four seconds to end. For each current model that was tried (Opus 4.8, and Haiku 5.5,
// Sonnet 5.6, Opus 5.6 and Fable 5.2) it leaves its to-do tools (TaskCreate, TaskUpdate, TaskList, TaskGet) out unless
// CLAUDE_CODE_ENABLE_TODO_TOOLS is set; CLAUDE_CODE_ENABLE_TASKS does not bring them back.
package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const (
	modeOption  = "mode"
	modelOption = "model"
	modeAllowed = "bypassPermissions"
)

const stopText = `

When a person stops your work, the conversation shows "[Request interrupted by user]" or "[Request interrupted by user for tool use]". The request before that line is over. Do not go on with it, also not when a background job ends later and you hear of it. Say what the job gave, and wait for the next message. A message after that line is a new request, also when it asks for the same again: carry it out.`

// Settings are what a start of Claude Code needs. Each path is absolute, as the program sees it.
//
// Adapter is the command of the ACP adapter, and Claude the binary of Claude Code. Environment is
// the environment of the role, to which the package adds its own variables. Directory is the
// directory that the agent works in.
//
// ConfigDir is Claude Code's own directory, which holds the conversation and the skills of the role.
// Temporary is a private directory for sockets and temporary files. Its path is short, because
// Claude Code puts sockets below it. Socket is the path of the agent's socket.
//
// RoleText is the file with the role's text. Model is the model, or empty for the one of Claude
// Code's own settings. Plugins are the directories of the role's plugins, and ToolServers the only
// tool servers that the agent gets.
type Settings struct {
	Adapter     []string
	Claude      string
	Environment []string
	Directory   string
	ConfigDir   string
	Temporary   string
	Socket      string
	RoleText    string
	Model       string
	Plugins     []string
	ToolServers []acp.McpServer
}

// Claude is Claude Code behind its adapter, for one run.
type Claude struct {
	settings Settings
	roleText string
	route    claudelaunch.ModelRouteSettings

	mu       sync.Mutex
	turn     turn
	over     []turn
	spent    float64
	children map[acp.SessionId]bool
	listed   []listed
	paused   map[string]paused
	mode     string
	model    string
	jobs     []agentrun.Job
	unread   []agentrun.Job
	missed   int

	owed      bool
	worked    bool
	subagents bool

	// tasks and taskEnded are for Busy: the tasks that are not ambient in the last list, and the end of a task
	// that Claude Code told with no reason and has not taken up (until its next idle).
	tasks     int
	taskEnded bool

	reading sync.Mutex
	kept    conversation
	disk    rows.Disk
}

// Prepare reads the role's text and gives the program for one run.
func Prepare(settings Settings) (*Claude, error) {
	file, err := rolefile.OpenFile(settings.RoleText, unix.O_RDONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("open the text of the role: %w", err)
	}
	defer file.Close()
	text, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read the text of the role: %w", err)
	}
	return &Claude{settings: settings, roleText: string(text), children: make(map[acp.SessionId]bool), paused: make(map[string]paused), mode: modeAllowed, model: settings.Model, disk: rows.Disk{Sync: rows.Sync}}, nil
}

// UseModelRoute gives the program the deployment's route to the model: what Claude Code reads as settings, and
// the environment with the rest of it. Both come from claudelaunch.PrepareModelRouteOfRole, which runs a command
// of the role. That command can change the files of the start, so the call comes after Prepare.
func (c *Claude) UseModelRoute(route claudelaunch.ModelRouteSettings, env []string) {
	c.route, c.settings.Environment = route, env
}

// Skills names Claude Code's own directory of skills.
func (c *Claude) Skills() (host, directory string) {
	return "claude", filepath.Join(c.settings.ConfigDir, "skills")
}

// Capabilities let the adapter answer a prompt at its own result while a subagent still runs. Without
// subagents it holds that answer back until Claude Code has worked on the subagent's end. Each update of a
// subagent then comes on a session of its own. They also ask for the output of a command while it runs.
// They do not name JetBrains AIR, for which the adapter sends its updates in another form and leaves out the
// text of a file that Claude Code read.
func (c *Claude) Capabilities() acp.ClientCapabilities {
	return acp.ClientCapabilities{
		Subagents: &acp.SubagentCapabilities{},
		Meta:      acp.Meta{"terminal_output_delta": json.RawMessage("true")},
	}
}

// Background gives the jobs of Claude Code's own list, and each one that left it until the model has its result:
// Claude Code puts that into its next request, and can say up to three seconds later that it works. When it opens
// the conversation again, it writes itself which jobs did not end, but it starts no turn for that.
func (c *Claude) Background() []agentrun.Job {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Concat(c.unread, c.jobs)
}

// Busy says that a background task of Claude Code runs, as its last list of them since this start of the program
// says (background_tasks_changed), or that a task ended and Claude Code has not yet taken up its end. An ambient
// task, such as a watcher that Claude Code started by itself, does not count: Claude Code says that such a task
// is no activity.
//
// The end of a task leaves the list before Claude Code's turn for it starts, so the list alone would say for a
// moment that nothing is to do. Claude Code tells of the end first (task_notification) and then starts its turn
// for it (session_state_changed running), or, while it still runs, takes the end into that run. Either is over at
// its next idle, so the end counts until then. It does not stop at running: the runner reads that state, and opens
// the turn, only after this program has read it, and a read of the gate in between would see neither. At idle
// Claude Code has taken the end up (it goes idle only when no background work is left for the run), so nothing
// is owed from then on. An end that Claude Code tells with a reason (a task that a new start found unfinished)
// gets no turn, so it does not count.
func (c *Claude) Busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tasks > 0 || c.taskEnded
}

// Command starts the adapter, which starts Claude Code when the conversation opens.
func (c *Claude) Command() agentrun.Command {
	env := slices.DeleteFunc(slices.Clone(c.settings.Environment), func(entry string) bool {
		return strings.HasPrefix(entry, claudebridge.InboxVariable+"=")
	})
	env = append(env, claudelaunch.Environment(c.settings.ConfigDir)...)
	return agentrun.Command{
		Argv: c.settings.Adapter,
		Environment: append(env,
			"CLAUDE_CODE_EXECUTABLE="+c.settings.Claude,
			"CLAUDE_CODE_ENABLE_TODO_TOOLS=1",
			"CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH=65536",
			"CLAUDE_CODE_THINKING_DISPLAY=summarized",
			"CLAUDE_CODE_TMPDIR="+c.settings.Temporary,
			launcherwire.SocketVariable+"="+c.settings.Socket,
		),
		Directory: c.settings.Directory,
	}
}

// Open opens the conversation, and lets Claude Code use each tool without a question.
func (c *Claude) Open(ctx context.Context, conn *acpclient.Conn, id string) (*acpclient.Session, error) {
	c.mu.Lock()
	c.tasks, c.taskEnded, c.listed = 0, false, nil
	clear(c.paused)
	c.mu.Unlock()
	meta, err := acp.NewMeta(c.meta())
	if err != nil {
		return nil, err
	}
	servers := c.settings.ToolServers
	if servers == nil {
		servers = []acp.McpServer{}
	}
	var session *acpclient.Session
	if id == "" {
		session, err = conn.New(ctx, acp.NewSessionRequest{Cwd: c.settings.Directory, McpServers: servers, Meta: meta})
	} else {
		session, err = conn.Load(ctx, acp.SessionId(id), acpclient.ReopenRequest{Cwd: c.settings.Directory, McpServers: servers, Meta: c.meta()})
	}
	if errors.Is(err, acpclient.ErrNoSession) {
		return nil, fmt.Errorf("%w: %w", agentrun.ErrConversationGone, err)
	}
	if err != nil {
		return nil, err
	}
	if err := session.SetOption(ctx, modeOption, modeAllowed); err != nil {
		return nil, fmt.Errorf("let Claude Code use its tools without a question: %w", err)
	}
	if id != "" {
		spent, err := c.cost(id)
		if err != nil {
			return nil, fmt.Errorf("read what the conversation has cost: %w", err)
		}
		c.mu.Lock()
		c.spent = max(c.spent, spent)
		c.mu.Unlock()
	}
	return session, nil
}

func (c *Claude) meta() map[string]any {
	plugins := make([]map[string]any, len(c.settings.Plugins))
	for i, plugin := range c.settings.Plugins {
		plugins[i] = map[string]any{"type": "local", "path": plugin}
	}
	options := map[string]any{
		"plugins":           plugins,
		"strictMcpConfig":   true,
		"permissionPrompts": "none",
		"disallowedTools":   []string{"AskUserQuestion", "EnterPlanMode", "ExitPlanMode"},
	}
	if c.settings.Model != "" {
		options["model"] = c.settings.Model
	}
	switch {
	case c.route.File != "":
		options["settings"] = c.route.File
	case c.route.Inline != "":
		options["settings"] = json.RawMessage(c.route.Inline)
	}
	return map[string]any{
		"systemPrompt": map[string]any{"append": c.roleText + stopText, "snapshot": false},
		"claudeCode": map[string]any{
			"options": options,
			"emitRawSDKMessages": []map[string]any{
				{"type": "command_lifecycle"},
				{"type": "result"},
				{"type": "system", "subtype": "session_state_changed"},
				{"type": "system", "subtype": "background_tasks_changed"},
				{"type": "system", "subtype": "task_notification"},
				{"type": "system", "subtype": "api_retry"},
				{"type": "system", "subtype": "status"},
			},
		},
	}
}

func (c *Claude) Forks(offered *acp.SessionForkCapabilities) bool { return offered != nil }

// Fork gives a copy without any tool, on the same model route. Claude Code runs the hooks of its settings also in
// such a copy, so they are off too.
func (c *Claude) Fork(ctx context.Context, session *acpclient.Session) (*acpclient.Session, acp.UnstableForkSessionResponse, error) {
	c.mu.Lock()
	model := c.model
	c.mu.Unlock()
	quiet, err := claudelaunch.WithoutHooks(c.route.Inline)
	if err != nil {
		return nil, acp.UnstableForkSessionResponse{}, err
	}
	options := map[string]any{
		"tools":             []string{},
		"strictMcpConfig":   true,
		"permissionPrompts": "none",
		"settings":          quiet,
	}
	if c.route.QuietFile != "" {
		options["settings"] = c.route.QuietFile
	}
	if model != "" {
		options["model"] = model
	}
	meta, err := acp.NewMeta(map[string]any{
		"systemPrompt": map[string]any{"append": c.roleText},
		"claudeCode":   map[string]any{"options": options},
	})
	if err != nil {
		return nil, acp.UnstableForkSessionResponse{}, err
	}
	return session.Fork(ctx, acp.UnstableForkSessionRequest{Cwd: c.settings.Directory, McpServers: []acp.McpServer{}, Meta: meta})
}

// Ask sets the permission mode that Claude Code has already.
func (c *Claude) Ask(ctx context.Context, _ *acpclient.Conn, session *acpclient.Session) error {
	c.mu.Lock()
	mode := c.mode
	c.mu.Unlock()
	err := session.SetOption(ctx, modeOption, mode)
	if isGone(err) {
		return fmt.Errorf("%w: %w", agentrun.ErrNoFurtherTurn, err)
	}
	return err
}

// Withholds names nothing: Claude Code has no command that turns its plan mode on.
func (c *Claude) Withholds() map[string]string { return nil }

// Asks is true: Claude Code says when it requests from the model, retries a request and compacts.
func (c *Claude) Asks() bool { return true }

// Keeps is false: Claude Code forgets what a stop left unread.
func (c *Claude) Keeps() bool { return false }

// Joins is false: Claude Code keeps each block of a request, and sends a message again under the ID of its row.
func (c *Claude) Joins() bool { return false }

// PlanSetting names the permission mode, which has the plan mode as one of its values.
func (c *Claude) PlanSetting() acp.SessionConfigId { return modeOption }

// Takes follows the adapter, which drops a sound, and each picture and file of a kind that the
// model's API does not know, without a word.
func (c *Claude) Takes(block acp.ContentBlock) bool {
	switch {
	case block.Text != nil, block.ResourceLink != nil:
		return true
	case block.Image != nil:
		return isPicture(block.Image.MimeType)
	case block.Resource != nil && block.Resource.Resource.TextResourceContents != nil:
		return true
	case block.Resource != nil && block.Resource.Resource.BlobResourceContents != nil:
		kind := block.Resource.Resource.BlobResourceContents.MimeType
		return kind != nil && (isPicture(*kind) || isDocument(*kind))
	default:
		return false
	}
}

func isPicture(kind string) bool {
	return slices.Contains([]string{"image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp"}, plain(kind))
}

func isDocument(kind string) bool {
	kind = plain(kind)
	return strings.HasPrefix(kind, "text/") || strings.HasSuffix(kind, "+json") || strings.HasSuffix(kind, "+xml") ||
		slices.Contains([]string{
			"application/pdf", "application/json", "application/xml", "application/javascript", "application/typescript",
			"application/x-yaml", "application/yaml", "application/toml", "application/x-sh", "application/sql", "application/graphql",
		}, kind)
}

func isPDF(file *acp.ContentBlockResource) bool {
	return file.Resource.BlobResourceContents != nil && file.Resource.BlobResourceContents.MimeType != nil &&
		plain(*file.Resource.BlobResourceContents.MimeType) == "application/pdf"
}

func plain(kind string) string {
	kind, _, _ = strings.Cut(kind, ";")
	return strings.ToLower(strings.TrimSpace(kind))
}
