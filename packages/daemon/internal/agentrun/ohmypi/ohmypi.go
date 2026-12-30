// Package ohmypi is the file of the agent program Oh My Pi: how it starts, and what its messages and its
// conversation mean. It speaks ACP itself. It starts no turn itself over ACP version 1, so each turn is a
// prompt and its answer.
package ohmypi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
)

const unknownSession = "ACP session not found"

// Settings are what a start of Oh My Pi needs. Each path is absolute, as the program sees it.
//
// Program is the command that speaks ACP, such as omp with its argument acp. Environment is the environment
// of the role, which also says where Oh My Pi keeps its settings and conversations. Directory is the
// directory that the agent works in. Socket is the path of the agent's socket.
//
// RoleText is the file with the role's text. Model is the model, or empty for the one of Oh My Pi's own
// settings. ToolServers are the tool servers that the agent gets beside those of its own settings.
type Settings struct {
	Program     []string
	Environment []string
	Directory   string
	Socket      string
	RoleText    string
	Model       string
	ToolServers []acp.McpServer
}

// OhMyPi is Oh My Pi, for one run.
type OhMyPi struct {
	settings Settings
	profile  string
	sessions string

	mu   sync.Mutex
	id   string
	read int64
}

// Prepare finds Oh My Pi's directories and gives the program for one run.
func Prepare(settings Settings) (*OhMyPi, error) {
	env := make(map[string]string, len(settings.Environment))
	for _, entry := range settings.Environment {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	profile, _, err := ompdirs.ProfileRoot(env, settings.Directory)
	if err != nil {
		return nil, err
	}
	sessions, err := ompdirs.SessionsDir(env, settings.Directory)
	if err != nil {
		return nil, err
	}
	return &OhMyPi{settings: settings, profile: profile, sessions: sessions}, nil
}

// Skills names Oh My Pi's own directory of skills.
func (o *OhMyPi) Skills() (host, directory string) {
	return "omp", filepath.Join(o.profile, "agent", "skills")
}

// Command starts Oh My Pi, which uses each tool without a question. The model has no tool that asks a
// person, because the launcher does not say that it can show a form.
func (o *OhMyPi) Command() agentrun.Command {
	argv := append(slices.Clone(o.settings.Program), "--approval-mode", "yolo", "--append-system-prompt", o.settings.RoleText)
	if o.settings.Model != "" {
		argv = append(argv, "--model", o.settings.Model)
	}
	return agentrun.Command{
		Argv:        argv,
		Environment: append(slices.Clone(o.settings.Environment), launcherwire.SocketVariable+"="+o.settings.Socket),
		Directory:   o.settings.Directory,
	}
}

// Open opens the conversation. What it cost before belongs to no turn of this run.
func (o *OhMyPi) Open(ctx context.Context, conn *acpclient.Conn, id string) (*acpclient.Session, error) {
	servers := o.settings.ToolServers
	if servers == nil {
		servers = []acp.McpServer{}
	}
	var session *acpclient.Session
	var err error
	if id == "" {
		session, err = conn.New(ctx, acp.NewSessionRequest{Cwd: o.settings.Directory, McpServers: servers})
	} else {
		session, err = conn.Load(ctx, acp.SessionId(id), acpclient.ReopenRequest{Cwd: o.settings.Directory, McpServers: servers})
	}
	if refused, answered := errors.AsType[*acp.RequestError](err); answered && strings.Contains(string(refused.Data), unknownSession) {
		return nil, fmt.Errorf("%w: %w", agentrun.ErrConversationGone, err)
	}
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.id = string(session.ID())
	if _, err := o.since(); err != nil {
		return nil, fmt.Errorf("read the conversation: %w", err)
	}
	return session, nil
}

// Takes leaves out a link, of which Oh My Pi gives the model only the title, and each file that is no text.
func (o *OhMyPi) Takes(block acp.ContentBlock) bool {
	return block.Text != nil || block.Image != nil || block.Resource != nil && block.Resource.Resource.TextResourceContents != nil
}

// Update has nothing to say, because no turn begins or ends with an update.
func (o *OhMyPi) Update(acpclient.Update) agentrun.Signal { return agentrun.Signal{} }

// Extension has nothing to say, for the same reason.
func (o *OhMyPi) Extension(string, json.RawMessage) agentrun.Signal { return agentrun.Signal{} }

// Nested is false: the launcher does not ask Oh My Pi for the updates of subagents.
func (o *OhMyPi) Nested(acpclient.Update) bool { return false }

// Ending reads how a turn ended. Oh My Pi answers end_turn also when the model failed. Its conversation,
// which it writes before the answer, has the error, and what the turn cost.
func (o *OhMyPi) Ending(response acp.PromptResponse, failure error) journal.Ending {
	o.mu.Lock()
	defer o.mu.Unlock()
	work, err := o.since()
	ending := journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: work.model, CostUSD: work.cost}
	switch failure = cmp.Or(failure, err); {
	case failure != nil:
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Message: failure.Error()}
	case response.StopReason == acp.StopReasonCancelled:
		ending.Reason = launcherwire.EndReasonStopped
	case work.failed:
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Message: work.message}
		if work.status != 0 {
			ending.Error.Code, ending.Error.Retryable = strconv.Itoa(work.status), journal.Retryable(work.status)
		}
	}
	return ending
}
