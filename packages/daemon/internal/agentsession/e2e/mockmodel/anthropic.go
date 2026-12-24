package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"net/http"
	"strings"
	"unicode/utf8"
)

// request is the part of an Anthropic Messages request the mock reads.
type request struct {
	Model     string          `json:"model"`
	Stream    bool            `json:"stream"`
	Messages  []message       `json:"messages"`
	System    json.RawMessage `json:"system"`
	MaxTokens int             `json:"max_tokens"`
	Tools     []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Schema      json.RawMessage `json:"input_schema"`
	} `json:"tools"`
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type block struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Source struct {
		Data string `json:"data"`
	} `json:"source"`
	Content json.RawMessage `json:"content"`
}

// blocks is a message's content as blocks: a plain string is one text block.
func (m message) blocks() []block {
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		return []block{{Type: "text", Text: text}}
	}
	var bs []block
	_ = json.Unmarshal(m.Content, &bs)
	return bs
}

// text is the message's own text blocks joined, without the text inside its tool results.
func (m message) text() string {
	var parts []string
	for _, b := range m.blocks() {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (r request) contextFault(window int) string {
	if window == 0 {
		return ""
	}
	system := (message{Content: r.System}).text()
	n := utf8.RuneCountInString(system)
	for _, m := range r.Messages {
		n += utf8.RuneCountInString(m.text())
	}
	tokens := (n + 3) / 4
	for _, m := range r.Messages {
		tokens += imageTokens(m.blocks())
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
			tokens += imageTokens((message{Content: b.Content}).blocks())
		}
	}
	return tokens
}

// imageFault models the provider's limits on a complete Messages request, including history.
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
				visit((message{Content: b.Content}).blocks())
			}
		}
	}
	for _, m := range r.Messages {
		visit(m.blocks())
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

// promptAndStep is the request's prompt, the text of its newest user message that holds text, and
// its step, the number of assistant messages after that message.
func (r request) promptAndStep() (string, int) {
	at := -1
	prompt := ""
	for i, m := range r.Messages {
		if m.Role != "user" {
			continue
		}
		if text := m.text(); text != "" {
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

// failure answers a step whose Fail names a provider status, as Anthropic's error body.
func failure(w http.ResponseWriter, fail string) {
	code, kind := http.StatusInternalServerError, "api_error"
	switch fail {
	case "history_refused":
		invalidRequest(w, "messages[0]: provider refused the input")
		return
	case "overloaded":
		code, kind = 529, "overloaded_error"
	case "rate_limit":
		code, kind = http.StatusTooManyRequests, "rate_limit_error"
		w.Header().Set("retry-after", "1")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": "the mock model's scenario fails this step: " + fail}})
}

// content is a step's reply as Anthropic content blocks, each tool call with an id unique to its
// step and {{step}} in its input replaced by the step number, and the reply's stop reason.
func content(st Step, step int) ([]map[string]any, string) {
	var out []map[string]any
	if st.Text != "" {
		out = append(out, map[string]any{"type": "text", "text": st.Text})
	}
	for i, c := range st.Calls {
		encoded, _ := json.Marshal(c.Input)
		var input map[string]any
		_ = json.Unmarshal([]byte(strings.ReplaceAll(string(encoded), "{{step}}", fmt.Sprint(step))), &input)
		if input == nil {
			input = map[string]any{}
		}
		out = append(out, map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_s%d_c%d", step, i), "name": c.Name, "input": input})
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

// whole answers a request that asked for no stream with the whole message.
func whole(w http.ResponseWriter, model string, inputBytes int, st Step, step int) {
	out, stop := content(st, step)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": fmt.Sprintf("msg_mock_s%d", step), "type": "message", "role": "assistant", "model": model,
		"content": out, "stop_reason": stop, "stop_sequence": nil, "usage": usage(inputBytes, out),
	})
}

// stream answers with the message as Anthropic's server-sent events, a text block's text in two
// deltas and a tool call's input in one. A step that fails with cut stops after the first delta of
// its text and closes the connection.
func stream(w http.ResponseWriter, model string, inputBytes int, st Step, step int) {
	out, stop := content(st, step)
	if st.Fail == "cut" && st.Text == "" {
		out = append([]map[string]any{{"type": "text", "text": "a reply that breaks off"}}, out...)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	send := func(name string, data map[string]any) {
		data["type"] = name
		encoded, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
		if flusher != nil {
			flusher.Flush()
		}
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
			half := len(text) / 2
			for half > 0 && half < len(text) && text[half]&0xC0 == 0x80 {
				half++
			}
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": text[:half]}})
			if st.Fail == "cut" {
				if hijacker, ok := w.(http.Hijacker); ok {
					if conn, _, err := hijacker.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": text[half:]}})
		case "tool_use":
			send("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "tool_use", "id": b["id"], "name": b["name"], "input": map[string]any{}}})
			input, _ := json.Marshal(b["input"])
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		}
		send("content_block_stop", map[string]any{"index": i})
	}
	send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": usage(inputBytes, out)})
	send("message_stop", map[string]any{})
}
