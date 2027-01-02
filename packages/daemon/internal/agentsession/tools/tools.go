// Package tools holds the harness's tools: the built-in ones and any compiled-in Go tool a driver
// adds, in one Registry. The workspace tools run as the tool user: a held child of
// legion-toolwrap execs bash or runs the built-in file tool itself. The log tools (task, notes
// and history) and every compiled-in tool run in the driver, which holds the session's log.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolargs"
)

// Tool is one tool as the model is offered it, and where it runs. MessageTurn says which calls of a
// compiled-in tool a message turn may run: only reads and searches, such as a Dispatch read or a
// `gh` read, may return true. A tool without it runs in no message turn.
type Tool struct {
	Name, Description string
	Schema            json.RawMessage
	Placement         event.Placement
	Deadline          time.Duration
	EndsTurn          bool
	Run               func(ctx context.Context, args json.RawMessage) (event.CallToolResult, error)
	MessageTurn       func(args json.RawMessage) bool
}

// The built-in tools' names.
const (
	Bash       = "bash"
	Read       = filetool.Read
	Write      = filetool.Write
	Edit       = filetool.Edit
	ApplyPatch = filetool.ApplyPatch
	Task       = "task"
	Notes      = "notes"
	History    = "history"
	Reply      = "reply"
)

// DefaultCompiledDeadline is the deadline of a compiled-in tool that sets none: its call holds the
// session's loop while it runs, so it is bounded as Codex bounds an MCP tool call by default.
const DefaultCompiledDeadline = 60 * time.Second

var builtin = []Tool{
	{Name: Bash, Placement: event.PlacementExecutor, Deadline: 300 * time.Second,
		Description: "Runs a bash command in the workspace and returns its output (standard output and standard error together) and exit status. " +
			"A command that runs past its timeout is killed with its process group.",
		Schema: schema(`{"command":{"type":"string","description":"The command, run with bash -c."},`+
			`"timeout":{"type":"integer","minimum":1,"maximum":3600,"description":"Seconds before the command is killed; 300 when omitted."}}`, "command")},
	{Name: Read, Placement: event.PlacementExecutor, Deadline: 2 * time.Minute,
		Description: "Reads a file of the workspace, each line with its number, or lists a directory. Offset and limit select lines.",
		Schema: schema(`{"path":{"type":"string","description":"The file or directory, absolute or relative to the workspace."},`+
			`"offset":{"type":"integer","minimum":1,"description":"The first line to read; 1 when omitted."},`+
			`"limit":{"type":"integer","minimum":1,"description":"The most lines to read; 2000 when omitted."}}`, "path")},
	{Name: Write, Placement: event.PlacementExecutor, Deadline: 2 * time.Minute,
		Description: "Writes a whole file, making its directories. For an existing file, use read or a successful change from an earlier reply. Do not overwrite the same file twice in one reply.",
		Schema: schema(`{"path":{"type":"string","description":"The file, absolute or relative to the workspace."},`+
			`"content":{"type":"string","description":"The file's whole new content."}}`, "path", "content")},
	{Name: Edit, Placement: event.PlacementExecutor, Deadline: 2 * time.Minute,
		Description: "Replaces exact text in a file you have read or changed. old_string must occur once unless replace_all is true. Re-read if someone else changes the file.",
		Schema: schema(`{"path":{"type":"string","description":"The file, absolute or relative to the workspace."},`+
			`"old_string":{"type":"string","description":"The exact text to replace."},`+
			`"new_string":{"type":"string","description":"The text to put in its place."},`+
			`"replace_all":{"type":"boolean","description":"Replace every occurrence of old_string."}}`, "path", "old_string", "new_string")},
	{Name: ApplyPatch, Placement: event.PlacementExecutor, Deadline: 2 * time.Minute,
		Description: "Applies a patch in the apply_patch format: *** Begin Patch, then *** Add File, *** Delete File or *** Update File " +
			"(with an optional *** Move to) sections, each update's hunks starting with @@ and holding context ( ), removed (-) and added (+) lines, " +
			"then *** End Patch. Read an existing file unless this session already saw its current revision. Give each hunk unique context. " +
			"Every section is checked before any file is changed. If a later write fails, the result names any files already changed.",
		Schema: schema(`{"input":{"type":"string","description":"The whole patch."}}`, "input")},
	{Name: Task, Placement: event.PlacementDriver,
		Description: "Starts a subagent: a session of its own that works on the task and ends with a final message, which wakes this session. " +
			"It returns the child's session id at once. Its tools are a subset of this session's.",
		Schema: schema(`{"agent":{"type":"string","description":"The agent definition the child runs."},`+
			`"task":{"type":"string","description":"Everything the child needs to know to do its work."},`+
			`"tools":{"type":"array","items":{"type":"string"},"description":"The tools the child may call, each one this session holds; this session's when omitted."},`+
			`"detached":{"type":"boolean","description":"Keep the child running when this session closes."}}`, "agent", "task")},
	{Name: Notes, Placement: event.PlacementDriver,
		Description: "Saves the whole new text of your notes document, your working memory. It survives compaction: after one, its latest text opens the next context window.",
		Schema:      schema(`{"text":{"type":"string","description":"The document's whole new text."}}`, "text")},
	{Name: History, Placement: event.PlacementDriver,
		Description: "Reads this session's log by range: the events from from_seq to to_seq, or a call's exact output by chunk " +
			"(call_id with from_chunk and to_chunk, 64 KiB a chunk). Compaction removes nothing from the log.",
		Schema: schema(`{"from_seq":{"type":"integer","minimum":1},"to_seq":{"type":"integer","minimum":1},` +
			`"call_id":{"type":"string"},"from_chunk":{"type":"integer","minimum":0},"to_chunk":{"type":"integer","minimum":1}}`)},
}

var reply = Tool{Name: Reply, Placement: event.PlacementDriver, Deadline: DefaultCompiledDeadline,
	Description: "Replies to a message of this turn at the place it came from, its Dispatch thread or conversation, in your own name, " +
		"and nowhere else. When this turn holds more than one message you may answer, name the one this reply answers: " +
		"a reply that does not is refused with the list of them. Calling it again for the same message is safe: Dispatch keeps one answer.",
	Schema: schema(`{"body":{"type":"string","minLength":1,"description":"The reply's text."},`+
		`"message":{"type":"integer","minimum":1,"description":"The number of the message this reply answers, from the list a refused reply gives."}}`, "body")}

func schema(properties string, required ...string) json.RawMessage {
	req, _ := json.Marshal(append([]string{}, required...))
	return json.RawMessage(`{"type":"object","properties":` + properties + `,"required":` + string(req) + `,"additionalProperties":false}`)
}

// Registry is a driver's tools: the built-in ones, then the compiled-in tools it adds, in that
// order, which is the order a request offers them in.
type Registry struct {
	tools []Tool
}

// NewRegistry is the built-in tools and extra. An extra tool runs in the driver through its Run,
// and its name is no other tool's; one with no deadline gets DefaultCompiledDeadline.
func NewRegistry(extra ...Tool) (*Registry, error) { return newRegistry(builtin, extra) }

// NewReplyRegistry is NewRegistry with reply among the built-in tools, for a driver with message
// turns: the session runs its calls (Replier), which go only to an origin that the turn's messages
// grant. Like history and notes, every session of such a driver holds it.
func NewReplyRegistry(extra ...Tool) (*Registry, error) {
	return newRegistry(append(slices.Clone(builtin), reply), extra)
}

func newRegistry(base, extra []Tool) (*Registry, error) {
	r := &Registry{tools: slices.Clone(base)}
	for _, t := range extra {
		switch {
		case t.Name == "":
			return nil, fmt.Errorf("a compiled-in tool has no name")
		case t.Run == nil || t.Placement != event.PlacementDriver:
			return nil, fmt.Errorf("compiled-in tool %q: it runs in the driver, through its Run", t.Name)
		case !json.Valid(t.Schema):
			return nil, fmt.Errorf("compiled-in tool %q: its schema is no JSON", t.Name)
		}
		if _, taken := r.Lookup(t.Name); taken {
			return nil, fmt.Errorf("compiled-in tool %q: another tool has that name", t.Name)
		}
		if t.Deadline <= 0 {
			t.Deadline = DefaultCompiledDeadline
		}
		r.tools = append(r.tools, t)
	}
	return r, nil
}

// Lookup finds a tool by name.
func (r *Registry) Lookup(name string) (Tool, bool) {
	for _, t := range r.tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// Allowed is the tools a session may call: those its definition lists (every one when the
// definition sets no list), within each bound a configuration overlay sets (nil bounds nothing).
// Holding edit brings apply_patch, the same change in another format. History and notes are the
// session's own log and working memory, and reply answers the session's own messages, so every
// session holds them, whatever its definition lists; only an overlay's bound takes them away.
func (r *Registry) Allowed(defined []string, bounds ...[]string) []string {
	out := []string{}
	for _, t := range r.tools {
		name := t.Name
		listed := func(names []string) bool {
			return names == nil || slices.Contains(names, name) || (name == ApplyPatch && slices.Contains(names, Edit))
		}
		if !listed(defined) && !sessionOwn(name) && name != Reply {
			continue
		}
		bounded := true
		for _, b := range bounds {
			bounded = bounded && listed(b)
		}
		if bounded {
			out = append(out, name)
		}
	}
	return out
}

func sessionOwn(name string) bool { return name == History || name == Notes }

// Narrow is a child's tools: those it asks for, each of which its parent holds, or the parent's
// own when it asks for none, and always the history and notes tools its parent holds. A child
// never holds a tool its parent lacks.
func Narrow(parent, requested []string) ([]string, error) {
	if requested == nil {
		return slices.Clone(parent), nil
	}
	out := []string{}
	for _, name := range requested {
		if !slices.Contains(parent, name) {
			return nil, fmt.Errorf("this session cannot give a child the tool %q, which it does not hold itself", name)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for _, name := range parent {
		if sessionOwn(name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

// Specs is the named tools as a request offers them, in the registry's order.
func (r *Registry) Specs(names []string) []agentloop.ToolSpec {
	var out []agentloop.ToolSpec
	for _, t := range r.tools {
		if slices.Contains(names, t.Name) {
			out = append(out, agentloop.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.Schema})
		}
	}
	return out
}

// Plan is the tool_planned body of a call the model made, recorded before it runs, and the problem
// that keeps it from running: a tool the session does not hold, or arguments the tool refuses. A
// call with a problem is placed in the driver, which answers it with the problem as an error
// result rather than run it. Arguments that are no JSON are recorded as one JSON string.
func (r *Registry) Plan(callID, name string, args json.RawMessage, allowed []string) (event.ToolPlanned, error) {
	planned := event.ToolPlanned{CallID: callID, Name: name, Args: args, Placement: event.PlacementDriver}
	switch {
	case len(bytes.TrimSpace(args)) == 0:
		planned.Args = json.RawMessage("{}")
	case !json.Valid(args):
		quoted, _ := json.Marshal(string(args))
		planned.Args = quoted
		return planned, fmt.Errorf("%s: the arguments are no JSON", name)
	}
	t, ok := r.Lookup(name)
	if !ok || !slices.Contains(allowed, name) {
		return planned, fmt.Errorf("this session has no tool %q", name)
	}
	deadline, err := check(t, planned.Args)
	if err != nil {
		return planned, fmt.Errorf("%s: %w", name, err)
	}
	planned.Placement = t.Placement
	planned.DeadlineMS = deadline.Milliseconds()
	planned.EndsTurn = t.EndsTurn
	return planned, nil
}

func check(t Tool, args json.RawMessage) (time.Duration, error) {
	if t.Run != nil {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(args, &object); err != nil {
			return 0, fmt.Errorf("the arguments are no JSON object: %w", err)
		}
		if object == nil {
			return 0, fmt.Errorf("the arguments are null, not a JSON object")
		}
		return t.Deadline, nil
	}
	switch t.Name {
	case Bash:
		a, err := checkBash(args)
		if err != nil {
			return 0, err
		}
		if a.Timeout > 0 {
			return time.Duration(a.Timeout) * time.Second, nil
		}
	case Read, Write, Edit, ApplyPatch:
		return t.Deadline, filetool.Check(t.Name, args)
	case Task:
		_, err := toolargs.Decode[taskArgs](args)
		return 0, err
	case Notes:
		_, err := toolargs.Decode[notesArgs](args)
		return 0, err
	case History:
		_, err := toolargs.Decode[historyArgs](args)
		return 0, err
	case Reply:
		_, err := toolargs.Decode[ReplyArgs](args)
		return t.Deadline, err
	}
	return t.Deadline, nil
}
