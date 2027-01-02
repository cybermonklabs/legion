package main

import (
	"encoding/json"
	"fmt"
	"net/http"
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
		case item.Role == "assistant" || item.Type == "function_call" || item.Type == "reasoning":
			if !assistant {
				step++
				assistant = true
			}
		}
	}
	return prompt, step, compact, nil
}

func replyResponses(w http.ResponseWriter, model string, inputBytes int, st Step, step int, stream bool) {
	if st.Fail != "" && st.Fail != "cut" {
		status := failureStatus(w, st.Fail)
		if st.Fail == "history_refused" {
			status = http.StatusBadRequest
		}
		kind := "server_error"
		if status == http.StatusTooManyRequests {
			kind = "rate_limit_exceeded"
		} else if status == http.StatusBadRequest {
			kind = "invalid_request_error"
		}
		message := "the mock model's scenario fails this step: " + st.Fail
		if st.Fail == "history_refused" {
			message = "input[0]: provider refused the input"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{
			"type": kind, "code": kind, "message": message,
		}})
		return
	}

	status, incomplete := "completed", ""
	if len(st.Calls) == 0 {
		switch st.Stop {
		case "max_tokens", "max_output_tokens":
			status, incomplete = "incomplete", "max_output_tokens"
		case "refusal", "content_filter":
			status, incomplete = "incomplete", "content_filter"
		}
	}
	if stream && st.Fail == "cut" && st.Text == "" {
		st.Text = "a reply that breaks off"
	}
	out := make([]map[string]any, 0, 1+len(st.Calls))
	if st.Text != "" {
		phase := "final_answer"
		if len(st.Calls) > 0 {
			phase = "commentary"
		}
		out = append(out, map[string]any{
			"type": "message", "id": fmt.Sprintf("msg_mock_s%d", step), "role": "assistant",
			"status": status, "phase": phase, "content": []any{responsesText(st.Text)},
		})
	}
	for i, call := range st.Calls {
		out = append(out, map[string]any{
			"type": "function_call", "id": fmt.Sprintf("fc_s%d_c%d", step, i), "status": "completed",
			"call_id": fmt.Sprintf("call_s%d_c%d", step, i), "name": call.Name, "arguments": string(stepInput(call, step)),
		})
	}
	encoded, _ := json.Marshal(out)
	inputTokens, outputTokens := inputBytes/4+1, len(encoded)/4+1
	final := responsesObject(model, step, status, out)
	final["usage"] = map[string]any{
		"input_tokens": inputTokens, "input_tokens_details": map[string]int{"cached_tokens": 0},
		"output_tokens": outputTokens, "output_tokens_details": map[string]int{"reasoning_tokens": 0},
		"total_tokens": inputTokens + outputTokens,
	}
	if incomplete != "" {
		final["incomplete_details"] = map[string]string{"reason": incomplete}
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(final)
		return
	}

	// The model gateway sends data-only events; see testdata/openai-responses-stream.sse.
	startStream(w)
	seq := 0
	send := func(name string, data map[string]any) {
		data["type"], data["sequence_number"], data["model"] = name, seq, model
		seq++
		encoded, _ := json.Marshal(data)
		sendSSE(w, "", encoded)
	}
	initial := responsesObject(model, step, "in_progress", []map[string]any{})
	send("response.created", map[string]any{"response": initial})
	send("response.in_progress", map[string]any{"response": initial})
	for i, item := range out {
		id := item["id"]
		switch item["type"] {
		case "message":
			send("response.output_item.added", map[string]any{"output_index": i, "item": map[string]any{
				"type": "message", "id": id, "role": "assistant", "status": "in_progress", "phase": item["phase"], "content": []any{},
			}})
			send("response.content_part.added", map[string]any{"item_id": id, "output_index": i, "content_index": 0, "part": responsesText("")})
			delta := st.Text
			if st.Fail == "cut" {
				delta = delta[:midpoint(delta)]
			}
			send("response.output_text.delta", map[string]any{"item_id": id, "output_index": i, "content_index": 0, "delta": delta, "logprobs": []any{}})
			if st.Fail == "cut" {
				cutStream(w)
				return
			}
			send("response.output_text.done", map[string]any{"item_id": id, "output_index": i, "content_index": 0, "text": st.Text, "logprobs": []any{}})
			send("response.content_part.done", map[string]any{"item_id": id, "output_index": i, "content_index": 0, "part": responsesText(st.Text)})
		case "function_call":
			send("response.output_item.added", map[string]any{"output_index": i, "item": map[string]any{
				"type": "function_call", "id": id, "call_id": item["call_id"], "name": item["name"], "arguments": "", "status": "in_progress",
			}})
			send("response.function_call_arguments.delta", map[string]any{"item_id": id, "output_index": i, "delta": item["arguments"]})
			send("response.function_call_arguments.done", map[string]any{"item_id": id, "output_index": i, "arguments": item["arguments"]})
		}
		send("response.output_item.done", map[string]any{"output_index": i, "item": item})
	}
	send("response."+status, map[string]any{"response": final})
	sendSSE(w, "", []byte("[DONE]"))
}

func responsesObject(model string, step int, status string, output []map[string]any) map[string]any {
	return map[string]any{
		"id": fmt.Sprintf("resp_mock_s%d", step), "model": model, "object": "response", "created_at": 1,
		"status": status, "output": output, "usage": nil,
	}
}

func responsesText(text string) map[string]any {
	return map[string]any{"type": "output_text", "text": text, "annotations": []any{}, "logprobs": []any{}}
}
