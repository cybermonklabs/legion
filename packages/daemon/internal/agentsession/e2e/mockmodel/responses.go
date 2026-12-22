package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

type responsesRequest struct {
	Model  string          `json:"model"`
	Stream bool            `json:"stream"`
	Input  json.RawMessage `json:"input"`
}

func (r responsesRequest) promptAndStep() (prompt string, step int, compact bool, err error) {
	if len(r.Input) == 0 {
		return "", 0, false, nil
	}
	if r.Input[0] == '"' {
		err = json.Unmarshal(r.Input, &prompt)
		return prompt, 0, false, err
	}
	var items []struct {
		message
		Type string `json:"type"`
	}
	if err := json.Unmarshal(r.Input, &items); err != nil {
		return "", 0, false, err
	}
	// Responses flattens one assistant turn's text and calls into separate input items.
	assistant := false
	for _, item := range items {
		switch {
		case item.Type == "compaction_trigger":
			compact = true
		case item.Role == "user":
			if text := item.text("input_text"); text != "" {
				prompt, step, assistant = text, 0, false
			}
		case item.Type == "function_call_output":
			assistant = false
		case item.Role == "assistant" || item.Type == "function_call":
			if !assistant {
				step++
				assistant = true
			}
		}
	}
	return prompt, step, compact, nil
}

func responsesStream(w http.ResponseWriter, model string, inputBytes int, st Step, step int) {
	sseHeaders(w)
	flusher, _ := w.(http.Flusher)
	seq := 0
	send := func(name string, fields map[string]any) {
		fields["sequence_number"] = seq
		seq++
		sseEvent(w, flusher, name, fields)
	}
	output := make([]map[string]any, 0, len(st.Calls)+1)
	response := map[string]any{
		"id": fmt.Sprintf("resp_mock_s%d", step), "object": "response", "created_at": 1,
		"status": "in_progress", "model": model, "output": output, "usage": nil,
	}
	send("response.created", map[string]any{"response": response})

	text := st.Text
	if text == "" && st.Fail == "cut" {
		text = "a reply that breaks off"
	}
	outputBytes := len(text)
	if text != "" {
		id := fmt.Sprintf("msg_mock_s%d", step)
		item := map[string]any{"id": id, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}
		send("response.output_item.added", map[string]any{"output_index": 0, "item": item})
		part := map[string]any{"type": "output_text", "text": "", "annotations": []any{}}
		send("response.content_part.added", map[string]any{"item_id": id, "output_index": 0, "content_index": 0, "part": part})
		delta := text
		if st.Fail == "cut" {
			delta = text[:textMidpoint(text)]
		}
		send("response.output_text.delta", map[string]any{"item_id": id, "output_index": 0, "content_index": 0, "delta": delta, "logprobs": []any{}})
		if st.Fail == "cut" {
			cutStream(w)
			return
		}
		send("response.output_text.done", map[string]any{"item_id": id, "output_index": 0, "content_index": 0, "text": text, "logprobs": []any{}})
		part["text"] = text
		send("response.content_part.done", map[string]any{"item_id": id, "output_index": 0, "content_index": 0, "part": part})
		item["status"], item["content"] = "completed", []any{part}
		send("response.output_item.done", map[string]any{"output_index": 0, "item": item})
		output = append(output, item)
	}
	for i, call := range st.Calls {
		ix := len(output)
		id := fmt.Sprintf("fc_mock_s%d_c%d", step, i)
		callID := fmt.Sprintf("call_mock_s%d_c%d", step, i)
		args := "{}"
		if call.Input != nil {
			encoded, _ := json.Marshal(call.Input)
			args = strings.ReplaceAll(string(encoded), "{{step}}", fmt.Sprint(step))
		}
		outputBytes += len(args)
		item := map[string]any{
			"id": id, "type": "function_call", "status": "in_progress", "call_id": callID,
			"name": call.Name, "arguments": "",
		}
		send("response.output_item.added", map[string]any{"output_index": ix, "item": item})
		send("response.function_call_arguments.delta", map[string]any{"item_id": id, "output_index": ix, "delta": args})
		send("response.function_call_arguments.done", map[string]any{"item_id": id, "output_index": ix, "arguments": args})
		item["status"], item["arguments"] = "completed", args
		send("response.output_item.done", map[string]any{"output_index": ix, "item": item})
		output = append(output, item)
	}

	status := "completed"
	if st.Stop == "max_tokens" && len(st.Calls) == 0 {
		status = "incomplete"
		response["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
	}
	in, out := inputBytes/4+1, outputBytes/4+1
	response["status"], response["output"] = status, output
	response["usage"] = map[string]any{
		"input_tokens": in, "output_tokens": out, "total_tokens": in + out,
		"input_tokens_details":  map[string]any{"cached_tokens": 0},
		"output_tokens_details": map[string]any{"reasoning_tokens": 0},
	}
	send("response."+status, map[string]any{"response": response})
}
