package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop/requestcheck"
)

type request struct {
	Model      string          `json:"model"`
	Stream     bool            `json:"stream"`
	Messages   []message       `json:"messages"`
	System     json.RawMessage `json:"system"`
	MaxTokens  int             `json:"max_tokens"`
	Tools      []toolSpec      `json:"tools"`
	Compaction struct {
		Type string `json:"type"`
	} `json:"compaction"`
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

var inlineToolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func hasInlineToolsBeta(header http.Header) bool {
	for _, value := range header.Values("anthropic-beta") {
		for beta := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(beta) == "inline-tools-2026-09-15" {
				return true
			}
		}
	}
	return false
}

func inlineToolChange(raw json.RawMessage) bool {
	var system struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Tool struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"tool"`
		} `json:"content"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&system); err != nil || system.Role != "system" || len(system.Content) == 0 {
		return false
	}
	for _, b := range system.Content {
		if (b.Type != "tool_removal" && b.Type != "tool_addition") ||
			b.Tool.Type != "tool_reference" || !inlineToolName.MatchString(b.Tool.Name) {
			return false
		}
	}
	return true
}

func (r request) validateHistory(body []byte, header http.Header) error {
	if !hasInlineToolsBeta(header) {
		return requestcheck.AnthropicMessages(body)
	}
	var envelope map[string]json.RawMessage
	var messages []json.RawMessage
	var history []json.RawMessage
	for i, m := range r.Messages {
		if m.Role != "system" {
			if messages != nil {
				history = append(history, messages[i])
			}
			continue
		}
		if messages == nil {
			if err := json.Unmarshal(body, &envelope); err != nil {
				return err
			}
			if err := json.Unmarshal(envelope["messages"], &messages); err != nil {
				return err
			}
			if len(messages) != len(r.Messages) {
				return fmt.Errorf("messages: invalid message array")
			}
			history = messages[:i]
		}
		if i == 0 || r.Messages[i-1].Role != "user" ||
			i+1 < len(r.Messages) && r.Messages[i+1].Role != "assistant" ||
			!inlineToolChange(messages[i]) {
			return fmt.Errorf("messages[%d]: invalid inline tool-change system message", i)
		}
	}
	if messages == nil {
		return requestcheck.AnthropicMessages(body)
	}
	// Council checks all ordinary history, including tool pairing across inline
	// changes. Only the validated changes are absent from this copy.
	encoded, err := json.Marshal(history)
	if err != nil {
		return err
	}
	envelope["messages"] = encoded
	validated, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	return requestcheck.AnthropicMessages(validated)
}

type block struct {
	Type      string  `json:"type"`
	Text      string  `json:"text"`
	ID        string  `json:"id"`
	ToolUseID string  `json:"tool_use_id"`
	Tool      toolRef `json:"tool"`
	Source    struct {
		Data string `json:"data"`
	} `json:"source"`
	Content json.RawMessage `json:"content"`
}

type toolRef struct {
	Name string `json:"name"`
}

type toolSpec struct {
	toolRef
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"input_schema"`
}

// blocks is a message's content as blocks: a plain string is one text block.
func (m message) blocks(textType string) []block {
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		return []block{{Type: textType, Text: text}}
	}
	var bs []block
	_ = json.Unmarshal(m.Content, &bs)
	return bs
}

// text is the message's own text blocks joined, without the text inside its tool results.
func (m message) text(textType string) string {
	var parts []string
	for _, b := range m.blocks(textType) {
		if b.Type == textType && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (r request) contextFault(window int) string {
	if window == 0 {
		return ""
	}
	system := (message{Content: r.System}).text("text")
	n := utf8.RuneCountInString(system)
	for _, m := range r.Messages {
		n += utf8.RuneCountInString(m.text("text"))
	}
	tokens := (n + 3) / 4
	for _, m := range r.Messages {
		tokens += imageTokens(m.blocks("text"))
	}
	for _, tool := range r.Tools {
		tokens += (utf8.RuneCountInString(tool.Name) + utf8.RuneCountInString(tool.Description) + utf8.RuneCount(tool.Schema) + 3) / 4
	}
	if strings.HasPrefix(system, "You write the summary") {
		tokens += r.MaxTokens
	}
	if tokens > window {
		return fmt.Sprintf("prompt is too long: %d tokens for a window of %d", tokens, window)
	}
	return ""
}

func imageTokens(blocks []block) int {
	var tokens int
	for _, b := range blocks {
		switch b.Type {
		case "image":
			tokens += 800
		case "tool_result":
			tokens += imageTokens((message{Content: b.Content}).blocks("text"))
		}
	}
	return tokens
}

func (r request) imageFault(limits map[string]int) string {
	var count int
	var wide bool
	var visit func([]block)
	visit = func(blocks []block) {
		for _, b := range blocks {
			switch b.Type {
			case "image":
				count++
				cfg, _, err := image.DecodeConfig(base64.NewDecoder(base64.StdEncoding, strings.NewReader(b.Source.Data)))
				if err == nil && (cfg.Width > 3000 || cfg.Height > 3000) {
					wide = true
				}
			case "tool_result":
				visit((message{Content: b.Content}).blocks("text"))
			}
		}
	}
	for _, m := range r.Messages {
		visit(m.blocks("text"))
	}
	if limit, ok := limits[r.Model]; ok && count > limit {
		return fmt.Sprintf("image count %d exceeds this model's limit of %d", count, limit)
	}
	if count > 20 && wide {
		return "an image exceeds 3000 pixels in a many-image request"
	}
	return ""
}

func invalidRequest(w http.ResponseWriter, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": detail}})
}

func (r request) promptAndStep() (string, int) {
	at := -1
	prompt := ""
	for i, m := range r.Messages {
		if m.Role != "user" {
			continue
		}
		if text := m.text("text"); text != "" {
			at, prompt = i, text
		}
	}
	step := 0
	for _, m := range r.Messages[at+1:] {
		if m.Role == "assistant" {
			step++
		}
	}
	return prompt, step
}

// An inline change has to follow a completed user turn. A tool result counts
// as a user turn, but an assistant turn paused by a server tool does not.
func (r request) invalidToolChange(headers http.Header) (detail, code string) {
	for i, m := range r.Messages {
		if m.Role != "system" {
			continue
		}
		checkedPlacement := false
		for _, b := range m.blocks("text") {
			if b.Type != "tool_removal" && b.Type != "tool_addition" {
				continue
			}
			if !checkedPlacement {
				switch {
				case i == 0 || r.Messages[i-1].Role != "user":
					return "an inline tool change must follow a user turn", ""
				case i+1 < len(r.Messages) && r.Messages[i+1].Role != "assistant":
					return "an inline tool change must precede an assistant turn or end the messages", ""
				case pendingToolUse(r.Messages[:i]):
					return "an inline tool change must not split a tool call from its result", ""
				case !hasInlineToolsBeta(headers):
					return "an inline tool change requires anthropic-beta: inline-tools-2026-09-15", ""
				}
				checkedPlacement = true
			}
			if b.Tool.Name == "" || !slices.ContainsFunc(r.Tools, func(tool toolSpec) bool { return tool.Name == b.Tool.Name }) {
				return fmt.Sprintf("inline tool change references undeclared tool %q", b.Tool.Name), "tool_reference_unresolved"
			}
		}
	}
	return "", ""
}

func pendingToolUse(messages []message) bool {
	pending := make(map[string]struct{})
	for _, m := range messages {
		if m.Role != "assistant" && m.Role != "user" {
			continue
		}
		for _, b := range m.blocks("text") {
			switch {
			case m.Role == "assistant" && b.Type == "tool_use":
				pending[b.ID] = struct{}{}
			case m.Role == "user" && b.Type == "tool_result":
				delete(pending, b.ToolUseID)
			}
		}
	}
	return len(pending) > 0
}

func invalidAnthropicRequest(w http.ResponseWriter, detail, code string) {
	body := map[string]any{"type": "invalid_request_error", "message": detail}
	if code != "" {
		body["details"] = map[string]string{"error_code": code}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": body})
}

func failure(w http.ResponseWriter, fail string) {
	if fail == "history_refused" {
		invalidRequest(w, "messages[0]: provider refused the input")
		return
	}
	code := failureStatus(w, fail)
	kind := "api_error"
	switch code {
	case 529:
		kind = "overloaded_error"
	case http.StatusTooManyRequests:
		kind = "rate_limit_error"
	case http.StatusBadRequest:
		kind = "invalid_request_error"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": "the mock model's scenario fails this step: " + fail}})
}

func content(st Step, step int) ([]map[string]any, string) {
	var out []map[string]any
	if st.Text != "" {
		out = append(out, map[string]any{"type": "text", "text": st.Text})
	}
	for i, c := range st.Calls {
		out = append(out, map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_s%d_c%d", step, i), "name": c.Name, "input": stepInput(c, step)})
	}
	switch {
	case len(st.Calls) > 0:
		return out, "tool_use"
	case st.Stop != "":
		return out, st.Stop
	}
	return out, "end_turn"
}

func usage(inputBytes int, out []map[string]any) map[string]any {
	encoded, _ := json.Marshal(out)
	return map[string]any{"input_tokens": inputBytes/4 + 1, "output_tokens": len(encoded)/4 + 1}
}

func whole(w http.ResponseWriter, model string, inputBytes int, st Step, step int) {
	out, stop := content(st, step)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": fmt.Sprintf("msg_mock_s%d", step), "type": "message", "role": "assistant", "model": model,
		"content": out, "stop_reason": stop, "stop_sequence": nil, "usage": usage(inputBytes, out),
	})
}

// See testdata/anthropic-stream.sse for the gateway's event envelopes.
func stream(w http.ResponseWriter, model string, inputBytes int, st Step, step int) {
	out, stop := content(st, step)
	if st.Fail == "cut" && st.Text == "" {
		out = append([]map[string]any{{"type": "text", "text": "a reply that breaks off"}}, out...)
	}
	startStream(w)
	send := func(name string, data map[string]any) {
		data["type"] = name
		encoded, _ := json.Marshal(data)
		sendSSE(w, name, encoded)
	}
	send("message_start", map[string]any{"message": map[string]any{
		"id": fmt.Sprintf("msg_mock_s%d", step), "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": inputBytes/4 + 1, "output_tokens": 1},
	}})
	for i, b := range out {
		switch b["type"] {
		case "text":
			send("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			text := b["text"].(string)
			half := midpoint(text)
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": text[:half]}})
			if st.Fail == "cut" {
				cutStream(w)
				return
			}
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": text[half:]}})
		case "tool_use":
			send("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "tool_use", "id": b["id"], "name": b["name"], "input": map[string]any{}, "caller": map[string]string{"type": "direct"}}})
			input := b["input"].(json.RawMessage)
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		}
		send("content_block_stop", map[string]any{"index": i})
	}
	send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": usage(inputBytes, out)})
	send("message_stop", map[string]any{})
}
