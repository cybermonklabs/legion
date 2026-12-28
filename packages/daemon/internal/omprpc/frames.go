package omprpc

import (
	"bytes"
	"encoding/json"
	"strings"
)

type Response struct {
	ID      string          `json:"id"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Code    string          `json:"code"`
	Data    json.RawMessage `json:"data"`
}

type Ready struct {
	ProtocolVersion int `json:"protocolVersion"`
	MaxFrameBytes   int `json:"maxFrameBytes"`
}

type State struct {
	Model         *Model     `json:"model"`
	ThinkingLevel string     `json:"thinkingLevel"`
	SessionID     string     `json:"sessionId"`
	SessionFile   string     `json:"sessionFile"`
	IsStreaming   bool       `json:"isStreaming"`
	MessageCount  int        `json:"messageCount"`
	DumpTools     []ToolInfo `json:"dumpTools"`
}

type Model struct {
	ID        string `json:"id"`
	Provider  string `json:"provider"`
	API       string `json:"api"`
	BaseURL   string `json:"baseUrl"`
	MaxTokens int    `json:"maxTokens"`
}

type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type HostTool struct {
	Name        string          `json:"name"`
	Label       string          `json:"label,omitempty"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	LoadMode    string          `json:"loadMode,omitempty"`
}

const LoadEssential = "essential"

type HostToolCall struct {
	ID         string          `json:"id"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Arguments  json.RawMessage `json:"arguments"`
}

type HostToolCancel struct {
	ID       string `json:"id"`
	TargetID string `json:"targetId"`
}

type PromptResult struct {
	ID             string       `json:"id"`
	AgentInvoked   bool         `json:"agentInvoked"`
	Status         string       `json:"status"`
	Error          *PromptError `json:"error"`
	SessionSettled bool         `json:"sessionSettled"`
}

const (
	PromptCompleted = "completed"
	PromptAborted   = "aborted"
	PromptFailed    = "error"
)

type PromptError struct {
	Message    string `json:"message"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	HTTPStatus int    `json:"httpStatus"`
	Retryable  bool   `json:"retryable"`
	Code       string `json:"code"`
}

type MessageEvent struct {
	MessageID string  `json:"messageId"`
	Message   Message `json:"message"`
}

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

const (
	RoleUser       = "user"
	RoleAssistant  = "assistant"
	RoleToolResult = "toolResult"
	StopLength     = "length"
	StopError      = "error"
	BlockText      = "text"
	BlockToolCall  = "toolCall"
)

type Usage struct {
	Input           int64 `json:"input"`
	Output          int64 `json:"output"`
	CacheRead       int64 `json:"cacheRead"`
	CacheWrite      int64 `json:"cacheWrite"`
	TotalTokens     int64 `json:"totalTokens"`
	ReasoningTokens int64 `json:"reasoningTokens"`
}

type Entry struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Purpose   string `json:"purpose"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Usage     *Usage `json:"usage"`
}

const (
	EntryModelUsage     = "model_usage"
	PurposeAutoThinking = "auto-thinking"
)

type ThinkingLevelChanged struct {
	ThinkingLevel string `json:"thinkingLevel"`
	Configured    string `json:"configured"`
}

const AutoThinking = "auto"

type ToolExecutionEnd struct {
	ToolCallID string `json:"toolCallId"`
}

type Details struct {
	ArgumentsRefused bool `json:"-"`
}

func (d *Details) UnmarshalJSON(raw []byte) error {
	var read struct {
		IsError bool    `json:"isError"`
		Error   *string `json:"error"`
	}
	if json.Unmarshal(raw, &read) == nil {
		*d = Details{ArgumentsRefused: read.IsError && read.Error != nil}
	}
	return nil
}

type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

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

func (m Message) Text() string {
	var texts []string
	for _, block := range m.Blocks() {
		if block.Type == BlockText {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}

type Notice struct {
	Level   string `json:"level"`
	Message string `json:"message"`
	Source  string `json:"source"`
}

type UIRequest struct {
	ID     string `json:"id"`
	Method string `json:"method"`
}

func (r UIRequest) Dialog() bool {
	switch r.Method {
	case "select", "confirm", "input", "editor", "ask", "form":
		return true
	}
	return false
}

type Frame struct {
	Type string
	Raw  json.RawMessage
}

func (f Frame) Decode(v any) error { return json.Unmarshal(f.Raw, v) }

const (
	TypeHostToolCall         = "host_tool_call"
	TypeHostToolCancel       = "host_tool_cancel"
	TypePromptResult         = "prompt_result"
	TypeUIRequest            = "extension_ui_request"
	TypeNotice               = "notice"
	TypeMessageStart         = "message_start"
	TypeMessageEnd           = "message_end"
	TypeThinkingLevelChanged = "thinking_level_changed"
	TypeToolExecutionEnd     = "tool_execution_end"
	TypeAbortAnswered        = "omprpc.abort_answered"
	typeResponse             = "response"
	typeReady                = "ready"
	typeChunk                = "rpc_chunk"
)

var known = map[string]bool{
	"agent_start": true, "agent_end": true, "turn_start": true, "turn_end": true,
	TypeMessageStart: true, "message_update": true, TypeMessageEnd: true,
	"tool_execution_start": true, "tool_execution_update": true, "tool_stream_update": true, TypeToolExecutionEnd: true,
	"auto_compaction_start": true, "auto_compaction_end": true, "manual_compaction_start": true, "manual_compaction_end": true,
	"auto_retry_start": true, "auto_retry_end": true, "cache_warming_start": true, "cache_warming_end": true,
	"retry_fallback_applied": true, "retry_fallback_succeeded": true, "model_changed": true, "config_warnings_changed": true,
	"advisor_cost_changed": true, "advisor_yielded": true, "ttsr_triggered": true, "todo_reminder": true, "todo_auto_clear": true,
	"irc_message": true, TypeNotice: true, TypeThinkingLevelChanged: true, "goal_updated": true, "queue_update": true,
	"user_wait_start": true, "user_wait_end": true,
	"available_commands_update": true, "btw_delta": true, "btw_record": true, "command_output": true, "config_update": true,
	"dictation_end": true, "dictation_state": true, "dictation_transcript": true, "extension_error": true,
	TypeUIRequest: true, TypeHostToolCall: true, TypeHostToolCancel: true, "host_uri_cancel": true,
	"host_uri_request": true, "live_end": true, "live_levels": true, "live_phase": true, "live_transcript": true,
	TypePromptResult: true, "rpc_frame_error": true, "session_info_update": true, "session_settled": true,
	"subagent_event": true, "subagent_lifecycle": true, "subagent_progress": true,
}
