package codex

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

const keptOutput = 8000

type jobs struct {
	active   bool
	turns    int
	commands map[acp.ToolCallId]*command
	children map[acp.SessionId]*child
	knows    func(agent, thread string, since time.Time, ends int) bool
	inside   map[acp.SessionId][]agentrun.Job
	heard    func(agent string, ended []agentrun.Job) map[string]bool
	wrote    func(agent, call string) string
	ended    []agentrun.Job
	died     bool
	lost     []agentrun.Job
}

type command struct {
	title  string
	turn   int
	owner  acp.SessionId
	output output
}

func (c *command) name() string { return "command `" + c.title + "`" + of(c.owner) }

func (c *command) job(call acp.ToolCallId) agentrun.Job {
	return agentrun.Job{ID: jobID(string(call)), Name: c.name()}
}

func of(owner acp.SessionId) string {
	if owner == "" {
		return ""
	}
	return " of the subagent " + thread(owner)
}

func jobID(call string) string { return "job:" + call }

func (j *jobs) outlasts(c *command) bool {
	if c.owner != "" {
		return !j.works(c.owner)
	}
	return !j.active || j.turns > c.turn
}

func (j *jobs) works(session acp.SessionId) bool {
	c := j.children[session]
	return c != nil && c.running
}

func (j *jobs) busy() bool {
	for _, c := range j.children {
		if c.running {
			return true
		}
	}
	return j.active
}

type child struct {
	title   string
	owner   acp.SessionId
	running bool
	since   time.Time
	began   time.Time
	ends    int
}

func (c *child) job(session acp.SessionId) agentrun.Job {
	job := agentrun.Job{ID: fmt.Sprintf("job:%s#%d", session, c.began.UnixMilli()), Name: "subagent " + thread(session)}
	if c.title != "" {
		job.Name = fmt.Sprintf("subagent %q (%s)", c.title, thread(session))
	}
	job.Name += of(c.owner)
	return job
}

func thread(session acp.SessionId) string {
	return string(session[strings.LastIndexByte(string(session), ':')+1:])
}

func (j *jobs) background() []agentrun.Job {
	if j.died {
		return slices.Concat(j.lost, j.ended)
	}
	return j.run(j.outlasts)
}

func (j *jobs) run(counts func(*command) bool) []agentrun.Job {
	var all []agentrun.Job
	for call, c := range j.commands {
		if counts(c) {
			all = append(all, c.job(call))
		}
	}
	for session, c := range j.children {
		if c.running && !j.works(c.owner) {
			all = append(all, c.job(session))
		}
	}
	slices.SortFunc(all, func(a, b agentrun.Job) int { return strings.Compare(a.ID, b.ID) })
	return all
}

func (j *jobs) over(session acp.SessionId) {
	inside := j.inside[session]
	delete(j.inside, session)
	if len(inside) == 0 {
		return
	}
	heard := j.heard(thread(session), inside)
	for _, job := range inside {
		known := heard[job.ID]
		if job.Untold != nil {
			job.Blocks, job.Untold = job.Untold(), nil
			known = job.Blocks == nil
		}
		if !known {
			j.ended = append(j.ended, job)
		}
	}
}

func (j *jobs) die() {
	for _, session := range slices.Sorted(maps.Keys(j.inside)) {
		j.over(session)
	}
	j.lost = append(j.lost, j.run(func(*command) bool { return true })...)
	j.died, j.commands = true, nil
	for session, c := range j.children {
		j.children[session] = &child{title: c.title, owner: c.owner}
	}
}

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

type exit struct {
	Code   *int    `json:"exit_code"`
	Signal *string `json:"signal"`
	status string
}

func (j *jobs) read(update acpclient.Update) []agentrun.Job {
	var l line
	if json.Unmarshal(update.Raw, &l) != nil {
		return nil
	}
	u := l.Update
	var owner acp.SessionId
	if nested(update) {
		owner = update.SessionID
	}
	switch u.Kind {
	case "session_info_update":
		if kind := u.Meta.Codex.Thread.Type; kind != "" && owner == "" {
			if kind == "active" && !j.active {
				j.turns++
			}
			if j.active = kind == "active"; !j.active {
				j.over(update.SessionID)
			}
		}
	case "tool_call":
		if j.busy() && (u.Name == "exec_command" || u.Meta.Terminal != nil) {
			j.commands = made(j.commands)
			j.commands[u.Call] = &command{title: u.Title, turn: j.turns, owner: owner}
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
		if u.Status == "failed" && end.Code == nil && end.Signal == nil && end.status == "" {
			return nil
		}
		if whole = cmp.Or(whole, piece, text(u.Content)); whole != "" {
			c.output = output{}
			c.output.add(whole)
		}
		delete(j.commands, u.Call)
		if end.Code != nil && *end.Code == -1 {
			return nil
		}
		job := c.job(u.Call)
		if c.owner != "" {
			if wrote := j.wrote(thread(c.owner), string(u.Call)); wrote != "" {
				c.output = output{}
				c.output.add(wrote)
			}
		}
		job.Blocks = said(c.result(*end))
		if j.outlasts(c) {
			return []agentrun.Job{job}
		}
		j.inside = made(j.inside)
		j.inside[update.SessionID] = append(j.inside[update.SessionID], job)
	case "subagent_update":
		return j.subagent(update.SessionID, owner, u.Session, u.Title, u.State)
	}
	return nil
}

func nested(update acpclient.Update) bool {
	return strings.Contains(string(update.SessionID), ":subagent:")
}

func made[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return make(map[K]V)
	}
	return m
}

func (j *jobs) subagent(agent, owner, session acp.SessionId, title string, state *childState) []agentrun.Job {
	j.children = made(j.children)
	c := j.children[session]
	if c == nil {
		c = &child{owner: owner}
		j.children[session] = c
	}
	c.title = cmp.Or(title, c.title)
	switch {
	case state == nil:
	case state.State == "running":
		if !c.running && j.busy() {
			c.running, c.began = true, time.Now()
			c.since = cmp.Or(c.since, c.began)
		}
	case c.running && state.State == "unknown":
		j.die()
	case c.running:
		c.running = false
		j.over(session)
		job := c.job(session)
		if state.StopReason == "cancelled" {
			if j.works(owner) {
				return nil
			}
			job.Quiet = true
			return []agentrun.Job{job}
		}
		c.ends++
		how, since, ends := state.StopReason, c.since, c.ends
		if state.Error != nil {
			how += ": " + state.Error.Message
		}
		if owner != "" {
			job.Blocks = said(fmt.Sprintf("Your background %s ended (%s). Codex gives its result to that subagent, and "+
				"does not wake it: if you need the result, send that subagent a message that asks for it.", job.Name, how))
			if !j.works(owner) {
				return []agentrun.Job{job}
			}
			tells := job.Blocks
			job.Untold = func() []acp.ContentBlock {
				if j.knows(thread(owner), thread(session), since, ends) {
					return nil
				}
				return tells
			}
			j.inside = made(j.inside)
			j.inside[owner] = append(j.inside[owner], job)
			return nil
		}
		job.Untold = func() []acp.ContentBlock {
			if j.knows(string(agent), thread(session), since, ends) {
				return nil
			}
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
	how = fmt.Sprintf("Your background %s ended%s.", c.name(), how)
	switch kept := c.output.keep(); {
	case kept == "":
		return how + " It wrote no output."
	case c.output.cut:
		return fmt.Sprintf("%s\n\nThe last %d bytes of its output:\n\n%s", how, keptOutput, kept)
	default:
		return how + "\n\nIts output:\n\n" + kept
	}
}
