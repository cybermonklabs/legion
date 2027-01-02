package claudecode

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const (
	rawMessage     = "_claude/sdkMessage"
	noSession      = -32002
	claudeIsGone   = "Please start a new session."
	internalPrefix = "Internal error: "
	longestTimeout = float64(24 * time.Hour / time.Millisecond)
)

type listed struct {
	ID          string `json:"task_id"`
	Description string `json:"description"`
	Parent      string `json:"parent_task_id"`
	Ambient     any    `json:"ambient"`
	Type        string `json:"task_type"`
}

type paused struct {
	listed
	call string
}

type turn struct {
	model  string
	cost   float64
	status int
	result *result
}

type result struct {
	Cost    float64  `json:"total_cost_usd"`
	Failed  bool     `json:"is_error"`
	Status  int      `json:"api_error_status"`
	Subtype string   `json:"subtype"`
	Stop    string   `json:"stop_reason"`
	End     string   `json:"terminal_reason"`
	Text    string   `json:"result"`
	Errors  []string `json:"errors"`
	ID      string   `json:"uuid"`
	Origin  origin   `json:"origin"`
	Prompts []string `json:"user_message_uuids"`
}

func (r result) said() string {
	return cmp.Or(r.Text, strings.Join(r.Errors, " "), r.Subtype)
}

var full = []string{"prompt_too_long", "blocking_limit", "rapid_refill_breaker"}

var ownWork = []string{"task-notification", "peer", "coordinator", "observer", "observer-activity"}

func (r result) prompt() string {
	switch {
	case len(r.Prompts) > 0:
		return r.Prompts[0]
	case slices.Contains(ownWork, r.Origin.Kind):
		return ""
	default:
		return cmp.Or(r.ID, "a prompt without an ID")
	}
}

// Update reads the model of the turn and which subagents it has. Text, thoughts and tool calls say nothing of the turn:
// only a request to the model is work, and Extension reads those. What a subagent says on its own session says nothing
// either.
func (c *Claude) Update(update acpclient.Update) agentrun.Signal {
	if c.Nested(update) {
		return agentrun.Signal{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch update.Kind {
	case "config_option_update":
		if update.Typed != nil {
			for _, option := range update.Typed.Update.ConfigOptionUpdate.ConfigOptions {
				switch {
				case option.Select == nil:
				case option.Select.Id == modeOption:
					c.mode = string(option.Select.CurrentValue)
				case option.Select.Id == modelOption:
					c.model = string(option.Select.CurrentValue)
				}
			}
		}
	case "subagent_update", "compaction_update", "usage_update":
		var params struct {
			Update struct {
				Session acp.SessionId `json:"sessionId"`
				Meta    struct {
					Model string `json:"_claude/model"`
				} `json:"_meta"`
			} `json:"update"`
		}
		if json.Unmarshal(update.Raw, &params) != nil {
			return agentrun.Signal{}
		}
		if child := params.Update.Session; child != "" {
			c.children[child] = true
		}
		c.turn.model = cmp.Or(params.Update.Meta.Model, c.turn.model)
	}
	return agentrun.Signal{}
}

// Nested says whether the update is one of a subagent's own session, or has the adapter's mark for one,
// the tool call that started the subagent.
func (c *Claude) Nested(update acpclient.Update) bool {
	c.mu.Lock()
	child := c.children[update.SessionID]
	c.mu.Unlock()
	if child {
		return true
	}
	var params struct {
		Update struct {
			Meta struct {
				Claude struct {
					Parent string `json:"parentToolUseId"`
				} `json:"claudeCode"`
			} `json:"_meta"`
		} `json:"update"`
	}
	return json.Unmarshal(update.Raw, &params) == nil && params.Update.Meta.Claude.Parent != ""
}

var (
	waiting  = []string{"Agent", "Task", "TaskOutput", "Workflow"}
	finished = []string{"completed", "failed", "killed", "stopped"}
)

// Call gives the tool of a call as the adapter names it, and the time limit in its input, in milliseconds. A
// call starts with an empty input, and an update brings the whole one.
func (c *Claude) Call(update acpclient.Update) agentrun.ToolCall {
	var params struct {
		Update struct {
			Input struct {
				Timeout float64 `json:"timeout"`
			} `json:"rawInput"`
			Meta struct {
				Claude struct {
					Tool string `json:"toolName"`
				} `json:"claudeCode"`
			} `json:"_meta"`
		} `json:"update"`
	}
	_ = json.Unmarshal(update.Raw, &params)
	tool := params.Update.Meta.Claude.Tool
	read := agentrun.ToolCall{Name: tool, Waits: slices.Contains(waiting, tool)}
	if tool == "Bash" || tool == "TaskOutput" {
		read.Deadline = time.Duration(max(0, min(params.Update.Input.Timeout, longestTimeout))) * time.Millisecond
	}
	return read
}

// Extension reads Claude Code's own messages, which the adapter passes on. A result that names a
// prompt answers it, and so does one whose work Claude Code did not start itself: the adapter tells
// them apart in the same way. Claude Code asks the model when it says that it requests, retries a request or compacts.
// A list of the background tasks names all that run, so it takes the place of the one before. Each task in it
// counts for Busy and for Background unless it says that it is ambient; a list with no array of tasks changes nothing
// there, so that a broken one can only hold the actor, never free it. The end of a task that is not ambient, and that
// Claude Code tells with no reason, is owed a turn until Claude Code's next idle (see Busy). The clients hear of that
// end when the last list named the task, which no list does for a task that a tool call waited for, and when the task
// is not one of a subagent. A command that ended by itself has Claude Code's summary. The summary of a subagent is its
// report, and that of a task that was stopped is its description, so those ends are told from the list and the status.
// A subagent that ended while a command of its own runs only waits: Claude Code goes on with it, and tells its end
// once more, which can lack the tool call that the first one named. A subagent of its own does not make it wait.
//
// The adapter shows no call of the tool Agent, since it shows the subagent. So the task of a subagent that the agent
// itself started, and that is not in the background, is the call that waits for it. That wait is over when Claude Code
// tells the end of the task, or that it went to the background. Claude Code names no parent for a subagent that an agent
// of a workflow started. So while a workflow runs, no such task counts as a wait of the agent.
func (c *Claude) Extension(method string, params json.RawMessage) agentrun.Signal {
	if method != rawMessage {
		return agentrun.Signal{}
	}
	var raw struct {
		Session acp.SessionId   `json:"sessionId"`
		Message json.RawMessage `json:"message"`
	}
	var message struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		State   string `json:"state"`
		Command string `json:"command_uuid"`
		Status  int    `json:"error_status"`
		Phase   string `json:"status"`
		Prompts []any  `json:"user_message_uuids"`
	}
	if json.Unmarshal(params, &raw) != nil || json.Unmarshal(raw.Message, &message) != nil {
		return agentrun.Signal{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case message.Subtype == "session_state_changed":
		if message.State == "running" {
			c.turn = turn{}
		}
		idle := message.State == "idle" && !(c.owed && c.worked)
		c.owed = false
		if message.State == "idle" {
			c.taskEnded = false
		}
		if idle {
			c.unread, c.missed = c.unread[c.missed:], 0
		}
		return agentrun.Signal{Running: message.State == "running", Idle: idle}
	case message.Subtype == "status" && message.Phase == "requesting":
		c.unread, c.missed, c.worked = nil, 0, true
		return agentrun.Signal{Running: len(message.Prompts) == 0, Asked: true}
	case message.Subtype == "status" && message.Phase == "compacting":
		c.worked = true
		return agentrun.Signal{Running: true, Asked: true}
	case message.Type == "command_lifecycle" && message.State == "started":
		return agentrun.Signal{Took: message.Command}
	case message.Subtype == "api_retry":
		c.turn.status = message.Status
		return agentrun.Signal{Asked: true}
	case message.Type == "system" && message.Subtype == "background_tasks_changed":
		var list struct {
			Tasks *[]json.RawMessage `json:"tasks"`
		}
		if json.Unmarshal(raw.Message, &list) != nil || list.Tasks == nil {
			return agentrun.Signal{}
		}
		c.tasks = 0
		for _, entry := range *list.Tasks {
			var task struct {
				Ambient any `json:"ambient"`
			}
			if json.Unmarshal(entry, &task) != nil || task.Ambient != true {
				c.tasks++
			}
		}
		var named struct {
			Tasks []listed `json:"tasks"`
		}
		if json.Unmarshal(raw.Message, &named) != nil {
			return agentrun.Signal{}
		}
		before := c.jobs
		c.jobs, c.subagents, c.workflow, c.listed = nil, false, false, named.Tasks
		for _, task := range named.Tasks {
			c.subagents = c.subagents || task.Type == "local_agent"
			c.workflow = c.workflow || task.Type == "local_workflow"
			if task.Ambient == true || slices.ContainsFunc(named.Tasks, func(other listed) bool { return other.ID == task.Parent }) {
				continue
			}
			run := "job:" + task.ID + "#"
			job := agentrun.Job{ID: run + strconv.FormatInt(time.Now().UnixMilli(), 10), Name: task.Description + " (" + task.ID + ")"}
			if task.Parent != "" {
				job.Name += " of the subagent " + task.Parent
			}
			if at := slices.IndexFunc(before, func(known agentrun.Job) bool { return strings.HasPrefix(known.ID, run) }); at >= 0 {
				job.ID = before[at].ID
			}
			c.jobs = append(c.jobs, job)
		}
		for _, job := range before {
			if !slices.ContainsFunc(named.Tasks, func(runs listed) bool { return strings.HasPrefix(job.ID, "job:"+runs.ID+"#") }) {
				c.unread = append(c.unread, job)
			}
		}
	case message.Type == "system" && message.Subtype == "task_started":
		var task struct {
			listed
			Run        string `json:"run_id"`
			Call       string `json:"tool_use_id"`
			Background bool   `json:"is_backgrounded"`
			Depth      int    `json:"spawn_depth"`
		}
		if json.Unmarshal(raw.Message, &task) != nil || task.Type != "local_agent" || task.Background || task.Call == "" ||
			task.Parent != "" || task.Depth > 1 || c.workflow {
			return agentrun.Signal{}
		}
		c.waits[taskRun{task.ID, task.Run}] = task.Call
		return agentrun.Signal{Call: agentrun.HiddenCall{ID: task.Call, Name: "Agent", Title: task.Description}}
	case message.Type == "system" && message.Subtype == "task_updated":
		var changed struct {
			taskRun
			Patch struct {
				Status     string `json:"status"`
				Background bool   `json:"is_backgrounded"`
			} `json:"patch"`
		}
		if json.Unmarshal(raw.Message, &changed) == nil && (changed.Patch.Background || slices.Contains(finished, changed.Patch.Status)) {
			return c.waited(changed.taskRun)
		}
	case message.Type == "system" && message.Subtype == "task_notification":
		var task struct {
			taskRun
			Reason  any `json:"reason"`
			Ambient any `json:"ambient"`
		}
		err := json.Unmarshal(raw.Message, &task)
		reason, _ := task.Reason.(string)
		ended := c.waited(task.taskRun)
		if err != nil || task.Ambient != true && reason == "" {
			c.taskEnded = true
			ended.Update = c.taskEnd(raw.Session, raw.Message)
		}
		return ended
	case message.Type == "result":
		var ended result
		if json.Unmarshal(raw.Message, &ended) != nil {
			return agentrun.Signal{}
		}
		c.turn.result, c.turn.cost = &ended, max(0, ended.Cost-c.spent)
		c.spent = max(c.spent, ended.Cost)
		c.over = append(c.over, c.turn)
		c.turn = turn{}
		c.owed, c.worked, c.missed = !c.subagents, false, len(c.unread)
		return agentrun.Signal{Took: ended.prompt(), Result: true}
	}
	return agentrun.Signal{}
}

func (c *Claude) taskEnd(session acp.SessionId, message json.RawMessage) json.RawMessage {
	var ended struct {
		Task    string `json:"task_id"`
		Call    string `json:"tool_use_id"`
		Status  string `json:"status"`
		Summary string `json:"summary"`
	}
	if json.Unmarshal(message, &ended) != nil {
		return nil
	}
	task := c.paused[ended.Task]
	if at := slices.IndexFunc(c.listed, func(task listed) bool { return task.ID == ended.Task }); at >= 0 {
		task.listed = c.listed[at]
	}
	task.call = cmp.Or(ended.Call, task.call)
	if task.ID == "" || task.Parent != "" || task.call == "" {
		return nil
	}
	waits := task.Type == "local_agent" && ended.Status == "completed" && slices.ContainsFunc(c.listed, func(child listed) bool {
		return child.Parent == ended.Task && child.Ambient != true && child.Type != "local_agent"
	})
	delete(c.paused, ended.Task)
	if waits {
		c.paused[ended.Task] = task
	}
	said := task.end(ended.Status, ended.Summary, waits)
	if said == "" {
		return nil
	}
	update, err := json.Marshal(map[string]any{"sessionId": session, "update": map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": task.call,
		"_meta": map[string]any{legionacp.KeyTaskEnded: said},
	}})
	if err != nil {
		return nil
	}
	return update
}

func (l listed) end(status, summary string, waits bool) string {
	what := "Background task"
	switch l.Type {
	case "local_bash":
		what = "Background command"
	case "local_agent":
		what = "Agent"
	}
	what += ` "` + l.Description + `" `
	switch {
	case status == "stopped":
		return what + "was stopped"
	case l.Type == "local_bash":
		return summary
	case status == "failed":
		return what + "failed"
	case waits:
		return what + "is waiting on its own background work"
	}
	return what + "finished"
}

type taskRun struct {
	ID  string `json:"task_id"`
	Run string `json:"run_id"`
}

func (c *Claude) waited(task taskRun) agentrun.Signal {
	call, waits := c.waits[task]
	if !waits {
		return agentrun.Signal{}
	}
	delete(c.waits, task)
	return agentrun.Signal{Call: agentrun.HiddenCall{ID: call, Over: true}}
}

// Ending reads how a turn ended. The adapter answers end_turn also when Claude Code died, so a turn
// completed only when Claude Code gave its result. A turn that Claude Code started itself can have
// none, such as a compaction.
func (c *Claude) Ending(response acp.PromptResponse, failure error) journal.Ending {
	c.mu.Lock()
	defer c.mu.Unlock()
	ended := c.turn
	if len(c.over) > 0 {
		ended, c.over = c.over[0], c.over[1:]
	} else {
		c.turn = turn{}
	}
	ending := journal.Ending{Model: ended.model, CostUSD: ended.cost}
	switch {
	case failure != nil && isGone(failure):
		ending.Reason = launcherwire.EndReasonInterrupted
	case failure != nil:
		ending.Reason = launcherwire.EndReasonFailed
		ending.Error = ended.failure(failure)
	case response.StopReason == acp.StopReasonCancelled:
		ending.Reason = launcherwire.EndReasonStopped
	case ended.result != nil && ended.result.Stop == string(acp.StopReasonRefusal):
		ending.Reason = launcherwire.EndReasonFailed
		ending.Error = journal.TurnError{Code: journal.CodeModelRefused, Message: ended.result.said(), Retryable: new(false)}
	case ended.result == nil && response.StopReason != "":
		ending.Reason = launcherwire.EndReasonInterrupted
	case ended.result != nil && strings.HasPrefix(ended.result.End, "aborted_"):
		ending.Reason = launcherwire.EndReasonStopped
	case ended.result != nil && ended.result.Failed:
		ending.Reason = launcherwire.EndReasonFailed
		ending.Error = ended.failure(errors.New(ended.result.said()))
	default:
		ending.Reason = launcherwire.EndReasonCompleted
	}
	return ending
}

type errorData struct {
	Kind     string    `json:"errorKind"`
	ResetsAt time.Time `json:"resetsAt"`
	Limit    struct {
		ResetsAt int64 `json:"resetsAt"`
	} `json:"rateLimit"`
}

func isGone(failure error) bool {
	refused, answered := errors.AsType[*acp.RequestError](failure)
	if !answered {
		return false
	}
	kind := readData(refused).Kind
	return refused.Code == noSession || strings.Contains(refused.Message, claudeIsGone) ||
		kind == "transport_lost" || kind == "worker_shutdown"
}

func readData(refused *acp.RequestError) errorData {
	var data errorData
	_ = json.Unmarshal(refused.Data, &data)
	return data
}

func (t turn) failure(failure error) journal.TurnError {
	read := journal.TurnError{Message: failure.Error()}
	status := t.status
	if t.result != nil && t.result.Status != 0 {
		status = t.result.Status
	}
	if refused, answered := errors.AsType[*acp.RequestError](failure); answered {
		data := readData(refused)
		read.Message = strings.TrimPrefix(refused.Message, internalPrefix)
		read.Code = cmp.Or(data.Kind, strconv.Itoa(refused.Code))
		read.RetryAt = data.ResetsAt
		if read.RetryAt.IsZero() && data.Limit.ResetsAt != 0 {
			read.RetryAt = time.Unix(data.Limit.ResetsAt, 0).UTC()
		}
	}
	if status != 0 {
		read.Code = strconv.Itoa(status)
		read.Retryable = journal.Retryable(status)
	}
	if t.result != nil && slices.Contains(full, t.result.End) {
		read.Code, read.Retryable = journal.CodeContextOverflow, new(false)
	}
	return read
}
