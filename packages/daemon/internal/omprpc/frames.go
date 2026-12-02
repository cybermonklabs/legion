package omprpc

import (
	"bytes"
	"encoding/json"
	"strings"
)

// The frames are the pinned Oh My Pi's RPC wire as packages/coding-agent/src/modes/rpc/rpc-types.ts
// and wire/rpc-wire.schema.json define it at v18.18.6-sami.20261201-121057: each type below holds
// the members of its frame the engine and its tests read, and encoding/json drops every other
// member, so a frame that grows a member still decodes.

// Response is the frame that answers one command (`type: "response"`): the command's id and name,
// whether it succeeded, the error and its machine-readable code when it did not, and its data.
type Response struct {
	ID      string          `json:"id"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Code    string          `json:"code"`
	Data    json.RawMessage `json:"data"`
}

// Ready is the frame Oh My Pi writes once its stdin is read (RpcReadyFrame): the protocol version
// it speaks and the largest line it writes.
type Ready struct {
	ProtocolVersion int `json:"protocolVersion"`
	MaxFrameBytes   int `json:"maxFrameBytes"`
}

// State is the part of get_state's answer (RpcSessionState) the engine reads: the session's model,
// its thinking level, its id and file, whether it streams, how many messages it holds, and the
// tools the agent offers the model (dumpTools).
type State struct {
	Model         *Model     `json:"model"`
	ThinkingLevel string     `json:"thinkingLevel"`
	SessionID     string     `json:"sessionId"`
	SessionFile   string     `json:"sessionFile"`
	IsStreaming   bool       `json:"isStreaming"`
	MessageCount  int        `json:"messageCount"`
	DumpTools     []ToolInfo `json:"dumpTools"`
}

// Model is the part of a model descriptor the engine reads: its id and provider, which make the
// `<provider>/<model>` prices are keyed by, its API, its base URL and its output limit
// (maxTokens), which the routes set to the answer's output bound.
type Model struct {
	ID        string `json:"id"`
	Provider  string `json:"provider"`
	API       string `json:"api"`
	BaseURL   string `json:"baseUrl"`
	MaxTokens int    `json:"maxTokens"`
}

// ToolInfo is one tool get_state lists (dumpTools): its name, description and parameters.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// HostTool is one tool the host offers through set_host_tools (RpcHostToolDefinition): its name,
// label, description, parameters (a JSON schema) and load mode.
type HostTool struct {
	Name        string          `json:"name"`
	Label       string          `json:"label,omitempty"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	LoadMode    string          `json:"loadMode,omitempty"`
}

// LoadEssential is the load mode that keeps a host tool among the tools every model call carries
// (ToolLoadMode "essential"); a host tool that names none is "discoverable" (essential-tools.ts).
const LoadEssential = "essential"

// HostToolCall is Oh My Pi asking the host to run one of its tools (RpcHostToolCallRequest): the
// call's id, which the host's host_tool_result names, the model's tool-call id, the tool and the
// arguments the model gave it.
type HostToolCall struct {
	ID         string          `json:"id"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Arguments  json.RawMessage `json:"arguments"`
}

// HostToolCancel is Oh My Pi withdrawing a host tool call it is still waiting on
// (RpcHostToolCancelRequest): TargetID is the call's id. Oh My Pi has already recorded the call as
// aborted, and reads no result for it.
type HostToolCancel struct {
	ID       string `json:"id"`
	TargetID string `json:"targetId"`
}

// PromptResult is the one frame that ends a prompt's work (RpcPromptResultFrame): the prompt's id,
// how its work ended (completed, aborted or error) and, for an error, why.
type PromptResult struct {
	ID             string       `json:"id"`
	AgentInvoked   bool         `json:"agentInvoked"`
	Status         string       `json:"status"`
	Error          *PromptError `json:"error"`
	SessionSettled bool         `json:"sessionSettled"`
}

// The statuses of a prompt_result (RpcPromptStatus).
const (
	PromptCompleted = "completed"
	PromptAborted   = "aborted"
	PromptFailed    = "error"
)

// PromptError is why a prompt's work failed (RpcPromptError): the provider's message, the provider
// and model, the HTTP status, whether a later try may pass, and the code where one applies
// (cost_cap, session_busy, cyber_policy).
type PromptError struct {
	Message    string `json:"message"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	HTTPStatus int    `json:"httpStatus"`
	Retryable  bool   `json:"retryable"`
	Code       string `json:"code"`
}

// MessageEvent is a message_start, message_update or message_end frame: the message as it stands.
type MessageEvent struct {
	MessageID string  `json:"messageId"`
	Message   Message `json:"message"`
}

// Message is the part of a transcript message (AgentMessage) the engine reads: its role and
// content; for an assistant message the API, provider and model that wrote it, what it used and
// why it stopped; for a tool result the call it answers, whether it is an error, and whether Oh My
// Pi wrote it itself for a call it never ran (Details).
type Message struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	API          string          `json:"api"`
	Provider     string          `json:"provider"`
	Model        string          `json:"model"`
	Usage        *Usage          `json:"usage"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	IsError      bool            `json:"isError"`
	Details      Details         `json:"details"`
}

// The roles, stop reasons and block types the engine reads (StopReason in wire/content.ts).
const (
	RoleUser       = "user"
	RoleAssistant  = "assistant"
	RoleToolResult = "toolResult"
	StopLength     = "length"
	StopError      = "error"
	BlockText      = "text"
	BlockToolCall  = "toolCall"
)

// Usage is an assistant message's token counts (Usage in wire/content.ts).
type Usage struct {
	Input           int64 `json:"input"`
	Output          int64 `json:"output"`
	CacheRead       int64 `json:"cacheRead"`
	CacheWrite      int64 `json:"cacheWrite"`
	TotalTokens     int64 `json:"totalTokens"`
	ReasoningTokens int64 `json:"reasoningTokens"`
}

// Entry is the part of a session entry (SessionEntry, session/session-manager.ts at the pin) the
// engine reads: its id, its type and when it was written (an RFC 3339 time), and for a model_usage
// entry (ModelUsageEntry, EntryModelUsage), which Oh My Pi writes for a model call no assistant
// message reports, such as the `auto` thinking classifier's (PurposeAutoThinking), what the call
// was for and the provider, model and tokens of that call.
type Entry struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Purpose   string `json:"purpose"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Usage     *Usage `json:"usage"`
}

// The entry type and the purpose of the `auto` thinking classifier's calls (appendModelUsage in
// session/session-manager.ts and classifyDifficulty in auto-thinking/classifier.ts at the pin).
const (
	EntryModelUsage     = "model_usage"
	PurposeAutoThinking = "auto-thinking"
)

// ThinkingLevelChanged is a thinking_level_changed event (ThinkingLevelChangedEvent in
// wire/events.ts at the pin): the level in force now and the level the session is configured at,
// AutoThinking where Oh My Pi picks a level for each prompt.
type ThinkingLevelChanged struct {
	ThinkingLevel string `json:"thinkingLevel"`
	Configured    string `json:"configured"`
}

// AutoThinking is the configured thinking level under which Oh My Pi's classifier picks each
// prompt's level (AUTO_THINKING at the pin).
const AutoThinking = "auto"

// ToolExecutionEnd is a tool_execution_end event (ToolExecutionEndEvent in wire/events.ts at the
// pin): the model's id of the call that ended. Oh My Pi writes it for each call as it makes the
// call's result (emitToolResult, packages/agent/src/agent-loop.ts at the pin), its own refusal of a
// call's arguments included, while it writes the results' message_ends in the order of the
// message's calls, each only once every call before it has a result (flushResultMessages there).
type ToolExecutionEnd struct {
	ToolCallID string `json:"toolCallId"`
}

// Details is the part of a tool result's details the engine reads: whether Oh My Pi wrote the
// result itself for a tool call it never ran, which it marks `__synthetic: true` beside the source
// that names why (packages/agent/src/agent-loop.ts at the pin): each complete call of a model call
// that ended in error (assistant_stop_error), was aborted (assistant_stop_aborted) or was cut at
// its output limit (assistant_stop_length), and each call it skipped (assistant_stop_skipped,
// interrupt_skipped); and whether it is Oh My Pi's own refusal of the call's arguments, which it
// writes for a call whose arguments fail the tool's schema or are no JSON, with `isError: true` and
// the refusal as `error` and no `__synthetic` (agent-loop.ts's executeToolCall at the pin, on its
// record's validationErrorMessage), and hands no such call to the host. A result the host answered
// as an error, and one of a call aborted before it ran, carry empty details there. Each tool
// shapes its own details as it likes, so details of any other shape decode as none of this
// (UnmarshalJSON), and no tool's details fail the decode of a frame or of a session's messages.
type Details struct {
	Synthetic bool `json:"__synthetic"`
	// ArgumentsRefused is set for details that hold `isError: true` and a string `error`.
	ArgumentsRefused bool `json:"-"`
}

// UnmarshalJSON reads raw as a tool result's details: an object whose __synthetic is a boolean sets
// Synthetic to it, one whose isError is true beside a string error sets ArgumentsRefused, and
// anything else leaves both false.
func (d *Details) UnmarshalJSON(raw []byte) error {
	var read struct {
		Synthetic bool    `json:"__synthetic"`
		IsError   bool    `json:"isError"`
		Error     *string `json:"error"`
	}
	if json.Unmarshal(raw, &read) == nil {
		*d = Details{Synthetic: read.Synthetic, ArgumentsRefused: read.IsError && read.Error != nil}
	}
	return nil
}

// Block is one content block of a message: its type, and the members of a text, thinking or tool
// call block.
type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Blocks are the message's content blocks. A user message whose content is a plain string is one
// text block of it; content that is neither is no blocks.
func (m Message) Blocks() []Block {
	if bytes.HasPrefix(bytes.TrimLeft(m.Content, " \t\r\n"), []byte{'"'}) {
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			return []Block{{Type: BlockText, Text: text}}
		}
		return nil
	}
	var blocks []Block
	if json.Unmarshal(m.Content, &blocks) != nil {
		return nil
	}
	return blocks
}

// Text is the message's text blocks joined, each on a line of its own.
func (m Message) Text() string {
	var texts []string
	for _, block := range m.Blocks() {
		if block.Type == BlockText {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// hostDisconnected is the error Oh My Pi gives every host tool call still pending as its RPC
// client goes away, its stdin at its end (runRpcMode's end, rpc-mode.ts at the pin).
const hostDisconnected = "RPC client disconnected before host tool execution completed"

// Withdrawn says whether the message is a tool result Oh My Pi wrote itself for a host tool call
// it withdrew before the host answered it, which holds nothing the host's tool answered: an error
// result `Host tool "<name>" was aborted`, at an abort (RpcHostToolBridge's requestExecution,
// modes/rpc/host-tools.ts at the pin), or hostDisconnected.
func (m Message) Withdrawn() bool {
	if m.Role != RoleToolResult || !m.IsError {
		return false
	}
	text := strings.TrimSpace(m.Text())
	return text == `Host tool "`+m.ToolName+`" was aborted` || text == hostDisconnected
}

// abortedBeforeRun opens the result Oh My Pi writes for a call of a batch that an abort reached
// before the call started, with empty details (createToolSignalAbortedResult, agent-loop.ts at
// the pin): such a call is never handed to the host.
const abortedBeforeRun = "Tool was not executed because the run was aborted"

// NotHandedOver says whether the message is a tool result Oh My Pi wrote itself for a call it never
// handed to the host (no host_tool_call): one it marks its own (Details.Synthetic), its refusal of
// the call's arguments (Details.ArgumentsRefused), and the result of a call an abort reached before
// it started (abortedBeforeRun). A withdrawn call (Withdrawn) is no such call: Oh My Pi withdraws
// one it handed over, except where the abort came before requestExecution sent it, which only the
// last calls of a run cut off meet.
func (m Message) NotHandedOver() bool {
	if m.Role != RoleToolResult || !m.IsError {
		return false
	}
	return m.Details.Synthetic || m.Details.ArgumentsRefused || strings.HasPrefix(strings.TrimSpace(m.Text()), abortedBeforeRun)
}

// Notice is a notice frame: a level, a message and the part of Oh My Pi it came from.
type Notice struct {
	Level   string `json:"level"`
	Message string `json:"message"`
	Source  string `json:"source"`
}

// UIRequest is an extension_ui_request frame: its id and method. A dialog (Dialog) waits for an
// extension_ui_response; every other method only shows something.
type UIRequest struct {
	ID     string `json:"id"`
	Method string `json:"method"`
}

// Dialog says whether the request waits for the host's answer: select, confirm, input, editor and
// ask do (RpcExtensionUIRequest).
func (r UIRequest) Dialog() bool {
	switch r.Method {
	case "select", "confirm", "input", "editor", "ask":
		return true
	}
	return false
}

// Frame is one frame Oh My Pi wrote that is no response and no ready frame: its type and the
// whole frame, which Decode reads into the type's own Go value.
type Frame struct {
	Type string
	Raw  json.RawMessage
}

// Decode reads the frame into v.
func (f Frame) Decode(v any) error { return json.Unmarshal(f.Raw, v) }

// Frame types the engine reads.
const (
	TypeHostToolCall   = "host_tool_call"
	TypeHostToolCancel = "host_tool_cancel"
	TypePromptResult   = "prompt_result"
	TypeUIRequest      = "extension_ui_request"
	TypeNotice         = "notice"
	TypeMessageStart   = "message_start"
	TypeMessageEnd     = "message_end"
	// TypeThinkingLevelChanged is the session event of a new thinking level: under `auto` Oh My Pi
	// writes one, configured "auto", as each prompt's classifier settles its level
	// (ModelControls.#resolveAutoThinkingLevel at the pin).
	TypeThinkingLevelChanged = "thinking_level_changed"
	// TypeToolExecutionEnd is the session event of a tool call's end, which Oh My Pi writes as it
	// makes the call's result, before the result's message_end (ToolExecutionEnd).
	TypeToolExecutionEnd = "tool_execution_end"
	// TypeAbortAnswered is no frame of Oh My Pi's: the client puts one into Events at the place Oh
	// My Pi's answer to an abort came (Abort), after every frame Oh My Pi wrote before that answer,
	// so a reader that reads Events to it has read each of them.
	TypeAbortAnswered = "omprpc.abort_answered"
	typeResponse      = "response"
	typeReady         = "ready"
	// typeChunk is one line of a frame Oh My Pi writes in parts under protocol 2 (reassemble).
	typeChunk = "rpc_chunk"
)

// known are the types of every frame the pin writes to its stdout: the session events (RpcAgentEvent
// in wire/events.ts) and every other output frame (wire/frames.ts, wire/state.ts and rpc-types.ts's
// extension UI request). A frame of any other type is logged and dropped.
var known = map[string]bool{
	// Session events.
	"agent_start": true, "agent_end": true, "turn_start": true, "turn_end": true,
	TypeMessageStart: true, "message_update": true, TypeMessageEnd: true,
	"tool_execution_start": true, "tool_execution_update": true, "tool_stream_update": true, TypeToolExecutionEnd: true,
	"auto_compaction_start": true, "auto_compaction_end": true, "manual_compaction_start": true, "manual_compaction_end": true,
	"auto_retry_start": true, "auto_retry_end": true, "cache_warming_start": true, "cache_warming_end": true,
	"retry_fallback_applied": true, "retry_fallback_succeeded": true, "model_changed": true, "config_warnings_changed": true,
	"advisor_cost_changed": true, "advisor_yielded": true, "ttsr_triggered": true, "todo_reminder": true, "todo_auto_clear": true,
	"irc_message": true, TypeNotice: true, TypeThinkingLevelChanged: true, "goal_updated": true, "queue_update": true,
	"user_wait_start": true, "user_wait_end": true,
	// Every other output frame.
	"available_commands_update": true, "btw_delta": true, "btw_record": true, "command_output": true, "config_update": true,
	"dictation_end": true, "dictation_state": true, "dictation_transcript": true, "extension_error": true,
	TypeUIRequest: true, TypeHostToolCall: true, TypeHostToolCancel: true, "host_uri_cancel": true,
	"host_uri_request": true, "live_end": true, "live_levels": true, "live_phase": true, "live_transcript": true,
	TypePromptResult: true, "rpc_frame_error": true, "session_info_update": true, "session_settled": true,
	"subagent_event": true, "subagent_lifecycle": true, "subagent_progress": true,
}
