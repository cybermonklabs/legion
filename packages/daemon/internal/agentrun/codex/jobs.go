package codex

import (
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

// jobs reads, out of codex-acp's updates, the background jobs that end after the turn that started
// them: a command that runs on in its terminal, and a subagent that works on. Codex then starts no
// turn, and says nothing to the model.
//
// A turn is the time in which codex-acp says that the thread is active, which it says before the
// answer to the prompt. A job counts only if it started in a turn, so the replay of an old
// conversation, which has no active thread, gives no result. It ended after its turn if the thread is
// no longer active, or is active in a later turn.
type jobs struct {
	active   bool
	turns    int
	commands map[acp.ToolCallId]*command
	children map[acp.SessionId]*child
}

type command struct {
	title  string
	turn   int
	output output
}

// child is a subagent, whose updates come on a session of its own, as codex-acp sends them to a
// client that declares the capability subagents.
type child struct {
	task    string
	running bool
	turn    int
	ends    int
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
		Title     string          `json:"title"`
		Content   json.RawMessage `json:"content"`
		Message   string          `json:"messageId"`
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

func (j *jobs) read(update acpclient.Update) *agentrun.Job {
	var l line
	if json.Unmarshal(update.Raw, &l) != nil {
		return nil
	}
	u := l.Update
	if c := j.children[update.SessionID]; c != nil {
		if u.Kind == "agent_message_chunk" {
			c.say(u.Message, u.Content)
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
			j.active = false
		}
	case "tool_call":
		if u.Meta.Terminal != nil && j.active {
			j.commands = made(j.commands)
			j.commands[u.Call] = &command{title: u.Title, turn: j.turns}
		}
	case "tool_call_update":
		c := j.commands[u.Call]
		if c == nil {
			return nil
		}
		if u.Meta.Delta != nil {
			c.output.add(u.Meta.Delta.Data)
		}
		if u.Meta.Exit != nil {
			delete(j.commands, u.Call)
			if j.late(c.turn) {
				return result("job:"+string(u.Call), c.result(*u.Meta.Exit))
			}
		}
	case "subagent_update":
		return j.subagent(u.Session, u.State)
	case "session_message":
		if c := j.children[u.Recipient]; c != nil && c.task == "" {
			c.task = text(u.Content)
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

func (j *jobs) late(turn int) bool { return !j.active || j.turns > turn }

func (j *jobs) subagent(session acp.SessionId, state *childState) *agentrun.Job {
	if session == "" {
		return nil
	}
	j.children = made(j.children)
	c := j.children[session]
	if c == nil {
		c = &child{}
		j.children[session] = c
	}
	switch {
	case state == nil:
	case state.State == "running":
		if !c.running && j.active {
			c.running, c.turn, c.message, c.said = true, j.turns, "", output{}
		}
	case c.running:
		c.running = false
		if j.late(c.turn) {
			c.ends++
			id := "job:" + string(session)
			if c.ends > 1 {
				id += "#" + strconv.Itoa(c.ends)
			}
			return result(id, c.result(session, *state))
		}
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
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &blocks)
	var texts []string
	for _, block := range blocks {
		texts = append(texts, block.Text)
	}
	return strings.Join(texts, "\n")
}

func result(id, text string) *agentrun.Job {
	return &agentrun.Job{ID: id, Blocks: []acp.ContentBlock{acp.TextBlock(text)}}
}

func (c *command) result(end exit) string {
	how := "with no exit code"
	switch {
	case end.Signal != nil:
		how = "by the signal " + *end.Signal
	case end.Code != nil:
		how = "with exit code " + strconv.Itoa(*end.Code)
	}
	said := fmt.Sprintf("Your background command `%s` ended after your turn, %s.", c.title, how)
	return said + told(&c.output, "It wrote no output.", "Its output")
}

func (c *child) result(session acp.SessionId, end childState) string {
	said := fmt.Sprintf("Your background subagent %s ended after your turn (%s", session, end.StopReason)
	if end.Error != nil {
		said += ": " + end.Error.Message
	}
	said += ")."
	if c.task != "" {
		said += " Its task: " + c.task
	}
	return said + told(&c.said, "It sent no message.", "Its last message")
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
