package codex

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

// keptOutput is how much of the end of a job's output its result keeps, in bytes.
const keptOutput = 8000

// stoppedSubagent begins what the model gets, before the next prompt, about a subagent that a stop ended.
const stoppedSubagent = "The stop ended your background subagent "

// jobs reads, out of codex-acp's updates, the background jobs that end after the turn that started
// them: a command that runs on in its terminal, and a subagent that works on. Codex then starts no
// turn.
//
// A turn is the time in which codex-acp says that the thread is active, which it says before the
// answer to the prompt. A job counts only if it started in a turn, so the replay of an old
// conversation, which has no active thread, gives no result. It ended after its turn if the thread is
// no longer active, or is active in a later turn.
//
// About a command that ended, Codex tells the model at its next step only that it can collect the output.
// But it gives the model the end of a subagent itself: during a turn with the model's next step, and else
// with the next turn. It drops that when a person stops the turn, and starts no turn when the turn ends
// before that step. So the end of a subagent during a turn is unread until the model begins something new,
// and what is unread at the end of the turn gives its result then. An empty answer begins nothing. But Codex
// reports the tokens after each answer, and the second report after the end is of an answer that had it.
//
// A person's stop also ends each subagent (codex-acp 2.18.0 on ACP version 1) and the command that the model
// waits for, maybe only after the turn. These start no turn.
//
// With its first version of subagents, Codex tells the model only the first end of each one. With the
// second, it tells each end, and codex-acp then shows a message from the subagent to the agent.
type jobs struct {
	active   bool
	turns    int
	message  string
	commands map[acp.ToolCallId]*command
	children map[acp.SessionId]*child
	unread   [2][]agentrun.Job // Before the first report of tokens after the end, and after it.
}

type command struct {
	title  string
	turn   int
	output output
}

// child is a subagent, whose updates come on a session of its own, as codex-acp sends them to a
// client that declares the capability subagents.
type child struct {
	title   string
	task    string
	running bool
	turn    int
	ends    int
	tells   bool
	message string
	said    output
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
		Kind      string          `json:"sessionUpdate"`
		Session   acp.SessionId   `json:"sessionId"`
		State     *childState     `json:"state"`
		Call      acp.ToolCallId  `json:"toolCallId"`
		Status    string          `json:"status"`
		Title     string          `json:"title"`
		Output    json.RawMessage `json:"rawOutput"`
		Content   json.RawMessage `json:"content"`
		Message   string          `json:"messageId"`
		Sender    acp.SessionId   `json:"senderSessionId"`
		Recipient acp.SessionId   `json:"recipientSessionId"`
		Meta      struct {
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

type exit struct {
	Code   *int    `json:"exit_code"`
	Signal *string `json:"signal"`
}

func (j *jobs) nested(update acpclient.Update) bool {
	_, known := j.children[update.SessionID]
	return known
}

func (j *jobs) read(update acpclient.Update) []agentrun.Job {
	var l line
	if json.Unmarshal(update.Raw, &l) != nil {
		return nil
	}
	u := l.Update
	if c := j.children[update.SessionID]; c != nil {
		switch u.Kind {
		case "agent_message_chunk":
			c.say(u.Message, u.Content)
		case "subagent_update":
			j.child(u.Session)
		}
		return nil
	}
	switch u.Kind {
	case "session_info_update":
		switch active := u.Meta.Codex.Thread.Type == "active"; {
		case u.Meta.Codex.Thread.Type == "":
		case active && !j.active:
			j.turns++
			j.active = true
		case !active:
			unread := append(j.unread[1], j.unread[0]...)
			j.active, j.unread = false, [2][]agentrun.Job{}
			return unread
		}
	case "agent_message_chunk", "agent_thought_chunk":
		// codex-acp's own warnings have no messageId.
		if u.Message != "" && u.Message != j.message {
			j.message, j.unread = u.Message, [2][]agentrun.Job{}
		}
	case "tool_call":
		j.unread = [2][]agentrun.Job{}
		if u.Meta.Terminal != nil && j.active {
			j.commands = made(j.commands)
			j.commands[u.Call] = &command{title: u.Title, turn: j.turns}
		}
	case "tool_call_update":
		c := j.commands[u.Call]
		if c == nil {
			return nil
		}
		end, piece := u.Meta.Exit, ""
		if u.Meta.Delta != nil {
			piece = u.Meta.Delta.Data
		}
		// When a turn starts, codex-acp forgets each command's terminal, and then ends it by the status alone.
		if end == nil && (u.Status == "completed" || u.Status == "failed") {
			end = &exit{}
			_ = json.Unmarshal(u.Output, end)
		}
		if end == nil {
			c.output.add(piece)
			return nil
		}
		// An end with output has the whole of it.
		if whole := cmp.Or(piece, text(u.Content)); whole != "" {
			c.output = output{}
			c.output.add(whole)
		}
		delete(j.commands, u.Call)
		// Codex gives the code -1 to a command that it ended itself, as at a person's stop.
		stopped := end.Code != nil && *end.Code == -1
		if !stopped && (!j.active || j.turns > c.turn) {
			return result("job:"+string(u.Call), c.result(*end))
		}
	case "usage_update":
		j.unread = [2][]agentrun.Job{1: j.unread[0]}
	case "subagent_update":
		return j.subagent(u.Session, u.Title, u.State)
	case "session_message":
		if c := j.children[u.Recipient]; c != nil && c.task == "" {
			c.task = text(u.Content)
		}
		if c := j.children[u.Sender]; c != nil {
			c.tells = true
		}
	}
	return nil
}

func made[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return make(map[K]V)
	}
	return m
}

func (j *jobs) child(session acp.SessionId) *child {
	j.children = made(j.children)
	if j.children[session] == nil {
		j.children[session] = &child{}
	}
	return j.children[session]
}

func (j *jobs) subagent(session acp.SessionId, title string, state *childState) []agentrun.Job {
	c := j.child(session)
	c.title = cmp.Or(title, c.title)
	switch {
	case state == nil:
	case state.State == "running":
		if !c.running && j.active {
			c.running, c.turn, c.message, c.said = true, j.turns, "", output{}
		}
	case c.running:
		c.running = false
		// A person's stop also cancels each subagent. Codex does not count that as an end, and says nothing
		// about it to the model.
		stopped := state.StopReason == "cancelled"
		said := stoppedSubagent + c.name(session) + ", so it does not run any more and gives no result." + c.about()
		if !stopped {
			c.ends++
			said = c.result(session, *state)
		}
		ended := result("job:"+string(session)+"#"+cmp.Or(c.message, strconv.Itoa(c.ends)), said)
		ended[0].Quiet = stopped
		if !j.active || !stopped && c.ends > 1 && !c.tells && j.turns > c.turn {
			return ended
		}
		j.unread[0] = append(j.unread[0], ended...)
	}
	return nil
}

func (c *child) say(message string, content json.RawMessage) {
	if message != c.message {
		c.message, c.said = message, output{}
	}
	var block struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &block) == nil {
		c.said.add(block.Text)
	}
}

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

func result(id, text string) []agentrun.Job {
	return []agentrun.Job{{ID: id, Blocks: []acp.ContentBlock{acp.TextBlock(text)}}}
}

func (c *command) result(end exit) string {
	how := "with no exit code"
	switch {
	case end.Signal != nil:
		how = "by the signal " + *end.Signal
	case end.Code != nil:
		how = "with exit code " + strconv.Itoa(*end.Code)
	}
	said := fmt.Sprintf("Your background command `%s` ended %s.", c.title, how)
	return said + told(&c.output, "It wrote no output.", "Its output")
}

// name gives what the model knows this subagent by: the ID of its thread, which codex-acp puts after the
// agent's own, and with the second version of subagents the name that the model gave it, as codex-acp shows it.
func (c *child) name(session acp.SessionId) string {
	thread := string(session[strings.LastIndexByte(string(session), ':')+1:])
	if c.title == "" {
		return thread
	}
	return fmt.Sprintf("%q (%s)", c.title, thread)
}

func (c *child) about() string {
	if c.task == "" {
		return ""
	}
	return " Its task: " + c.task
}

func (c *child) result(session acp.SessionId, end childState) string {
	said := fmt.Sprintf("Your background subagent %s ended (%s", c.name(session), end.StopReason)
	if end.Error != nil {
		said += ": " + end.Error.Message
	}
	return said + ")." + c.about() + told(&c.said, "It sent no message.", "Its last message")
}

func told(o *output, nothing, name string) string {
	kept := o.keep()
	switch {
	case kept == "":
		return " " + nothing
	case o.cut:
		return fmt.Sprintf("\n\nThe last %d bytes of %s:\n\n%s", keptOutput, strings.ToLower(name[:1])+name[1:], kept)
	default:
		return "\n\n" + name + ":\n\n" + kept
	}
}
