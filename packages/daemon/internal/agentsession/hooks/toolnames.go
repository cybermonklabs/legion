package hooks

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// hookTool is how hooks see one of the harness's built-in tools: by Claude Code's name for it, so
// matchers written for Claude Code (Bash, Edit|Write) work, with its arguments under Claude Code's
// field names.
type hookTool struct {
	// name is the tool_name hooks get.
	name string
	// aliases are further names a matcher matches the tool by: Codex matches apply_patch by Edit
	// and Write (https://github.com/openai/codex/blob/0519eb6b04800c9cecbb94c262f9bb3e9b0c9b51/codex-rs/hooks/src/lib.rs#L46-L61).
	aliases []string
	// rename maps a harness argument to its tool_input field; an argument it does not name keeps
	// its own name.
	rename map[string]string
	// msTimeout converts the harness's timeout in seconds to Claude Code's in milliseconds.
	msTimeout bool
	// fields are the tool_input fields of Claude Code's tool
	// (https://code.claude.com/docs/en/hooks.md#pretooluse-input), which every required argument
	// of the harness's tool lands in.
	fields []string
}

// builtinTools are the built-in tools of the harness's registry by their harness names. A tool
// not here (an MCP tool, a Legion binding tool) goes to hooks by its own name with its arguments
// as given.
var builtinTools = map[string]hookTool{
	"bash":        {name: "Bash", msTimeout: true, fields: []string{"command", "timeout"}},
	"read":        {name: "Read", rename: map[string]string{"path": "file_path"}, fields: []string{"file_path", "offset", "limit"}},
	"write":       {name: "Write", rename: map[string]string{"path": "file_path"}, fields: []string{"file_path", "content"}},
	"edit":        {name: "Edit", rename: map[string]string{"path": "file_path"}, fields: []string{"file_path", "old_string", "new_string", "replace_all"}},
	"apply_patch": {name: "apply_patch", aliases: []string{"Edit", "Write"}, rename: map[string]string{"input": "patch"}, fields: []string{"patch"}},
	"task":        {name: "Agent", rename: map[string]string{"agent": "subagent_type", "task": "prompt"}, fields: []string{"description", "prompt", "subagent_type"}},
	"notes":       {name: "legion_notes"},
	"history":     {name: "legion_history"},
}

// BuiltinTools is the harness name of every built-in tool, sorted.
func BuiltinTools() []string {
	return slices.Sorted(maps.Keys(builtinTools))
}

// HookName is the tool_name hooks get for the harness tool named tool.
func HookName(tool string) string {
	if t, ok := builtinTools[tool]; ok {
		return t.name
	}
	return tool
}

// matchNames is every name a matcher can match the harness tool named tool by: its own, the one
// hooks get, and its aliases. An MCP tool goes by its model name alone, so a bare name such as
// Bash never matches one.
func matchNames(tool string) []string {
	t, ok := builtinTools[tool]
	if !ok {
		return []string{tool}
	}
	names := append([]string{tool}, t.aliases...)
	if t.name != tool {
		names = append(names, t.name)
	}
	return names
}

// mcpPrefix starts the model name of every MCP tool: mcp__<server>__<tool>.
const mcpPrefix = "mcp__"

// mcpServer is the server an MCP tool's model name names, and false for any other tool.
func mcpServer(tool string) (string, bool) {
	rest, ok := strings.CutPrefix(tool, mcpPrefix)
	if !ok {
		return "", false
	}
	server, _, ok := strings.Cut(rest, "__")
	return server, ok && server != ""
}

// ToolInput is the tool_input hooks get for a call of the harness tool named tool with args: the
// built-in tools' arguments under Claude Code's names, a bash timeout in milliseconds as Claude
// Code's Bash takes it, and every other tool's arguments as given, each encoded again by
// marshalJSON. Arguments that are no JSON go as one JSON string.
func ToolInput(tool string, args json.RawMessage) json.RawMessage {
	v, err := decodeJSON(args)
	if err != nil {
		quoted, _ := marshalJSON(string(args))
		return quoted
	}
	if object, ok := v.(map[string]any); ok {
		if t, ok := builtinTools[tool]; ok {
			v = t.hookArgs(object)
		}
	}
	// v came from decodeJSON, so it encodes.
	out, _ := marshalJSON(v)
	return out
}

// hookArgs is a built-in tool's arguments as its tool_input holds them.
func (t hookTool) hookArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		if renamed, ok := t.rename[k]; ok {
			k = renamed
		}
		out[k] = v
	}
	if seconds, ok := out["timeout"].(json.Number); ok && t.msTimeout {
		if s, err := seconds.Float64(); err == nil {
			out["timeout"] = int64(s * 1000)
		}
	}
	return out
}
