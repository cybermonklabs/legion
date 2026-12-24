// Package requestcheck checks the history subset of provider requests that the harness emits.
// It checks the actual JSON sent by the SDK, not the harness's pre-serialization representation.
package requestcheck

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

type part struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	CallID       string          `json:"call_id"`
	ToolUseID    string          `json:"tool_use_id"`
	ToolCallID   string          `json:"tool_call_id"`
	Name         string          `json:"name"`
	Role         string          `json:"role"`
	Text         string          `json:"text"`
	Signature    string          `json:"signature"`
	Data         string          `json:"data"`
	Encrypted    string          `json:"encrypted_content"`
	Content      json.RawMessage `json:"content"`
	Input        json.RawMessage `json:"input"`
	Output       json.RawMessage `json:"output"`
	CacheControl json.RawMessage `json:"cache_control"`
	ToolCalls    []part          `json:"tool_calls"`
	Function     struct {
		Name string `json:"name"`
	} `json:"function"`
}

type request struct {
	Messages []part          `json:"messages"`
	System   json.RawMessage `json:"system"`
	Input    json.RawMessage `json:"input"`
	Tools    []part          `json:"tools"`
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// 64 is the harness's portable call ID cap (see the OpenAI-compatible endpoint's
// rejection in https://github.com/can1357/oh-my-pi/issues/15056), also used on
// Anthropic so a history can move between routes without renaming its pairs.
const MaxCallID = 64

func name(s string, maxLen int) error {
	if len(s) > maxLen || !identifier.MatchString(s) {
		return fmt.Errorf("tool name is not 1–%d ASCII letters, digits, underscores or hyphens", maxLen)
	}
	return nil
}

func tools(ts []part, maxLen int) error {
	for i, t := range ts {
		n := t.Name
		if t.Function.Name != "" {
			n = t.Function.Name
		}
		if err := name(n, maxLen); err != nil {
			return fmt.Errorf("tools[%d]: %w", i, err)
		}
	}
	return nil
}

type pairs struct{ seen, pending map[string]bool }

func (p *pairs) call(id string) error {
	if len(id) > MaxCallID || !identifier.MatchString(id) {
		return fmt.Errorf("invalid tool call id")
	}
	if p.seen[id] {
		return fmt.Errorf("duplicate tool call id %q", id)
	}
	if p.seen == nil {
		p.seen, p.pending = make(map[string]bool), make(map[string]bool)
	}
	p.seen[id], p.pending[id] = true, true
	return nil
}

func (p *pairs) result(id string) error {
	if !p.pending[id] {
		return fmt.Errorf("tool result %q has no unanswered call", id)
	}
	delete(p.pending, id)
	return nil
}

func blocks(data json.RawMessage) ([]part, error) {
	if len(data) == 0 || string(data) == "null" {
		return nil, nil
	}
	var text string
	if data[0] == '"' {
		if err := json.Unmarshal(data, &text); err != nil {
			return nil, err
		}
		return []part{{Type: "text", Text: text}}, nil
	}
	var out []part
	err := json.Unmarshal(data, &out)
	return out, err
}

func nonemptyText(b part) error {
	switch b.Type {
	case "text", "input_text", "output_text":
		if strings.TrimSpace(b.Text) == "" {
			return fmt.Errorf("empty text block")
		}
	}
	return nil
}

// AnthropicMessages checks client tool_use and tool_result blocks and signed assistant thinking.
// https://platform.claude.com/docs/en/agents-and-tools/tool-use/handle-tool-calls (results first,
// in the immediately following user message), /define-tools (tool names and object input),
// https://platform.claude.com/docs/en/build-with-claude/extended-thinking (signed prior thinking),
// https://platform.claude.com/docs/en/build-with-claude/prompt-caching (four breakpoints),
// and https://platform.claude.com/docs/en/api/messages/create (text minLength: 1).
func AnthropicMessages(data []byte) error {
	var req request
	if err := json.Unmarshal(data, &req); err != nil {
		return err
	}
	if err := tools(req.Tools, 128); err != nil {
		return err
	}
	system, err := blocks(req.System)
	if err != nil {
		return err
	}
	cache := 0
	for _, tool := range req.Tools {
		if err := countCacheBreakpoint(tool, &cache); err != nil {
			return fmt.Errorf("tools: %w", err)
		}
	}
	for _, b := range system {
		if err := countCacheBreakpoint(b, &cache); err != nil {
			return fmt.Errorf("system: %w", err)
		}
		if err := nonemptyText(b); err != nil {
			return fmt.Errorf("system: %w", err)
		}
	}
	if len(req.Messages) == 0 {
		return fmt.Errorf("messages: no messages")
	}
	var state pairs
	for i, m := range req.Messages {
		if err := anthropicMessage(m, &state, &cache, i == len(req.Messages)-1); err != nil {
			return fmt.Errorf("messages[%d]: %w", i, err)
		}
	}
	if len(state.pending) != 0 {
		return fmt.Errorf("messages: unanswered tool calls")
	}
	return nil
}

func anthropicMessage(m part, state *pairs, cache *int, last bool) error {
	if m.Role != "user" && m.Role != "assistant" {
		return fmt.Errorf("invalid role %q", m.Role)
	}
	content, err := blocks(m.Content)
	if err != nil {
		return err
	}
	if len(content) == 0 {
		return fmt.Errorf("empty message")
	}
	results := m.Role == "user"
	if !results && len(state.pending) != 0 {
		return fmt.Errorf("missing next user message with tool results")
	}
	thinkingAllowed := true
	for i, b := range content {
		if err := countCacheBreakpoint(b, cache); err != nil {
			return err
		}
		thinking := b.Type == "thinking" || b.Type == "redacted_thinking"
		if thinking {
			if last && i == len(content)-1 {
				return fmt.Errorf("request ends with thinking")
			}
			if !thinkingAllowed {
				return fmt.Errorf("thinking must come before other assistant content")
			}
		} else {
			// A server tool result can precede another thinking segment.
			thinkingAllowed = b.Type != "tool_result" && strings.HasSuffix(b.Type, "_tool_result")
		}
		if err := nonemptyText(b); err != nil {
			return err
		}
		if b.Type != "tool_result" && m.Role == "user" {
			results = false
			if len(state.pending) != 0 {
				return fmt.Errorf("tool results must come before user content")
			}
		}
		switch b.Type {
		case "tool_use":
			if m.Role != "assistant" {
				return fmt.Errorf("tool call is not from assistant")
			}
			if err := name(b.Name, 128); err != nil {
				return err
			}
			if len(b.Input) == 0 || b.Input[0] != '{' {
				return fmt.Errorf("tool input is not an object")
			}
			if err := state.call(b.ID); err != nil {
				return err
			}
		case "tool_result":
			if !results {
				return fmt.Errorf("tool results must be first in a user message")
			}
			if err := state.result(b.ToolUseID); err != nil {
				return err
			}
			// An omitted result, empty string or empty array is explicitly allowed.
			if len(b.Content) > 0 && b.Content[0] == '[' {
				nested, err := blocks(b.Content)
				if err != nil {
					return err
				}
				for _, p := range nested {
					if err := countCacheBreakpoint(p, cache); err != nil {
						return err
					}
					if err := nonemptyText(p); err != nil {
						return err
					}
				}
			}
		case "thinking", "redacted_thinking":
			if m.Role != "assistant" || b.Type == "thinking" && b.Signature == "" || b.Type == "redacted_thinking" && b.Data == "" {
				return fmt.Errorf("thinking must be a signed or redacted assistant block")
			}
		case "reasoning":
			return fmt.Errorf("Responses reasoning is not a Messages block")
		}
	}
	if m.Role == "user" && len(state.pending) != 0 {
		return fmt.Errorf("missing tool results")
	}
	return nil
}

func countCacheBreakpoint(b part, count *int) error {
	if len(b.CacheControl) == 0 || string(b.CacheControl) == "null" {
		return nil
	}
	if b.Type == "thinking" || b.Type == "redacted_thinking" {
		return fmt.Errorf("cannot cache thinking")
	}
	*count++
	if *count > 4 {
		return fmt.Errorf("request exceeds four cache breakpoints")
	}
	return nil
}

// OpenAIResponses checks the stateless input array: the function-calling guide matches calls and
// results by call_id, and encrypted reasoning accompanies the output items of that response.
// https://developers.openai.com/api/docs/guides/function-calling
// https://developers.openai.com/api/reference/resources/responses/methods/create
// https://github.com/openai/codex/issues/1227 (reasoning missing its following output item).
func OpenAIResponses(data []byte) error {
	var req request
	if err := json.Unmarshal(data, &req); err != nil {
		return err
	}
	if err := tools(req.Tools, 64); err != nil {
		return err
	}
	input, err := blocks(req.Input)
	if err != nil {
		return err
	}
	if len(input) == 0 {
		return fmt.Errorf("input: no items")
	}
	var state pairs
	var reasoning bool
	var ids map[string]bool
	for i, p := range input {
		if p.ID != "" {
			if ids == nil {
				ids = make(map[string]bool)
			}
			if ids[p.ID] {
				return fmt.Errorf("input[%d]: duplicate item ID", i)
			}
			ids[p.ID] = true
		}
		if reasoning && (p.Type == "function_call_output" || p.Role == "user" || p.Role == "developer" || p.Role == "system") {
			return fmt.Errorf("input[%d]: reasoning is missing following assistant output", i)
		}
		switch p.Type {
		case "reasoning":
			if p.ID == "" || p.Encrypted == "" {
				return fmt.Errorf("input[%d]: stateless reasoning needs an ID and encrypted content", i)
			}
			reasoning = true
		case "function_call":
			if err := name(p.Name, 64); err != nil {
				return fmt.Errorf("input[%d]: %w", i, err)
			}
			if err := state.call(p.CallID); err != nil {
				return fmt.Errorf("input[%d]: %w", i, err)
			}
			reasoning = false
		case "function_call_output":
			if err := state.result(p.CallID); err != nil {
				return fmt.Errorf("input[%d]: %w", i, err)
			}
			if len(p.Output) > 0 && p.Output[0] == '[' {
				if err := checkContent(part{Content: p.Output}); err != nil {
					return fmt.Errorf("input[%d].output: %w", i, err)
				}
			}
		case "thinking", "redacted_thinking":
			return fmt.Errorf("input[%d]: thinking is not a Responses item", i)
		default:
			if len(state.pending) != 0 && p.Role != "assistant" {
				return fmt.Errorf("input[%d]: unanswered tool calls before new input", i)
			}
			if p.Role == "assistant" {
				reasoning = false
			}
			if err := checkContent(p); err != nil {
				return fmt.Errorf("input[%d]: %w", i, err)
			}
		}
	}
	if reasoning || len(state.pending) != 0 {
		return fmt.Errorf("input: unanswered tool call or reasoning without output")
	}
	return nil
}

// OpenAIChatCompletions checks assistant tool_calls and the following tool messages. The chat
// schema has no reasoning item and limits function names to 64 letters, digits, '_' or '-'.
// https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create
func OpenAIChatCompletions(data []byte) error {
	var req request
	if err := json.Unmarshal(data, &req); err != nil {
		return err
	}
	if err := tools(req.Tools, 64); err != nil {
		return err
	}
	if len(req.Messages) == 0 {
		return fmt.Errorf("messages: no messages")
	}
	var state pairs
	for i, p := range req.Messages {
		switch p.Role {
		case "developer", "system", "user", "assistant", "tool":
		default:
			return fmt.Errorf("messages[%d]: invalid role %q", i, p.Role)
		}
		if p.Type == "reasoning" || p.Type == "thinking" || p.Type == "redacted_thinking" {
			return fmt.Errorf("messages[%d]: Chat Completions does not accept reasoning items", i)
		}
		if len(state.pending) != 0 && p.Role != "tool" {
			return fmt.Errorf("messages[%d]: missing tool results", i)
		}
		if p.Role == "tool" {
			if err := state.result(p.ToolCallID); err != nil {
				return fmt.Errorf("messages[%d]: %w", i, err)
			}
			// The tool may return an empty result string, not an empty structured text block.
			if len(p.Content) != 0 && p.Content[0] == '"' {
				p.Content = nil
			}
		}
		for _, c := range p.ToolCalls {
			if p.Role != "assistant" {
				return fmt.Errorf("messages[%d]: tool calls require an assistant", i)
			}
			if err := name(c.Function.Name, 64); err != nil {
				return fmt.Errorf("messages[%d]: %w", i, err)
			}
			if err := state.call(c.ID); err != nil {
				return fmt.Errorf("messages[%d]: %w", i, err)
			}
		}
		if err := checkChatContent(p); err != nil {
			return fmt.Errorf("messages[%d]: %w", i, err)
		}
	}
	if len(state.pending) != 0 {
		return fmt.Errorf("messages: unanswered tool calls")
	}
	return nil
}

func checkChatContent(p part) error {
	content, err := blocks(p.Content)
	if err != nil {
		return err
	}
	if p.Role == "assistant" && len(content) == 0 && len(p.ToolCalls) == 0 {
		return fmt.Errorf("assistant needs content or tool_calls")
	}
	for _, b := range content {
		if (p.Role != "user" && b.Type != "text" && !(p.Role == "assistant" && b.Type == "refusal")) ||
			b.Type == "thinking" || b.Type == "redacted_thinking" || b.Type == "reasoning" {
			return fmt.Errorf("content type %q is not allowed for %s", b.Type, p.Role)
		}
		if err := nonemptyText(b); err != nil {
			return err
		}
	}
	return nil
}

func checkContent(p part) error {
	if err := nonemptyText(p); err != nil {
		return err
	}
	content, err := blocks(p.Content)
	if err != nil {
		return err
	}
	for _, b := range content {
		switch b.Type {
		case "reasoning", "thinking", "redacted_thinking":
			return fmt.Errorf("only Responses accepts a top-level reasoning item")
		}
		if err := nonemptyText(b); err != nil {
			return err
		}
	}
	return nil
}
