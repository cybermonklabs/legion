package codexacp

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/acpclient"
)

const (
	updateAsyncTaskSpawned = "async_task_spawned"
	updateAsyncTaskState   = "async_task_state_update"
	updateToolCall         = "tool_call"
)

const (
	runningAsyncJob = "async-job"
	runningSubagent = "subagent"
)

// Update is one session/update, as the ACP client read it. The client's handler gets the updates of every session of
// its connection, so the caller gives a Wakes only those whose SessionID is its session's.
type Update = acpclient.Update

type asyncTask struct {
	AsyncTaskID string `json:"asyncTaskId"`
	Name        string `json:"name"`
	State       string `json:"state"`
}

type subagentCall struct {
	ToolCallID string `json:"toolCallId"`
	RawInput   struct {
		AgentThreadID string `json:"agentThreadId"`
		AgentPath     string `json:"agentPath"`
		ActivityKind  string `json:"activityKind"`
	} `json:"rawInput"`
	Meta struct {
		JetBrains struct {
			Air struct {
				Subagent bool `json:"subagent"`
			} `json:"air"`
		} `json:"jetbrains"`
	} `json:"_meta"`
}

type liveCommand struct {
	name  string
	ended bool
	codex []int
}

type endedItem struct {
	id    string
	turn  string
	kind  string
	name  string
	state string
}

// Wakes decides, from the updates of one Codex session, when the client must start a turn by itself and
// what that turn says. ACP version 1 reports no turn an agent starts by itself, and Codex starts none:
// a background command or a subagent that ends while Codex is idle reaches the model only once
// something prompts it.
//
// Codex reports a child's end only when the child answered. The child's own thread file has each of its turns, also one
// that failed, so Due, Given and Running read that file too. No update announces such an end: while Running names a
// subagent, the client calls Due every few seconds as well as after each update.
//
// A Wakes is used from one goroutine at a time, and Running may be read from another.
type Wakes struct {
	mu        sync.Mutex
	log       *slog.Logger
	replaying bool
	inTurn    bool
	commands  map[string]*liveCommand
	sessions  string
	since     string
	adapter   int
	children  []*liveChild
	ended     []endedItem
}

// New makes the wake decider of one Codex session. sessions is the directory in the Codex home that holds the threads.
// It logs every update that starts no turn: at debug where this profile acts on nothing for the update, and at warn
// where the update is of a kind this profile reads and could not be read.
func New(log *slog.Logger, sessions string) *Wakes {
	return &Wakes{log: log, sessions: sessions, since: turnsSince(time.Now()), commands: map[string]*liveCommand{}}
}

// Watch names the adapter's process. Codex runs under it, and nothing tells an idle client that Codex died: the adapter
// starts another one for the next prompt. A subagent that ran in the dead one has then ended without an answer.
func (w *Wakes) Watch(adapter int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.adapter = adapter
}

// Replaying tells the decider whether the session is replaying its stored history. An update that
// arrives while it replays starts no turn, then or later: a replayed start arms nothing, a replayed end
// is not due when the replay ends, and Running names neither.
func (w *Wakes) Replaying(replaying bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.replaying = replaying
}

// TurnStarted tells the decider that a turn of this session runs. An end that arrives now is kept, and
// is due when the turn ends unless Given names it.
func (w *Wakes) TurnStarted() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inTurn = true
}

// TurnEnded tells the decider that the running turn has ended, which makes every kept end due.
func (w *Wakes) TurnEnded() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inTurn = false
}

// Update reads one session/update. An async_task_spawned arms a background command, and an async_task_state_update of
// completed, failed or stopped ends it. A tool_call of a subagent (_meta.jetbrains.air.subagent) arms a child on the
// activityKind started, or on interacted for a child of an earlier launch, and ends one turn of it on completed. Each
// turn of a child ends at most once, whether the update or the child's thread tells it first. An interrupted child has
// no answer to collect and starts no turn, and neither does an end of work this process did not see start, or an
// update this profile does not read.
func (w *Wakes) Update(u Update) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.replaying {
		w.log.Debug("codex: an update of the replayed history starts no turn", "sessionUpdate", u.Kind)
		return
	}
	switch u.Kind {
	case updateAsyncTaskSpawned:
		w.commandSpawned(u)
	case updateAsyncTaskState:
		w.commandState(u)
	case updateToolCall:
		w.toolCall(u)
	default:
		w.log.Debug("codex: an update of this kind starts no turn", "sessionUpdate", u.Kind)
	}
}

// Due answers the text of the turn the client must start and true, where work this session started has ended and no
// turn runs, and clears the ends that text names: a later call with nothing new answers false. So a caller whose turn
// failed keeps the text and starts a turn with it again. It answers false while a turn runs and while the session
// replays its history.
func (w *Wakes) Due() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.replaying {
		return "", false
	}
	w.readChildren()
	if w.inTurn || len(w.ended) == 0 {
		return "", false
	}
	text := wakeText(w.ended)
	w.ended = nil
	return text, true
}

// Given drops the kept ends the model was already given in the running turn, so that no turn is started
// for them once the turn ends. The caller names a command by its asyncTaskId and a child by its
// agentPath, once for each answer, and an id that names no kept end changes nothing.
//
// A background command's id is the same in all three places it is read: Codex's PostToolUse hook carries
// it as tool_use_id where the model is given the command's final output, and the adapter sends it as
// toolCallId and as asyncTaskId. Its form is the tool mode's, "call_bg_6" or, in Code Mode,
// "exec-06146d10-111c-46e3-84f3-9573d9730c81".
func (w *Wakes) Given(ids ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.readChildren()
	for _, id := range ids {
		turn := w.answered(id)
		at := slices.IndexFunc(w.ended, func(item endedItem) bool { return item.id == id && item.turn == turn })
		if at < 0 {
			continue
		}
		w.log.Debug("codex: an end the model was given in this turn starts no turn", "id", id, "state", w.ended[at].state)
		w.ended = slices.Delete(w.ended, at, at+1)
	}
}

// Running answers the kinds of work this session started that runs now, in order and once each:
// "async-job" for a background command that has not ended and "subagent" for a child in a turn, or
// one that was sent a message so lately that its turn may not show yet, the names Legion's own activity report uses
// (packages/pi-shared/src/session-activity.ts). It is empty where nothing runs.
func (w *Wakes) Running() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.readChildren()
	kinds := make([]string, 0, 2)
	for _, command := range w.commands {
		if !command.ended {
			kinds = append(kinds, runningAsyncJob)
			break
		}
	}
	if slices.ContainsFunc(w.children, (*liveChild).running) {
		kinds = append(kinds, runningSubagent)
	}
	return kinds
}

func (w *Wakes) commandSpawned(u Update) {
	var task asyncTask
	if !w.read(u, &task) {
		return
	}
	switch {
	case task.AsyncTaskID == "":
		w.unread(u, "it names no asyncTaskId")
	case task.Name == "":
		w.unread(u, "it names no command")
	default:
		if _, armed := w.commands[task.AsyncTaskID]; armed {
			w.log.Debug("codex: a background command was spawned again under an id this process has seen",
				"asyncTaskId", task.AsyncTaskID, "name", task.Name)
			return
		}
		codex, _ := w.codex()
		w.commands[task.AsyncTaskID] = &liveCommand{name: task.Name, codex: codex}
	}
}

func (w *Wakes) commandState(u Update) {
	var task asyncTask
	if !w.read(u, &task) {
		return
	}
	if task.AsyncTaskID == "" {
		w.unread(u, "it names no asyncTaskId")
		return
	}
	switch task.State {
	case "running", "paused":
		w.log.Debug("codex: a background command is in a state that is no end", "asyncTaskId", task.AsyncTaskID, "state", task.State)
	case "completed", "failed", "stopped":
		w.commandEnded(task)
	default:
		w.unread(u, "the state "+task.State+" is none codex-acp "+Pinned+" sends")
	}
}

func (w *Wakes) commandEnded(task asyncTask) {
	command, armed := w.commands[task.AsyncTaskID]
	switch {
	case !armed:
		w.log.Debug("codex: a background command this process did not see spawned has ended",
			"asyncTaskId", task.AsyncTaskID, "state", task.State)
	case command.ended:
		w.log.Debug("codex: a background command that has ended has ended again",
			"asyncTaskId", task.AsyncTaskID, "state", task.State)
	default:
		command.ended = true
		if codex, known := w.codex(); known && died(command.codex, codex) {
			task.State = lostWithCodex
		}
		w.ended = append(w.ended, endedItem{id: task.AsyncTaskID, kind: runningAsyncJob, name: command.name, state: task.State})
	}
}

func (w *Wakes) toolCall(u Update) {
	var call subagentCall
	if !w.read(u, &call) {
		return
	}
	if !call.Meta.JetBrains.Air.Subagent {
		w.log.Debug("codex: a tool call that is no subagent's starts no turn", "toolCallId", call.ToolCallID)
		return
	}
	input := call.RawInput
	switch {
	case !threadIDPattern.MatchString(input.AgentThreadID):
		w.unread(u, "a subagent's tool call that names no agentThreadId")
		return
	case input.AgentPath == "":
		w.unread(u, "a subagent's tool call that names no agentPath")
		return
	}
	at := slices.IndexFunc(w.children, func(child *liveChild) bool { return child.thread == input.AgentThreadID })
	if at < 0 && input.ActivityKind != "started" && input.ActivityKind != "interacted" {
		w.log.Debug("codex: an activity of a subagent this process did not see start starts no turn",
			"agentThreadId", input.AgentThreadID, "agentPath", input.AgentPath, "activityKind", input.ActivityKind)
		return
	}
	codex, _ := w.codex()
	switch input.ActivityKind {
	case "started":
		if at < 0 {
			w.children = append(w.children, &liveChild{
				thread: input.AgentThreadID, path: input.AgentPath, after: input.AgentThreadID,
				turn: childStarting, ended: map[string]bool{}, codex: codex, since: time.Now(),
			})
		}
	case "interacted":
		if at < 0 {
			at = len(w.children)
			w.children = append(w.children, &liveChild{
				thread: input.AgentThreadID, path: input.AgentPath, after: w.since, ended: map[string]bool{}, since: time.Now(),
			})
		}
		w.children[at].mailed, w.children[at].codex = time.Now(), codex
	case "completed":
		turn, named := strings.CutPrefix(call.ToolCallID, childCompletedCall)
		if !named {
			w.unread(u, "a subagent's end that names no turn")
			return
		}
		w.childEnded(w.children[at], turn, input.ActivityKind)
	case "interrupted":
		w.children[at].turn = ""
		w.log.Debug("codex: an interrupted subagent has no answer to collect", "agentThreadId", input.AgentThreadID, "agentPath", input.AgentPath)
	default:
		w.unread(u, "the activityKind "+input.ActivityKind+" is none Codex sends")
	}
}

func (w *Wakes) read(u Update, into any) bool {
	var params struct {
		Update json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(u.Raw, &params); err != nil {
		w.unread(u, err.Error())
		return false
	}
	if err := json.Unmarshal(params.Update, into); err != nil {
		w.unread(u, err.Error())
		return false
	}
	return true
}

func (w *Wakes) unread(u Update, reason string) {
	w.log.Warn("codex: an update this profile reads could not be read, so it starts no turn",
		"sessionUpdate", u.Kind, "reason", reason)
}

func wakeText(ended []endedItem) string {
	var text strings.Builder
	text.WriteString("Work you started has ended while you were idle:")
	children, commands := false, false
	for _, item := range ended {
		switch item.kind {
		case runningSubagent:
			children = children || item.state != lostWithCodex
			fmt.Fprintf(&text, "\n- the subagent %s ended: %s", item.name, item.state)
		case runningAsyncJob:
			commands = commands || item.state != lostWithCodex
			fmt.Fprintf(&text, "\n- the command %q ended: %s", item.name, item.state)
		}
	}
	if children {
		text.WriteString("\nA subagent's answer reaches you with the result of your first tool call in this turn. If you have no other call to make, call wait_agent.")
	}
	if commands {
		text.WriteString("\nTo read a command's output, call write_stdin with empty chars on the session that ran it.")
	}
	return text.String()
}
