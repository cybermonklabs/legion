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

type Tool struct {
	Name, Description string
	Schema            json.RawMessage
	Placement         event.Placement
	Deadline          time.Duration
	EndsTurn          bool
	Run               func(ctx context.Context, args json.RawMessage) (event.CallToolResult, error)
}

const (
	Bash       = "bash"
	Read       = filetool.Read
	Write      = filetool.Write
	Edit       = filetool.Edit
	ApplyPatch = filetool.ApplyPatch
	Task       = "task"
	Notes      = "notes"
	History    = "history"
	SendResult = "send_result"
)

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
		Description: "Starts a subagent: a session of its own that works on the task. It returns the child's session id at once. The child sends you its results with send_result; you hear nothing when its turn ends. Its tools are a subset of this session's.",
		Schema: schema(`{"agent":{"type":"string","description":"The agent definition the child runs."},`+
			`"task":{"type":"string","description":"Everything the child needs to know to do its work."},`+
			`"tools":{"type":"array","items":{"type":"string"},"description":"The tools the child may call, each one this session holds; this session's when omitted."}}`, "agent", "task")},
	{Name: SendResult, Placement: event.PlacementDriver,
		Description: "Sends a result to the session that started you (your parent). Your parent hears only what you send with this tool; nothing reaches it when your turn ends. Call it when you have a result your parent needs. You may call it more than once.",
		Schema:      schema(`{"text":{"type":"string"}}`, "text")},
	{Name: Notes, Placement: event.PlacementDriver,
		Description: "Saves the whole new text of your notes document, your working memory. It survives compaction: after one, its latest text opens the next context window.",
		Schema:      schema(`{"text":{"type":"string","description":"The document's whole new text."}}`, "text")},
	{Name: History, Placement: event.PlacementDriver,
		Description: "Reads this session's log by range: the events from from_seq to to_seq, or a call's exact output by chunk " +
			"(call_id with from_chunk and to_chunk, 64 KiB a chunk). Compaction removes nothing from the log.",
		Schema: schema(`{"from_seq":{"type":"integer","minimum":1},"to_seq":{"type":"integer","minimum":1},` +
			`"call_id":{"type":"string"},"from_chunk":{"type":"integer","minimum":0},"to_chunk":{"type":"integer","minimum":1}}`)},
}

func schema(properties string, required ...string) json.RawMessage {
	req, _ := json.Marshal(append([]string{}, required...))
	return json.RawMessage(`{"type":"object","properties":` + properties + `,"required":` + string(req) + `,"additionalProperties":false}`)
}

type Registry struct {
	tools []Tool
}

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
		if t.Deadline <= 0 {
			t.Deadline = DefaultCompiledDeadline
		}
		r.tools = append(r.tools, t)
	}
	return r, nil
}

func (r *Registry) Lookup(name string) (Tool, bool) {
	for _, t := range r.tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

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

func sessionOwn(name string) bool { return name == History || name == Notes || name == SendResult }

func Narrow(parent, requested []string) ([]string, error) {
	if requested == nil {
		out := slices.Clone(parent)
		if !slices.Contains(out, SendResult) {
			out = append(out, SendResult)
		}
		return out, nil
	}
	out := []string{}
	for _, name := range requested {
		if name != SendResult && !slices.Contains(parent, name) {
			return nil, fmt.Errorf("this session cannot give a child the tool %q, which it does not hold itself", name)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for _, name := range []string{History, Notes, SendResult} {
		if (name == SendResult || slices.Contains(parent, name)) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func (r *Registry) Specs(names []string) []agentloop.ToolSpec {
	var out []agentloop.ToolSpec
	for _, t := range r.tools {
		if slices.Contains(names, t.Name) {
			out = append(out, agentloop.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.Schema})
		}
	}
	return out
}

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
	case SendResult:
		_, err := toolargs.Decode[sendResultArgs](args)
		return 0, err
	case Notes:
		_, err := toolargs.Decode[notesArgs](args)
		return 0, err
	case History:
		_, err := toolargs.Decode[historyArgs](args)
		return 0, err
	}
	return t.Deadline, nil
}
