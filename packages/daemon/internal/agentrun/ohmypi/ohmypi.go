// Package ohmypi is the file of the agent program Oh My Pi: how it starts, and what its messages and its
// conversation mean. It speaks ACP itself. A turn is a prompt and its answer, or one that Oh My Pi starts
// itself, such as one for the end of a background job.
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
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

const (
	unknownSession = "ACP session not found"
	closedSession  = -32002
)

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
// RoleFiles is the directory for the skills and the task agents of the role where roles share a home, as in the tmux
// panes of one person. Oh My Pi loads them beside those in its own directory, and a skill of the role stands in for
// one of the same name. When RoleFiles is empty, they go into Oh My Pi's own directory.
//
// The environment says whether Oh My Pi keeps its conversation in the sessions database or in a file. SeesFiles is
// true where the launcher sees the files in the home of the role, as in a tmux pane. In a pod it does not, so there
// the conversation must be in the database. Sessions is the URL by which the launcher itself reaches that database,
// where the launcher serves the role's way to it. Without it, the launcher reads the URL from the file that the
// environment names for Oh My Pi.
type Settings struct {
	Program     []string
	Environment []string
	Directory   string
	Socket      string
	RoleText    string
	RoleFiles   string
	Model       string
	ToolServers []acp.McpServer
	Sessions    string
	SeesFiles   bool
}

// OhMyPi is Oh My Pi, for one run. The launcher reaches the sessions database by databaseURL, or by the URL in
// databaseFile when that is empty. When sessionsDir is not empty, the conversation is in a file below it instead.
type OhMyPi struct {
	settings     Settings
	agentDir     string
	databaseURL  string
	databaseFile string
	sessionsDir  string
	disk         rows.Disk

	mu        sync.Mutex
	conn      *acpclient.Conn
	id        string
	read      map[string]bool
	paid      map[string]bool // the model calls whose cost the launcher has counted, by call
	unwritten bool
	missed    time.Time // when the last turn ended, if its rows could not be read then
	compacted bool
	own       *ownEnd // how the turn ended that Oh My Pi started itself, until Ending reads it
	jobs      []agentrun.Job
	unsaved   map[string]error // why the store refuses the rows of a conversation, by conversation
}

type ownEnd struct {
	StopReason acp.StopReason `json:"stopReason"`
	Error      *struct {
		Message string `json:"message"`
		Data    struct {
			Status int `json:"httpStatus"`
		} `json:"data"`
	} `json:"error"`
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
	o := &OhMyPi{settings: settings, agentDir: agentDir, disk: rows.Disk{Sync: rows.Sync}, read: map[string]bool{}, paid: map[string]bool{}, unsaved: map[string]error{}}
	storage := env[ompsessions.StorageVariable]
	if storage == ompsessions.FileStorage && settings.SeesFiles {
		if o.sessionsDir, err = ompdirs.SessionsDir(env, settings.Directory); err != nil {
			return nil, err
		}
		return o, nil
	}
	o.databaseURL, o.databaseFile = settings.Sessions, env[ompsessions.DSNFileVariable]
	switch {
	case storage != ompsessions.SQLStorage:
		return nil, fmt.Errorf("the launcher cannot read the conversation of Oh My Pi where this start keeps it, %s=%s: it needs %s, or in a tmux pane also %s",
			ompsessions.StorageVariable, storage, ompsessions.SQLStorage, ompsessions.FileStorage)
	case o.databaseURL == "" && o.databaseFile == "":
		return nil, fmt.Errorf("%s=%s, and %s names no file", ompsessions.StorageVariable, ompsessions.SQLStorage, ompsessions.DSNFileVariable)
	}
	return o, nil
}

// Skills names the directory of the role's skills. Oh My Pi reads task agents from the directory agents beside it.
func (o *OhMyPi) Skills() (host, directory string) {
	return "omp", filepath.Join(cmp.Or(o.settings.RoleFiles, o.agentDir), "skills")
}

// Command starts Oh My Pi, which uses each tool without a question. The model has no tool that asks a
// person, because the launcher does not say that it can show a form.
func (o *OhMyPi) Command() agentrun.Command {
	argv := append(slices.Clone(o.settings.Program), "--approval-mode", "yolo", "--append-system-prompt", o.settings.RoleText)
	if o.settings.Model != "" {
		argv = append(argv, "--model", o.settings.Model)
	}
	if o.settings.RoleFiles != "" {
		_, skills := o.Skills()
		argv = append(argv, "--extension", o.settings.RoleFiles, "--skill", skills)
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

// Capabilities ask for the turns that Oh My Pi starts itself, which it otherwise holds back until the next prompt, and
// for what each subagent says and does, which it otherwise tells to no client.
func (o *OhMyPi) Capabilities() acp.ClientCapabilities {
	return acp.ClientCapabilities{
		Meta:      acp.Meta{"omp": json.RawMessage(`{"agentTurns":true,"agentMessageCalls":true}`)},
		Subagents: &acp.SubagentCapabilities{},
	}
}

// Forks is true for an Oh My Pi that can answer a side question aside. An older one offers session/fork too, and opens
// a whole second agent with it.
func (o *OhMyPi) Forks(offered *acp.SessionForkCapabilities) bool {
	return offered != nil && aside(offered.Meta)
}

// Fork gives an aside, which answers as /btw does in the terminal: the same model, with tools that only read. Oh My Pi
// saves nothing of it.
func (o *OhMyPi) Fork(ctx context.Context, session *acpclient.Session) (*acpclient.Session, acp.UnstableForkSessionResponse, error) {
	meta, err := acp.NewMeta(map[string]any{"omp": map[string]any{"aside": true}})
	if err != nil {
		return nil, acp.UnstableForkSessionResponse{}, err
	}
	copied, answer, err := session.Fork(ctx, acp.UnstableForkSessionRequest{Cwd: o.settings.Directory, McpServers: []acp.McpServer{}, Meta: meta})
	if err != nil || aside(answer.Meta) {
		return copied, answer, err
	}
	return nil, answer, errors.Join(errors.New("Oh My Pi opened a whole session for a side question"), copied.Close(ctx))
}

func aside(meta acp.Meta) bool {
	var omp struct {
		Aside bool `json:"aside"`
	}
	return meta.Get("omp", &omp) == nil && omp.Aside
}

// Forks is true for an Oh My Pi that can answer a side question aside. An older one offers session/fork too, and opens
// a whole second agent with it.
func (o *OhMyPi) Forks(offered *acp.SessionForkCapabilities) bool {
	return offered != nil && aside(offered.Meta)
}

// Fork gives an aside, which answers as /btw does in the terminal: the same model, with tools that only read. Oh My Pi
// saves nothing of it.
func (o *OhMyPi) Fork(ctx context.Context, session *acpclient.Session) (*acpclient.Session, acp.UnstableForkSessionResponse, error) {
	meta, err := acp.NewMeta(map[string]any{"omp": map[string]any{"aside": true}})
	if err != nil {
		return nil, acp.UnstableForkSessionResponse{}, err
	}
	copied, answer, err := session.Fork(ctx, acp.UnstableForkSessionRequest{Cwd: o.settings.Directory, McpServers: []acp.McpServer{}, Meta: meta})
	if err != nil || aside(answer.Meta) {
		return copied, answer, err
	}
	return nil, answer, errors.Join(errors.New("Oh My Pi opened a whole session for a side question"), copied.Close(ctx))
}

func aside(meta acp.Meta) bool {
	var omp struct {
		Aside bool `json:"aside"`
	}
	return meta.Get("omp", &omp) == nil && omp.Aside
}

// Withholds names /plan, which turns the plan mode of Oh My Pi 19 on. Oh My Pi 18 has no such command.
func (o *OhMyPi) Withholds() map[string]string {
	return map[string]string{"plan": legionacp.ReasonPlanMode}
}

// PlanSetting names the mode, which has the plan mode as one of its values.
func (o *OhMyPi) PlanSetting() acp.SessionConfigId { return "mode" }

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

// Joins is true: Oh My Pi keeps one text of each request, and its pictures behind that. Under session/load it gives each
<<<<<<< 22525e23fb325b87cfcd2f212fcbb461e2cc0444
// message a new ID, and names the runner's own ID beside it. An older Oh My Pi does not, and then nobody can say which
// message it is.
=======
// message a new ID, and names the runner's own ID beside it. An older Oh My Pi does not. One with cursors then still says
// which message it is, by its row (SentAt), except for a message that went into a turn that ran: that has no cursor.
>>>>>>> 5f7afceaa3d02a1d3a7d61fa4a2dee3478c84e62
func (o *OhMyPi) Joins() bool { return true }

// Update says nothing: the lines of Oh My Pi say which turns it starts itself and which jobs run.
func (o *OhMyPi) Update(acpclient.Update) agentrun.Signal { return agentrun.Signal{} }

// Background gives the jobs of Oh My Pi's newest list. After a restart Oh My Pi does not tell the agent of them, so
// the runner does.
func (o *OhMyPi) Background() []agentrun.Job {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.jobs)
}

// Extension reads where a turn begins and ends that Oh My Pi starts itself, and the list of all background jobs
// that run, which Oh My Pi sends after each change. The ID of a job starts again with each process of Oh My Pi.
// It also reads what Oh My Pi says of its saves, which begins and ends no turn.
func (o *OhMyPi) Extension(method string, params json.RawMessage) agentrun.Signal {
	switch method {
	case "_omp/turn/start":
		return agentrun.Signal{Running: true}
	case "_omp/jobs":
		var list struct {
			Jobs []struct {
				ID      string `json:"id"`
				Label   string `json:"label"`
				Started int64  `json:"startedAt"`
			} `json:"jobs"`
		}
		if json.Unmarshal(params, &list) != nil {
			return agentrun.Signal{}
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		o.jobs = nil
		for _, job := range list.Jobs {
			o.jobs = append(o.jobs, agentrun.Job{ID: fmt.Sprintf("job:%s:%d", job.ID, job.Started), Name: fmt.Sprintf("%s (%s)", job.ID, job.Label)})
		}
	case "_omp/turn/end":
		var end ownEnd
		_ = json.Unmarshal(params, &end)
		o.mu.Lock()
		defer o.mu.Unlock()
		o.own = &end
		return agentrun.Signal{Result: true}
	case savesNotice:
		o.readSaves(params)
	}
	return agentrun.Signal{}
}

// Busy is false: the list of Oh My Pi names a job until its result is in the conversation.
func (o *OhMyPi) Busy() bool { return false }

// Nested is false: Oh My Pi sends the messages and tool calls of a subagent in a conversation of the subagent's own,
// which the runner does not take for the agent's.
func (o *OhMyPi) Nested(acpclient.Update) bool { return false }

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
//
// A turn that Oh My Pi started itself ends as its own line says, and nobody waited for its rows.
//
// When a tool goes on after a cancel, Oh My Pi closes its conversation after some seconds and lives on. It then says of
// each prompt that it knows no such conversation. Only a new start can go on with it, so that turn was interrupted.
func (o *OhMyPi) Ending(response acp.PromptResponse, failure error) journal.Ending {
	o.mu.Lock()
	defer o.mu.Unlock()
	var work work
	err := errUnwritten
	if !o.unwritten {
		work, err = o.since(atTheEnd)
	}
	own := o.own
	o.missed, o.compacted, o.own = time.Time{}, work.compacted, nil
	if err != nil || own != nil {
		o.missed = time.Now()
	}
	if own != nil {
		response.StopReason = own.StopReason
		if own.Error != nil && !work.failed {
			work.failed, work.status, work.message = true, own.Error.Data.Status, own.Error.Message
		}
	}
	ending := journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: work.model, CostUSD: work.cost}
	switch {
	case failure != nil && closed(failure):
		ending.Reason = launcherwire.EndReasonInterrupted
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

func closed(failure error) bool {
	refused, answered := errors.AsType[*acp.RequestError](failure)
	return answered && refused.Code == closedSession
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
