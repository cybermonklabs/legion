package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/google/uuid"
)

// Call is the tool call a tool event's hooks are about.
type Call struct {
	// Name is the tool's harness name: a built-in tool's, an MCP tool's model name, or a binding
	// tool's.
	Name string
	// Args are the call's arguments as its tool_planned holds them.
	Args json.RawMessage
	// ID is the tool_planned call id.
	ID string
	// Result is the call's CallToolResult as its tool_result stores it, on PostToolUse.
	Result json.RawMessage
	// Server is an MCP tool's server as its configuration names it. Empty, it is read from the
	// model name, where characters outside [A-Za-z0-9_-] have become _.
	Server string
}

// InputCtx is what a hook's input says about the session and the point it runs at.
type InputCtx struct {
	// Session is the session the hook runs for, Root the root of its tree, and Parent its parent
	// when it is a child.
	Session, Root uuid.UUID
	Parent        *uuid.UUID
	// Agent is the session's agent definition, by name.
	Agent string
	// Turn is the turn the hook runs in, 0 for none.
	Turn int
	// Tools are the session's tools by their harness names, given to PreToolUse hooks.
	Tools []string
	// Cwd is the session's workspace directory.
	Cwd string
	// Source is how a SessionStart began its window: startup, resume or compact.
	Source string
	// LastMessage is the text of the final reply a Stop hook runs after.
	LastMessage string
	// Call is the call of a tool event.
	Call *Call
	// ToolEnv is the workspace tool environment as data, never the hook process environment.
	ToolEnv map[string]string
}

// hookInput is the JSON a hook reads on stdin: Claude Code's common fields and its events' own
// (https://code.claude.com/docs/en/hooks.md#common-input-fields and each event's input section),
// Codex's turn_id, and the harness's legion_tools. There is no transcript_path: the harness keeps
// no transcript file.
type hookInput struct {
	SessionID            string             `json:"session_id"`
	AgentID              string             `json:"agent_id,omitempty"`
	AgentType            string             `json:"agent_type,omitempty"`
	Cwd                  string             `json:"cwd"`
	HookEventName        Event              `json:"hook_event_name"`
	PermissionMode       string             `json:"permission_mode"`
	TurnID               string             `json:"turn_id,omitempty"`
	ToolName             string             `json:"tool_name,omitempty"`
	ToolInput            json.RawMessage    `json:"tool_input,omitempty"`
	ToolUseID            string             `json:"tool_use_id,omitempty"`
	ToolResponse         json.RawMessage    `json:"tool_response,omitempty"`
	MCPServer            *mcpServerRef      `json:"mcp_server,omitempty"`
	StopHookActive       *bool              `json:"stop_hook_active,omitempty"`
	LastAssistantMessage *string            `json:"last_assistant_message,omitempty"`
	Source               string             `json:"source,omitempty"`
	LegionTools          *[]string          `json:"legion_tools,omitempty"`
	LegionToolEnv        *map[string]string `json:"legion_tool_env,omitempty"`
}

type mcpServerRef struct {
	Name string `json:"name"`
}

// Input is the JSON a hook of event ev reads on stdin. session_id is the root's id, as Claude Code
// gives a subagent's hooks its main session's, and agent_id is a child's own id. stop_hook_active
// is always false: a turn's Stop hooks run once, at its first final reply.
func Input(ev Event, c InputCtx) []byte {
	in := hookInput{
		SessionID:      c.Root.String(),
		AgentType:      c.Agent,
		Cwd:            c.Cwd,
		HookEventName:  ev,
		PermissionMode: "default",
	}
	if c.Parent != nil {
		in.AgentID = c.Session.String()
	}
	if c.Turn > 0 {
		in.TurnID = c.Session.String() + ":" + strconv.Itoa(c.Turn)
	}
	switch ev {
	case PreToolUse, PostToolUse:
		if c.Call != nil {
			in.ToolName = HookName(c.Call.Name)
			in.ToolInput = ToolInput(c.Call.Name, c.Call.Args)
			in.ToolUseID = c.Call.ID
			if c.ToolEnv != nil {
				in.LegionToolEnv = &c.ToolEnv
			}
			server, ok := c.Call.Server, c.Call.Server != ""
			if !ok {
				server, ok = mcpServer(c.Call.Name)
			}
			if ok {
				in.MCPServer = &mcpServerRef{Name: server}
			}
			if ev == PostToolUse {
				in.ToolResponse = validJSON(c.Call.Result)
			}
		}
		if ev == PreToolUse {
			tools := c.Tools
			if tools == nil {
				tools = []string{}
			}
			in.LegionTools = &tools
		}
	case Stop:
		active, last := false, c.LastMessage
		in.StopHookActive, in.LastAssistantMessage = &active, &last
	case SessionStart:
		in.Source = c.Source
	}
	// Every raw field is JSON that decoded once (ToolInput, validJSON), so encoding cannot fail.
	out, _ := marshalJSON(in)
	return out
}

// validJSON is raw encoded again by marshalJSON when it is JSON, raw as one JSON string when it is
// not, and null when empty.
func validJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	v, err := decodeJSON(raw)
	if err != nil {
		quoted, _ := marshalJSON(string(raw))
		return quoted
	}
	out, _ := marshalJSON(v)
	return out
}

// decodeJSON decodes raw, keeping each number's digits (json.Number).
func decodeJSON(raw json.RawMessage) (any, error) {
	if !json.Valid(raw) {
		return nil, errors.New("not JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	return v, dec.Decode(&v)
}

// marshalJSON is json.Marshal without its escapes of <, > and &: Claude Code writes a hook's input
// with JSON.stringify, which keeps them, and a guard that reads its stdin as text (grep '> */etc/')
// would not match `\u003e`. A value that held such escapes when it came in is decoded and encoded
// again here, so none reaches a hook.
func marshalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
