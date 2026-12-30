package codex

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

// keptOutput is how much of the end of a command's output its result keeps, in bytes.
const keptOutput = 8000

// jobs reads, out of codex-acp's updates, the background jobs that end after the turn that started
// them: a command that runs on in its terminal, and a subagent that works on. Codex then starts no
// turn.
//
// A turn is the time in which codex-acp says that the thread is active, which it says before the
// answer to the prompt. A job counts only if it started in a turn, so the replay of an old
// conversation, which has no active thread, gives no result.
//
// About a command that ended, Codex tells the model at its next step only that it can collect the output.
// So a command gives its result when it ended after its turn: the thread is no longer active, or is active
// in a later turn.
//
// The result of a subagent comes to the model from Codex itself, with its second version of subagents,
// which Command sets: before a request of the turn that runs, or else of a later one. So the end of a
// subagent says only that it ended, and only while the conversation does not show that the model has the
// result (Codex.knows). An idle agent gets the result after the first tool call of its next turn, and some
// models make one up before that. So the text says that it is still to come.
//
// A person's stop also ends each subagent (codex-acp 2.18.0 on ACP version 1), which Codex does not tell the
// model, and the command that the model waits for, maybe only after the turn. That one starts no turn.
type jobs struct {
	active   bool
	turns    int
	commands map[acp.ToolCallId]*command
	children map[acp.SessionId]*child
	knows    func(agent, thread string, since time.Time, ends int) bool
}

type command struct {
	title  string
	turn   int
	output output
}

// child is a subagent. Since is the start of its first task in this run of the program, and began that of
// its last one. Ends counts the tasks that ended by themselves.
type child struct {
	title   string
	running bool
	since   time.Time
	began   time.Time
	ends    int
}

// output keeps the end of a text that comes in pieces.
type output struct {
	text string
	cut  bool
}

func (o *output) add(piece string) {
	o.text += piece
	if len(o.text) > 2*keptOutput {
		o.keep()
	}
}

func (o *output) keep() string {
	if len(o.text) > keptOutput {
		o.text, o.cut = o.text[len(o.text)-keptOutput:], true
		for o.text != "" && !utf8.RuneStart(o.text[0]) {
			o.text = o.text[1:]
		}
	}
	return strings.ReplaceAll(o.text, "\r\n", "\n")
}

type line struct {
	Update struct {
		Kind    string          `json:"sessionUpdate"`
		Session acp.SessionId   `json:"sessionId"`
		State   *childState     `json:"state"`
		Call    acp.ToolCallId  `json:"toolCallId"`
		Name    string          `json:"name"`
		Status  string          `json:"status"`
		Title   string          `json:"title"`
		Output  json.RawMessage `json:"rawOutput"`
		Content json.RawMessage `json:"content"`
		Meta    struct {
			Codex struct {
				Thread struct {
					Type string `json:"type"`
				} `json:"threadStatus"`
			} `json:"codex"`
			Terminal json.RawMessage `json:"terminal_info"`
			Delta    *struct {
				Data string `json:"data"`
			} `json:"terminal_output_delta"`
			Exit *exit `json:"terminal_exit"`
		} `json:"_meta"`
	} `json:"update"`
}

type childState struct {
	State      string `json:"state"`
	StopReason string `json:"stopReason"`
	Error      *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// exit is how a command ended. Status is set when codex-acp gave no more than that.
type exit struct {
	Code   *int    `json:"exit_code"`
	Signal *string `json:"signal"`
	status string
}

func (j *jobs) read(update acpclient.Update) []agentrun.Job {
	var l line
	if nested(update) || json.Unmarshal(update.Raw, &l) != nil {
		return nil
	}
	u := l.Update
	switch u.Kind {
	case "session_info_update":
		if kind := u.Meta.Codex.Thread.Type; kind != "" {
			if kind == "active" && !j.active {
				j.turns++
			}
			j.active = kind == "active"
		}
	case "tool_call":
		// codex-acp shows a command that searches, reads or lists files without a terminal.
		if j.active && (u.Name == "exec_command" || u.Meta.Terminal != nil) {
			j.commands = made(j.commands)
			j.commands[u.Call] = &command{title: u.Title, turn: j.turns}
		}
	case "tool_call_update":
		c := j.commands[u.Call]
		if c == nil {
			return nil
		}
		end, piece, whole := u.Meta.Exit, "", ""
		if u.Meta.Delta != nil {
			piece = u.Meta.Delta.Data
		}
		// When a turn starts, codex-acp forgets each command's terminal, and then ends it by the status alone.
		// The end of a search or a list has its output in the place of the exit code.
		if end == nil && (u.Status == "completed" || u.Status == "failed") {
			end = &exit{}
			if json.Unmarshal(u.Output, end) != nil && json.Unmarshal(u.Output, &whole) == nil {
				end.status = u.Status
			}
		}
		if end == nil {
			c.output.add(piece)
			return nil
		}
		// An end with output has the whole of it.
		if whole = cmp.Or(whole, piece, text(u.Content)); whole != "" {
			c.output = output{}
			c.output.add(whole)
		}
		delete(j.commands, u.Call)
		// Codex gives the code -1 to a command that it ended itself, as at a person's stop.
		stopped := end.Code != nil && *end.Code == -1
		if !stopped && (!j.active || j.turns > c.turn) {
			return []agentrun.Job{{ID: "job:" + string(u.Call), Name: "command `" + c.title + "`", Blocks: said(c.result(*end))}}
		}
	case "subagent_update":
		return j.subagent(update.SessionID, u.Session, u.Title, u.State)
	}
	return nil
}

// nested says whether an update came on the session of a subagent, whose ID codex-acp makes out of the
// agent's own and the one of the subagent's thread. Such a session also has the states of the subagent's own
// subagents.
func nested(update acpclient.Update) bool {
	return strings.Contains(string(update.SessionID), ":subagent:")
}

func made[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return make(map[K]V)
	}
	return m
}

func (j *jobs) subagent(agent, session acp.SessionId, title string, state *childState) []agentrun.Job {
	j.children = made(j.children)
	c := j.children[session]
	if c == nil {
		c = &child{}
		j.children[session] = c
	}
	c.title = cmp.Or(title, c.title)
	switch {
	case state == nil:
	case state.State == "running":
		if !c.running && j.active {
			c.running, c.began = true, time.Now()
			c.since = cmp.Or(c.since, c.began)
		}
	case c.running:
		c.running = false
		thread := string(session[strings.LastIndexByte(string(session), ':')+1:])
		job := agentrun.Job{ID: fmt.Sprintf("job:%s#%d", session, c.began.UnixMilli()), Name: "subagent " + thread}
		if c.title != "" {
			job.Name = fmt.Sprintf("subagent %q (%s)", c.title, thread)
		}
		if state.StopReason == "cancelled" {
			job.Quiet = true
			return []agentrun.Job{job}
		}
		c.ends++
		how, since, ends := state.StopReason, c.since, c.ends
		if state.Error != nil {
			how += ": " + state.Error.Message
		}
		job.Untold = func() []acp.ContentBlock {
			if j.knows(string(agent), thread, since, ends) {
				return nil
			}
			// wait_agent gives no text itself, as list_agents does, and some models let it wait for an hour.
			return said(fmt.Sprintf("Your background %s ended (%s). If you do not see its result yet, it comes to you "+
				"after your next tool call: call wait_agent with timeout_ms 10000 first.", job.Name, how))
		}
		return []agentrun.Job{job}
	}
	return nil
}

func said(text string) []acp.ContentBlock { return []acp.ContentBlock{acp.TextBlock(text)} }

func text(content json.RawMessage) string {
	var blocks []struct {
		Text    string `json:"text"`
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(content, &blocks)
	var texts []string
	for _, block := range blocks {
		texts = append(texts, cmp.Or(block.Text, block.Content.Text))
	}
	return strings.Join(texts, "\n")
}

func (c *command) result(end exit) string {
	how := " with no exit code"
	switch {
	case end.Signal != nil:
		how = " by the signal " + *end.Signal
	case end.Code != nil:
		how = " with exit code " + strconv.Itoa(*end.Code)
	case end.status == "failed":
		how = ", and failed"
	case end.status != "":
		how = ""
	}
	how = fmt.Sprintf("Your background command `%s` ended%s.", c.title, how)
	switch kept := c.output.keep(); {
	case kept == "":
		return how + " It wrote no output."
	case c.output.cut:
		return fmt.Sprintf("%s\n\nThe last %d bytes of its output:\n\n%s", how, keptOutput, kept)
	default:
		return how + "\n\nIts output:\n\n" + kept
	}
}
