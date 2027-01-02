// Package fromfile is the agent program that a file of the deployment names: any program that speaks ACP. The package
// uses what the protocol itself gives and knows nothing of the program beyond the file. The program keeps its own
// conversations, and says what it can do when it connects. Legion gives each conversation an ID of its own.
package fromfile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Settings are what a start of the program needs. Command starts it. File is what its file says. Environment is the
// environment of the role. Directory is the directory that the agent works in, and Socket the path of the agent's
// socket. RoleText is the file with the role's text. Model is empty for the program's own choice. ToolServers are the
// tool servers that the agent gets.
type Settings struct {
	Command     []string
	File        *shimwire.LauncherProgramFile
	Environment []string
	Directory   string
	Socket      string
	RoleText    string
	Model       string
	ToolServers []acp.McpServer
}

// Program is the program for one run.
type Program struct {
	settings    Settings
	environment []string
	skills      string
	ids         *ids
	takes       atomic.Pointer[acp.PromptCapabilities]
}

// Prepare puts the variables of the role into what the file says, and gives the program for one run.
func Prepare(settings Settings) (*Program, error) {
	file := settings.File
	if file == nil {
		return nil, errors.New("the order carries nothing of the program's file")
	}
	environment := slices.Clone(settings.Environment)
	for _, name := range slices.Sorted(maps.Keys(file.Environment)) {
		value, err := expand(file.Environment[name], settings.Environment)
		if err != nil {
			return nil, fmt.Errorf("the variable %s of the program's file: %w", name, err)
		}
		environment = append(environment, name+"="+value)
	}
	skills, err := expand(file.Skills, environment)
	if err != nil {
		return nil, fmt.Errorf("the skills of the program's file: %w", err)
	}
	if !filepath.IsAbs(skills) {
		return nil, fmt.Errorf("the skills of the program's file are in %q, which is no absolute path", skills)
	}
	state := shimwire.EnvValue(settings.Environment, "XDG_STATE_HOME")
	if state == "" {
		return nil, errors.New("the role has no XDG_STATE_HOME, where the IDs of its conversations are kept")
	}
	ids, err := readIDs(filepath.Join(state, conversationsDir))
	if err != nil {
		return nil, err
	}
	return &Program{
		settings:    settings,
		environment: append(environment, file.RoleText+"="+settings.RoleText, launcherwire.SocketVariable+"="+settings.Socket),
		skills:      skills,
		ids:         ids,
	}, nil
}

func expand(value string, environment []string) (string, error) {
	var missing []string
	expanded := os.Expand(value, func(name string) string {
		if name == "$" {
			return name
		}
		if !slices.ContainsFunc(environment, func(entry string) bool { return strings.HasPrefix(entry, name+"=") }) {
			missing = append(missing, name)
		}
		return shimwire.EnvValue(environment, name)
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("%q names variables that the role does not have: %s", value, strings.Join(missing, ", "))
	}
	return expanded, nil
}

// Skills names the directory of the file. The installer puts one directory with a SKILL.md there for each skill, as it
// does for Codex.
func (p *Program) Skills() (host, directory string) { return "codex", p.skills }

// Command starts the program with the variables of its file.
func (p *Program) Command() agentrun.Command {
	return agentrun.Command{Argv: p.settings.Command, Environment: p.environment, Directory: p.settings.Directory}
}

// Capabilities are none: the runner gives the program no files and no terminal.
func (p *Program) Capabilities() acp.ClientCapabilities { return acp.ClientCapabilities{} }

// Open opens the conversation and chooses the model. A program that cannot load a conversation is refused before it
// has one, because its agent would lose its work with the first new start.
func (p *Program) Open(ctx context.Context, conn *acpclient.Conn, id string) (*acpclient.Session, error) {
	can := conn.Agent().AgentCapabilities
	if !can.LoadSession {
		return nil, errors.New("the program does not offer session/load, which its file says it has")
	}
	p.takes.Store(&can.PromptCapabilities)
	session, err := p.open(ctx, conn, id)
	if err != nil {
		return nil, err
	}
	return session, p.choose(ctx, session)
}

func (p *Program) open(ctx context.Context, conn *acpclient.Conn, id string) (*acpclient.Session, error) {
	servers := append([]acp.McpServer{}, p.settings.ToolServers...)
	if id == "" {
		return conn.New(ctx, acp.NewSessionRequest{Cwd: p.settings.Directory, McpServers: servers})
	}
	if _, known := p.ids.program(id); !known {
		return nil, fmt.Errorf("%w: the volume of the role keeps no conversation %s", agentrun.ErrConversationGone, id)
	}
	session, err := conn.Load(ctx, acp.SessionId(id), acpclient.ReopenRequest{Cwd: p.settings.Directory, McpServers: servers})
	if errors.Is(err, acpclient.ErrNoSession) {
		return nil, fmt.Errorf("%w: %w", agentrun.ErrConversationGone, errors.Join(err, p.ids.forget(id)))
	}
	return session, err
}

func (p *Program) choose(ctx context.Context, session *acpclient.Session) error {
	if p.settings.Model == "" {
		return nil
	}
	for _, option := range session.ConfigOptions() {
		chosen := option.Select
		if chosen == nil || chosen.Category == nil || *chosen.Category != acp.SessionConfigOptionCategoryModel {
			continue
		}
		if string(chosen.CurrentValue) == p.settings.Model {
			return nil
		}
		if err := session.SetOption(ctx, chosen.Id, p.settings.Model); err != nil {
			return fmt.Errorf("choose the model %s: %w", p.settings.Model, err)
		}
		return nil
	}
	return fmt.Errorf("the program offers no choice of a model, and the role names %s", p.settings.Model)
}

// Ask asks for the list of the conversations, where the program offers one.
func (p *Program) Ask(ctx context.Context, conn *acpclient.Conn, _ *acpclient.Session) error {
	if conn.Agent().AgentCapabilities.SessionCapabilities.List == nil {
		return nil
	}
	_, err := conn.ListSessions(ctx, acp.ListSessionsRequest{Cwd: &p.settings.Directory})
	return err
}

// Withholds names /plan, the usual name of the command that turns a plan mode on.
func (p *Program) Withholds() map[string]string {
	return map[string]string{"plan": legionacp.ReasonPlanMode}
}

// PlanSetting names the setting that ACP programs use for their mode.
func (p *Program) PlanSetting() acp.SessionConfigId { return "mode" }

// Takes says what the program said when it connected. Each ACP program takes a text and a link.
func (p *Program) Takes(block acp.ContentBlock) bool {
	can := p.takes.Load()
	switch {
	case block.Text != nil, block.ResourceLink != nil:
		return true
	case can == nil:
		return false
	case block.Image != nil:
		return can.Image
	case block.Audio != nil:
		return can.Audio
	default:
		return block.Resource != nil && can.EmbeddedContext
	}
}

// Asks is false: no message of ACP says when a program asks its model.
func (p *Program) Asks() bool { return false }

// Keeps is false: no message goes into a turn that runs.
func (p *Program) Keeps() bool { return false }

// Joins is false: a program sends an earlier message again with nothing of Legion's in it.
func (p *Program) Joins() bool { return false }

// Busy is false: ACP tells of no background job.
func (p *Program) Busy() bool { return false }

// Background gives none: ACP tells of no background job.
func (p *Program) Background() []agentrun.Job { return nil }

// Update has nothing to say: each turn is a prompt and its answer.
func (p *Program) Update(acpclient.Update) agentrun.Signal { return agentrun.Signal{} }

// Extension has nothing to say of a message that is not part of ACP.
func (p *Program) Extension(string, json.RawMessage) agentrun.Signal { return agentrun.Signal{} }

// Nested is false: each update is one of the conversation.
func (p *Program) Nested(acpclient.Update) bool { return false }

// Call says nothing beyond what the update itself has.
func (p *Program) Call(acpclient.Update) agentrun.ToolCall { return agentrun.ToolCall{} }

// Unmarked says that no conversation of the program shows the runner's ID of a message.
func (p *Program) Unmarked() {}

// Shows finds nothing, as Unmarked says.
func (p *Program) Shows(string, []string) (agentrun.Shown, error) { return agentrun.Shown{}, nil }

// Size counts the blocks of the message.
func (p *Program) Size(blocks []acp.ContentBlock) int { return len(blocks) }

// Place finds nothing: only the program can read its conversation.
func (p *Program) Place(string, agentrun.Sought) (agentrun.Place, error) {
	return agentrun.Place{}, nil
}

// Ending reads how a turn ended.
func (p *Program) Ending(response acp.PromptResponse, failure error) journal.Ending {
	switch {
	case failure != nil:
		return journal.Ending{Reason: launcherwire.EndReasonFailed, Error: turnError(failure)}
	case response.StopReason == acp.StopReasonCancelled:
		return journal.Ending{Reason: launcherwire.EndReasonStopped}
	case response.StopReason == acp.StopReasonRefusal:
		return journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{
			Code: journal.CodeModelRefused, Message: "the program refused to go on", Retryable: new(false),
		}}
	default:
		return journal.Ending{Reason: launcherwire.EndReasonCompleted}
	}
}

func turnError(failure error) journal.TurnError {
	refused, answered := errors.AsType[*acp.RequestError](failure)
	if !answered {
		return journal.TurnError{Message: failure.Error()}
	}
	read := journal.TurnError{Code: strconv.Itoa(refused.Code), Message: refused.Message}
	if len(refused.Data) > 0 {
		read.Message += ": " + string(refused.Data)
	}
	return read
}
