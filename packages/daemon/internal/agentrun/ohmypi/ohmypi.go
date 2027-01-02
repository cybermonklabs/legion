// Package ohmypi is the file of the agent program Oh My Pi: how it starts, and what its messages and its
// conversation mean. It speaks ACP itself. The launcher asks it for the turns that its agent starts itself, such as
// one for the end of a background job, and Oh My Pi tells their start and end, and the agent's background jobs, in
// messages of its own (OhMyPi.Capabilities).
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
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

const unknownSession = "ACP session not found"

var errUnwritten = errors.New("Oh My Pi did not say that it has written the turn")

// Settings are what a start of Oh My Pi needs. Each path is absolute, as the program sees it.
//
// Program is the command that speaks ACP, such as omp with its argument acp. Environment is the environment
// of the role, which also says where Oh My Pi keeps its settings and conversations. Directory is the
// directory that the agent works in. Socket is the path of the agent's socket.
//
// RoleText is the file with the role's text. Model is the model, or empty for the one of Oh My Pi's own
// settings. ToolServers are the tool servers that the agent gets beside those of its own settings.
//
// Oh My Pi keeps its conversation in the sessions database, because the launcher does not see the files in the
// home of a role. Sessions is the URL by which the launcher itself reaches that database, where the launcher
// serves the role's way to it. Without it, the launcher reads the URL from the file that the environment
// names for Oh My Pi.
type Settings struct {
	Program     []string
	Environment []string
	Directory   string
	Socket      string
	RoleText    string
	Model       string
	ToolServers []acp.McpServer
	Sessions    string
}

// OhMyPi is Oh My Pi, for one run. The launcher reaches the sessions database by databaseURL, or by the URL in
// databaseFile when that is empty.
type OhMyPi struct {
	settings     Settings
	agentDir     string
	databaseURL  string
	databaseFile string

	mu        sync.Mutex
	conn      *acpclient.Conn
	id        string
	read      map[string]bool
	paid      map[string]bool // the model calls whose cost the launcher has counted, by call
	unwritten bool
	missed    time.Time // when the last turn ended, if its rows could not be read then
	compacted bool
	jobs      []job // the agent's background jobs, as Oh My Pi's last list (_omp/jobs) names them
}

// What Oh My Pi tells a client that takes the turns of its agent (Capabilities): the start and the end of each turn
// that its agent starts itself, and the agent's background jobs after each change.
const (
	jobsMethod      = "_omp/jobs"
	turnStartMethod = "_omp/turn/start"
	turnEndMethod   = "_omp/turn/end"
)

// job is one background job of the agent, as _omp/jobs names it.
type job struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

// Prepare finds Oh My Pi's directories and gives the program for one run.
func Prepare(settings Settings) (*OhMyPi, error) {
	env := make(map[string]string, len(settings.Environment))
	for _, entry := range settings.Environment {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	agentDir, err := ompdirs.AgentDir(env, settings.Directory)
	if err != nil {
		return nil, err
	}
	file := env[ompsessions.DSNFileVariable]
	switch {
	case env[ompsessions.StorageVariable] != ompsessions.SQLStorage:
		return nil, fmt.Errorf("the launcher reads a conversation of Oh My Pi only in the sessions database, and this start does not have %s=%s", ompsessions.StorageVariable, ompsessions.SQLStorage)
	case settings.Sessions == "" && file == "":
		return nil, fmt.Errorf("%s=%s, and %s names no file", ompsessions.StorageVariable, ompsessions.SQLStorage, ompsessions.DSNFileVariable)
	}
	return &OhMyPi{settings: settings, agentDir: agentDir, databaseURL: settings.Sessions, databaseFile: file, read: map[string]bool{}, paid: map[string]bool{}}, nil
}

// Skills names Oh My Pi's own directory of skills.
func (o *OhMyPi) Skills() (host, directory string) {
	return "omp", filepath.Join(o.agentDir, "skills")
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
	o.conn, o.id = conn, string(session.ID())
	if _, err := o.since(lookup); err != nil {
		return nil, fmt.Errorf("read the conversation: %w", err)
	}
	return session, nil
}

// Ask asks for the list of the conversations in the agent's directory, which Oh My Pi answers itself, also
// during a turn. The runner asks every 20 seconds. Each time, Oh My Pi first writes what it still holds of each
// open conversation, and it reads the list in the sessions database. So while the database does not answer, Oh
// My Pi does not answer either.
func (o *OhMyPi) Ask(ctx context.Context, conn *acpclient.Conn, _ *acpclient.Session) error {
	_, err := conn.ListSessions(ctx, acp.ListSessionsRequest{Cwd: &o.settings.Directory})
	return err
}

// Settle waits until Oh My Pi has written the turn that it answered. It can answer before its rows are in the
// sessions database, and the list of the conversations comes only after it has written them.
func (o *OhMyPi) Settle(ctx context.Context) error {
	o.mu.Lock()
	conn := o.conn
	o.mu.Unlock()
	err := o.Ask(ctx, conn, nil)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.unwritten = err != nil
	return err
}

// Capabilities ask Oh My Pi for the turns that its agent starts itself (_meta.omp.agentTurns). Without them, the end of
// a background job waits for the next prompt, and Oh My Pi tells nothing of the jobs. With them, it tells the start and
// the end of each such turn, and the agent's background jobs after each change (Extension).
func (o *OhMyPi) Capabilities() acp.ClientCapabilities {
	return acp.ClientCapabilities{Meta: acp.Meta{"omp": json.RawMessage(`{"agentTurns":true}`)}}
}

// Withholds names /plan, which turns the plan mode of Oh My Pi 19 on. Oh My Pi 18 has no such command.
func (o *OhMyPi) Withholds() map[string]string {
	return map[string]string{"plan": legionacp.ReasonPlanMode}
}

// Asks is false: Oh My Pi does not say when it asks the model, so each of its turns counts as asking it.
func (o *OhMyPi) Asks() bool { return false }

// Takes leaves out a link, of which Oh My Pi gives the model only the title, and each file that is no text.
func (o *OhMyPi) Takes(block acp.ContentBlock) bool {
	return block.Text != nil || block.Image != nil || block.Resource != nil && block.Resource.Resource.TextResourceContents != nil
}

// Keeps is true: after a stop, Oh My Pi 18 still has the message, and puts it before the next prompt. Oh My Pi 19 puts
// it right behind that prompt. After a command of its own, it asks the model with it at once, and sends no client the
// answer.
func (o *OhMyPi) Keeps() bool { return true }

// Update has nothing to say of a turn: Oh My Pi tells the turns of its agent in messages of its own (Extension).
func (o *OhMyPi) Update(acpclient.Update) agentrun.Signal { return agentrun.Signal{} }

// Extension reads what Oh My Pi tells a client that takes the turns of its agent. A turn that the agent starts itself
// begins with _omp/turn/start and ends with _omp/turn/end; so does what the run of a prompt does after the prompt's
// answer. _omp/jobs names each background job of the agent that runs or whose result the conversation does not have
// yet, so it takes the place of the list before. A list with no array of jobs changes nothing, so that a broken one
// can only hold the actor, never free it.
func (o *OhMyPi) Extension(method string, params json.RawMessage) agentrun.Signal {
	switch method {
	case turnStartMethod:
		return agentrun.Signal{Running: true}
	case turnEndMethod:
		return agentrun.Signal{Idle: true}
	case jobsMethod:
	default:
		return agentrun.Signal{}
	}
	var message struct {
		Jobs *[]job `json:"jobs"`
	}
	if json.Unmarshal(params, &message) != nil || message.Jobs == nil {
		return agentrun.Signal{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.jobs = slices.Clone(*message.Jobs)
	return agentrun.Signal{Jobs: true}
}

// Background gives the jobs of Oh My Pi's last list (_omp/jobs): each job that runs, and each whose result waits to go
// into the conversation. Oh My Pi gives the model each result itself, in a turn of its own, so the runner gives none.
func (o *OhMyPi) Background() []agentrun.Job {
	o.mu.Lock()
	defer o.mu.Unlock()
	var jobs []agentrun.Job
	for _, each := range o.jobs {
		jobs = append(jobs, agentrun.Job{ID: "omp-" + each.ID, Name: strings.TrimSpace(each.Type + " " + each.Label)})
	}
	return jobs
}

// Busy says that Oh My Pi's last list names a background job of the agent: one that runs, or one whose result waits
// to go into the conversation, for which Oh My Pi starts a turn itself.
func (o *OhMyPi) Busy() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.jobs) > 0
}

// Nested is false: the launcher does not ask Oh My Pi for the updates of subagents.
func (o *OhMyPi) Nested(acpclient.Update) bool { return false }

// Call says nothing of a call: the launcher reads no tool name, time limit or wait from Oh My Pi's updates yet,
// so each call of Oh My Pi is overdue after the limit of a tool call.
func (o *OhMyPi) Call(acpclient.Update) agentrun.ToolCall { return agentrun.ToolCall{} }

// Ending reads how a turn ended. Oh My Pi 19 answers with an error when the model failed. Oh My Pi 18 answers
// end_turn: only its conversation has the error. The launcher takes the model and the cost from there with both. When Settle failed, some rows of the
// turn can be missing, and then Ending does not read them. Without the rows, the turn ended as the answer says, and
// its model and cost are not known. The next turn that can be read then has the cost of both. Oh My Pi 18 also
// answers end_turn without an answer of the model while it waits out a rate limit: that turn failed.
//
// Oh My Pi answers refusal when the model refused, and it keeps no row of a refusal that came after the first words.
// Oh My Pi 18 answers it for each error with the word refused too, such as a refused connection or a rate limit,
// which can pass. Such an error has a row that is not marked as a refusal. So without the rows the launcher does not
// know whether a new try can help.
func (o *OhMyPi) Ending(response acp.PromptResponse, failure error) journal.Ending {
	o.mu.Lock()
	defer o.mu.Unlock()
	var work work
	err := errUnwritten
	if !o.unwritten {
		work, err = o.since(atTheEnd)
	}
	o.missed, o.compacted = time.Time{}, work.compacted
	if err != nil {
		o.missed = time.Now()
	}
	ending := journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: work.model, CostUSD: work.cost}
	switch {
	case failure != nil:
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, turnError(failure, work)
	case response.StopReason == acp.StopReasonCancelled:
		ending.Reason = launcherwire.EndReasonStopped
	case work.refused:
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Code: journal.CodeModelRefused, Message: work.message, Retryable: new(false)}
	case response.StopReason == acp.StopReasonRefusal && (!work.failed || work.replaced):
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Message: "the model refused the request"}
		if err == nil {
			ending.Error.Code, ending.Error.Retryable = journal.CodeModelRefused, new(false)
		}
	case err == nil && work.unanswered && response.StopReason == acp.StopReasonEndTurn:
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Message: "Oh My Pi ended the turn without an answer of the model"}
	case work.failed:
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Message: work.message}
		switch {
		case work.full:
			ending.Error.Code, ending.Error.Retryable = journal.CodeContextOverflow, new(false)
		case work.status != 0:
			ending.Error.Code, ending.Error.Retryable = strconv.Itoa(work.status), journal.Retryable(work.status)
		}
	}
	return ending
}

// turnError reads the error with which Oh My Pi 19 answers a prompt. What it says of a new try goes before what the
// status says, but not for a refused login, which a person can repair. For a full context the error can have the
// status alone, and then the row says what it was.
func turnError(failure error, work work) journal.TurnError {
	refused, answered := errors.AsType[*acp.RequestError](failure)
	if !answered {
		return journal.TurnError{Message: failure.Error()}
	}
	var data struct {
		Message   string `json:"message"`
		Code      string `json:"code"`
		Status    int    `json:"httpStatus"`
		Retryable *bool  `json:"retryable"`
		RetryAt   int64  `json:"retryAtMs"`
	}
	_ = json.Unmarshal(refused.Data, &data)
	read := journal.TurnError{
		Code: cmp.Or(data.Code, strconv.Itoa(refused.Code)), Message: cmp.Or(data.Message, refused.Message), Retryable: data.Retryable,
	}
	if data.RetryAt > 0 {
		read.RetryAt = time.UnixMilli(data.RetryAt).UTC()
	}
	if data.Status != 0 {
		read.Code = strconv.Itoa(data.Status)
		if known := journal.Retryable(data.Status); known == nil || read.Retryable == nil {
			read.Retryable = known
		}
	}
	switch {
	case data.Code == journal.CodeContextOverflow, work.full:
		read.Code, read.Retryable = journal.CodeContextOverflow, new(false)
	case data.Code == "cyber_policy", work.refused:
		read.Code, read.Retryable = journal.CodeModelRefused, new(false)
	}
	return read
}

// Compacted reads it in the conversation. To a client, Oh My Pi only says so in a sentence.
func (o *OhMyPi) Compacted() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.compacted
}
