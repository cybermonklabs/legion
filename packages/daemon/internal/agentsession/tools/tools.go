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
)

// Tool is one tool as the model is offered it, and where it runs.
type Tool struct {
	Name, Description string
	Schema            json.RawMessage
	Placement         event.Placement
	// Deadline is how long a call may run before the executor kills it, when its arguments name
	// none.
	Deadline time.Duration
	// EndsTurn marks a tool whose result ends the turn once every result of its step is in.
	EndsTurn bool
	// Run does a compiled-in tool's work in the driver; a built-in tool has none. A refusal the
	// model should read is a result with isError, and an error is the session's failure.
	Run func(ctx context.Context, args json.RawMessage) (event.CallToolResult, error)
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
)

// builtin is every built-in tool, in the order a request offers them: the order is fixed so a
// window's tool list, which a provider caches with the prompt, does not change between requests.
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
		Description: "Writes a whole file, making its directories, and replaces what the file held.",
		Schema: schema(`{"path":{"type":"string","description":"The file, absolute or relative to the workspace."},`+
			`"content":{"type":"string","description":"The file's whole new content."}}`, "path", "content")},
	{Name: Edit, Placement: event.PlacementExecutor, Deadline: 2 * time.Minute,
		Description: "Replaces text in a file: old_string must occur exactly once, or every occurrence is replaced when replace_all is true.",
		Schema: schema(`{"path":{"type":"string","description":"The file, absolute or relative to the workspace."},`+
			`"old_string":{"type":"string","description":"The exact text to replace."},`+
			`"new_string":{"type":"string","description":"The text to put in its place."},`+
			`"replace_all":{"type":"boolean","description":"Replace every occurrence of old_string."}}`, "path", "old_string", "new_string")},
	{Name: ApplyPatch, Placement: event.PlacementExecutor, Deadline: 2 * time.Minute,
		Description: "Applies a patch in the apply_patch format: *** Begin Patch, then *** Add File, *** Delete File or *** Update File " +
			"(with an optional *** Move to) sections, each update's hunks starting with @@ and holding context ( ), removed (-) and added (+) lines, " +
			"then *** End Patch. Every section is checked before any file is written, so a patch with a section that does not apply changes nothing.",
		Schema: schema(`{"input":{"type":"string","description":"The whole patch."}}`, "input")},
	{Name: Task, Placement: event.PlacementDriver,
		Description: "Starts a subagent: a session of its own that works on the task and ends with a final message, which wakes this session. " +
			"It returns the child's session id at once. Its tools are a subset of this session's.",
		Schema: schema(`{"agent":{"type":"string","description":"The agent definition the child runs. Required for a fresh subagent; omit when fork is true."},`+
			`"task":{"type":"string","description":"Everything the child needs to know to do its work."},`+
			`"tools":{"type":"array","items":{"type":"string"},"description":"The tools the child may call, each one this session holds; this session's when omitted."},`+
			`"fork":{"type":"boolean","description":"Start the subagent from this conversation, with this session's agent, prompt and window, instead of a fresh one. It shares this session's prompt cache."},`+
			`"detached":{"type":"boolean","description":"Keep the child running when this session closes."}}`, "task")},
	{Name: Notes, Placement: event.PlacementDriver,
		Description: "Saves the whole new text of your notes document, your working memory. It survives compaction: after one, its latest text opens the next context window.",
		Schema:      schema(`{"text":{"type":"string","description":"The document's whole new text."}}`, "text")},
	{Name: History, Placement: event.PlacementDriver,
		Description: "Reads this session's log by range, including inherited events and events on abandoned branches, " +
			"or a call's exact output by chunk (call_id with from_chunk and to_chunk, 64 KiB a chunk). Compaction removes nothing from the log.",
		Schema: schema(`{"from_seq":{"type":"integer","minimum":1},"to_seq":{"type":"integer","minimum":1},` +
			`"call_id":{"type":"string"},"from_chunk":{"type":"integer","minimum":0},"to_chunk":{"type":"integer","minimum":1}}`)},
}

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
// and its name is no other tool's.
func NewRegistry(extra ...Tool) (*Registry, error) {
	r := &Registry{tools: slices.Clone(builtin)}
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
// session's own log and working memory, so every session holds them, whatever its definition
// lists; only an overlay's bound takes them away.
func (r *Registry) Allowed(defined []string, bounds ...[]string) []string {
	out := []string{}
	for _, t := range r.tools {
		name := t.Name
		listed := func(names []string) bool {
			return names == nil || slices.Contains(names, name) || (name == ApplyPatch && slices.Contains(names, Edit))
		}
		if !listed(defined) && !sessionOwn(name) {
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

// sessionOwn reports whether name is a tool of the session's own log, which every session holds.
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

// check decodes args into a built-in tool's argument type, refusing a key the tool does not take
// or a required one missing, and returns the call's deadline. A compiled-in tool's arguments need
// only be a JSON object: its Run reads them.
func check(t Tool, args json.RawMessage) (time.Duration, error) {
	if t.Run != nil {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(args, &object); err != nil {
			return 0, fmt.Errorf("the arguments are no JSON object: %w", err)
		}
		// null decodes into a map with no error and leaves it nil.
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
		_, err := checkTask(args)
		return 0, err
	case Notes:
		_, err := decode[notesArgs](args)
		return 0, err
	case History:
		_, err := decode[historyArgs](args)
		return 0, err
	}
	return t.Deadline, nil
}

// required is implemented by an argument type whose fields the model must give.
type required interface{ missing() string }

func decode[T required](args json.RawMessage) (T, error) {
	v, err := decodeArgs[T](args)
	if err != nil {
		return v, err
	}
	return v, checkRequired(v)
}

func decodeArgs[T any](args json.RawMessage) (T, error) {
	var v T
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, fmt.Errorf("the arguments do not fit the tool: %w", err)
	}
	return v, nil
}

func checkRequired(v required) error {
	if name := v.missing(); name != "" {
		return fmt.Errorf("the arguments miss %s", name)
	}
	return nil
}
