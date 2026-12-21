package modelfake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// The Content-Types the gateway answers with (testdata/captured/manifest.tsv).
const (
	streamType = "text/event-stream; charset=utf-8"
	jsonType   = "application/json"
)

// answers numbers every answer and item any stand-in of the process writes, so no two share an id:
// a reader of a transcript counts one call for each response id.
var answers atomic.Uint64

func newID(prefix string) string {
	return prefix + strconv.FormatUint(answers.Add(1), 10)
}

// Stream is one streamed answer under way: its opening events are written and flushed, and the
// turn that ends it is not yet. A caller that holds an answer open between the two, as a provider
// that has begun and then stalls, writes the halves itself (Open, Finish).
type Stream struct {
	w       http.ResponseWriter
	flusher http.Flusher
	api     API
	model   string
	id      string
	usage   Usage
	echo    echo
	seq     int
	created int64
	done    bool
}

// echo is what a Responses answer echoes of its request: its tools, its tool choice, its
// instructions, its text format, its output bound, its reasoning effort, whether it asked for a
// reasoning summary, and whether it is stored.
type echo struct {
	tools, toolChoice, instructions, text, maxOutput json.RawMessage
	effort                                           string
	summary, store                                   bool
}

// Open writes the opening of a streamed answer of api, by model, whose input and cache tokens are
// u's: its headers, then Anthropic's message_start, Responses' response.created and
// response.in_progress, or nothing on Chat, whose first chunk carries the turn's first delta.
func Open(w http.ResponseWriter, api API, model string, u Usage) *Stream {
	return open(w, api, model, u, echo{})
}

func open(w http.ResponseWriter, api API, model string, u Usage, e echo) *Stream {
	s := &Stream{w: w, api: api, model: model, usage: u, echo: e, created: time.Now().Unix()}
	s.flusher, _ = w.(http.Flusher)
	switch api {
	case Anthropic:
		s.id = newID("msg_modelfake_")
	case Responses:
		s.id = newID("resp_modelfake_")
	default:
		s.id = newID("chatcmpl-modelfake-")
	}
	w.Header().Set("Content-Type", streamType)
	w.WriteHeader(http.StatusOK)
	switch api {
	case Anthropic:
		message := s.anthropicMessage(nil, nil)
		message["usage"] = s.anthropicUsage(Turn{}, 1, usageStart)
		s.event("message_start", map[string]any{"type": "message_start", "message": message})
	case Responses:
		s.responsesEvent("response.created", map[string]any{"response": s.response("in_progress", nil, nil)})
		s.responsesEvent("response.in_progress", map[string]any{"response": s.response("in_progress", nil, nil)})
	}
	s.flush()
	return s
}

// ID is the answer's id: Anthropic's message id, Responses' response id, Chat's completion id.
func (s *Stream) ID() string { return s.id }

// Ping writes, on an Anthropic answer not yet finished, the ping event a provider sends while it
// holds an answer open, and flushes it. It writes nothing on the other APIs.
func (s *Stream) Ping() {
	if s.api != Anthropic || s.done {
		return
	}
	s.event("ping", map[string]any{"type": "ping"})
	s.flush()
}

// Finish writes the rest of the answer: turn's blocks, items or chunks, and the stop. The turn's
// output tokens are counted from its content where Usage.Output is zero; its input and cache
// tokens are those Open was given.
func (s *Stream) Finish(turn Turn) {
	if s.done {
		return
	}
	s.done = true
	turn = cut(turn)
	switch s.api {
	case Anthropic:
		s.finishAnthropic(turn)
	case Responses:
		s.finishResponses(turn)
	default:
		s.finishChat(turn)
	}
	s.flush()
}

// WriteTurn answers one request of api, by model, with turn, streamed, and answers the answer's id.
func WriteTurn(w http.ResponseWriter, api API, model string, turn Turn) string {
	s := Open(w, api, model, turn.Usage)
	s.Finish(turn)
	return s.id
}

// WriteAnthropicText answers one Anthropic Messages request, streamed, with one text block, as
// model.
func WriteAnthropicText(w http.ResponseWriter, model, text string) {
	WriteTurn(w, Anthropic, model, Turn{Text: text, Usage: Usage{Input: 1, Output: 1}})
}

// WriteError answers one request of api with the API's error object of status and message.
func WriteError(w http.ResponseWriter, api API, status int, message string) {
	writeJSON(w, status, errorObject(api, status, message))
}

// writeWhole answers one Anthropic Messages request that asked for no stream with the whole
// message of turn.
func writeWhole(w http.ResponseWriter, model string, u Usage, turn Turn) {
	turn = cut(turn)
	s := &Stream{api: Anthropic, model: model, usage: u, id: newID("msg_modelfake_")}
	var content []any
	for _, block := range anthropicBlocks(turn) {
		content = append(content, block.whole)
	}
	message := s.anthropicMessage(content, anthropicStop(turn))
	message["usage"] = s.anthropicUsage(turn, outputTokens(turn), usageWhole)
	writeJSON(w, http.StatusOK, message)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", jsonType)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// errorObject is the API's error object of status and message: Anthropic's envelope, or OpenAI's
// on the two OpenAI APIs.
func errorObject(api API, status int, message string) any {
	if api == Anthropic {
		kind := "api_error"
		switch status {
		case http.StatusBadRequest:
			kind = "invalid_request_error"
		case http.StatusUnauthorized:
			kind = "authentication_error"
		case http.StatusForbidden:
			kind = "permission_error"
		case http.StatusNotFound:
			kind = "not_found_error"
		case http.StatusTooManyRequests:
			kind = "rate_limit_error"
		case 529:
			kind = "overloaded_error"
		}
		return map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}}
	}
	kind := "server_error"
	switch {
	case status == http.StatusTooManyRequests:
		kind = "rate_limit_error"
	case status == http.StatusUnauthorized:
		kind = "authentication_error"
	case status < 500:
		kind = "invalid_request_error"
	}
	return map[string]any{"error": map[string]any{"message": message, "type": kind, "param": nil, "code": nil}}
}

// refusedKey is the gateway's answer to a credential it does not take, on every API
// (testdata/captured/anthropic-error-401.json).
var refusedKey = map[string]any{"error": map[string]any{
	"message": "Authentication Error, Validation fails: modelfake takes another key",
	"type":    "auth_error", "param": "None", "code": "401",
}}

// forcedChoiceRefusers are the model families the gateway answers a forced tool choice for, an
// Anthropic tool_choice of "any" or "tool", with a 400: those it refused on 2026-12-18
// (testdata/captured/README.md, anthropic-tool-use-forced.json).
var forcedChoiceRefusers = []string{"claude-opus-5-5", "claude-sonnet-5-5"}

func refusesForcedChoice(model string) bool {
	return slices.ContainsFunc(forcedChoiceRefusers, func(family string) bool { return strings.Contains(model, family) })
}

// refusedForcedChoice is the gateway's answer to a forced tool choice on model
// (testdata/captured/anthropic-tool-use-forced.json), with a request id of the stand-in's own.
func refusedForcedChoice(model string) map[string]any {
	return map[string]any{"type": "error", "error": map[string]any{
		"type": "invalid_request_error",
		"message": `litellm.BadRequestError: AnthropicException - {"type":"error","error":{"type":"invalid_request_error",` +
			`"message":"tool_choice: type \"tool\" and \"any\" are not supported for this model."},"request_id":"req_modelfake"}` +
			"\n\nLiteLLM: model group '" + model + "' failed with the error above. No fallback was attempted.",
	}}
}

// cut is turn as an output bound leaves it: its last call's input, or its text where it makes no
// call, cut after CutAt bytes, at the start of a character.
func cut(turn Turn) Turn {
	if turn.CutAt <= 0 {
		return turn
	}
	if n := len(turn.Calls); n > 0 {
		calls := append([]Call(nil), turn.Calls...)
		calls[n-1].Input = cutText(calls[n-1].Input, turn.CutAt)
		turn.Calls = calls
		return turn
	}
	turn.Text = cutText(turn.Text, turn.CutAt)
	return turn
}

func cutText(text string, at int) string {
	if at >= len(text) {
		return text
	}
	for at > 0 && !utf8.RuneStart(text[at]) {
		at--
	}
	return text[:at]
}

// tokens counts text as the stand-in counts every token: four characters a token, at least one
// for any text.
func tokens(text string) int {
	return (len(text) + 3) / 4
}

// outputTokens is a turn's output tokens: Usage.Output, else what its content counts.
func outputTokens(turn Turn) int {
	if turn.Usage.Output > 0 {
		return turn.Usage.Output
	}
	text := turn.Text
	if turn.Thinking != nil {
		text += turn.Thinking.Text
	}
	for _, call := range turn.Calls {
		text += call.Name + call.Input
	}
	for _, r := range turn.Reasoning {
		text += r.Summary
	}
	return max(tokens(text), 1)
}

func (s *Stream) flush() {
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

// event writes one server-sent event: an `event:` line where name is set, and its data.
func (s *Stream) event(name string, data any) {
	body, err := json.Marshal(data)
	if err != nil {
		panic(err)
	}
	if name != "" {
		fmt.Fprintf(s.w, "event: %s\n", name)
	}
	fmt.Fprintf(s.w, "data: %s\n\n", body)
}

// ---- Anthropic Messages ------------------------------------------------------------------------

// anthropicBlock is one content block of an Anthropic answer: how a stream opens it, the deltas
// that write it, and the block whole, as an answer that is not streamed holds it.
type anthropicBlock struct {
	start  map[string]any
	deltas []map[string]any
	whole  map[string]any
}

var direct = map[string]any{"type": "direct"}

// anthropicBlocks are turn's blocks, in the order Anthropic writes them: thinking, the server web
// search and its result, the text (citing the search's first result where it searched), then
// each tool call. A turn with none of them is one empty text block.
func anthropicBlocks(turn Turn) []anthropicBlock {
	var blocks []anthropicBlock
	if t := turn.Thinking; t != nil {
		b := anthropicBlock{
			start: map[string]any{"type": "thinking", "thinking": "", "signature": ""},
			whole: map[string]any{"type": "thinking", "thinking": t.Text, "signature": t.Signature},
		}
		if t.Text != "" {
			b.deltas = append(b.deltas, map[string]any{"type": "thinking_delta", "thinking": t.Text})
		}
		b.deltas = append(b.deltas, map[string]any{"type": "signature_delta", "signature": t.Signature})
		blocks = append(blocks, b)
	}
	var citations []any
	if search := turn.Search; search != nil {
		id := newID("srvtoolu_modelfake_")
		query, _ := json.Marshal(map[string]string{"query": search.Query})
		blocks = append(blocks, anthropicBlock{
			start:  map[string]any{"type": "server_tool_use", "id": id, "name": "web_search", "input": map[string]any{}, "caller": direct},
			deltas: []map[string]any{{"type": "input_json_delta", "partial_json": string(query)}},
			whole:  map[string]any{"type": "server_tool_use", "id": id, "name": "web_search", "input": map[string]any{"query": search.Query}, "caller": direct},
		})
		results := []any{}
		for _, r := range search.Results {
			var age any
			if r.PageAge != "" {
				age = r.PageAge
			}
			results = append(results, map[string]any{
				"type": "web_search_result", "title": r.Title, "url": r.URL,
				"encrypted_content": "modelfake-encrypted-content", "page_age": age,
			})
		}
		result := map[string]any{"type": "web_search_tool_result", "tool_use_id": id, "content": results, "caller": direct}
		blocks = append(blocks, anthropicBlock{start: result, whole: result})
		if len(search.Results) > 0 {
			first := search.Results[0]
			citations = []any{map[string]any{
				"type": "web_search_result_location", "cited_text": search.Cited, "url": first.URL,
				"title": first.Title, "encrypted_index": "modelfake-encrypted-index",
			}}
		}
	}
	if turn.Text != "" || citations != nil || (turn.Thinking == nil && turn.Search == nil && len(turn.Calls) == 0) {
		b := anthropicBlock{
			start: map[string]any{"type": "text", "text": ""},
			whole: map[string]any{"type": "text", "text": turn.Text},
		}
		for _, citation := range citations {
			b.deltas = append(b.deltas, map[string]any{"type": "citations_delta", "citation": citation})
			b.whole["citations"] = citations
		}
		if turn.Text != "" {
			b.deltas = append(b.deltas, map[string]any{"type": "text_delta", "text": turn.Text})
		}
		blocks = append(blocks, b)
	}
	for _, call := range turn.Calls {
		var input any = map[string]any{}
		if json.Valid([]byte(call.Input)) {
			input = json.RawMessage(call.Input)
		}
		blocks = append(blocks, anthropicBlock{
			start: map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name, "input": map[string]any{}, "caller": direct},
			deltas: []map[string]any{
				{"type": "input_json_delta", "partial_json": ""},
				{"type": "input_json_delta", "partial_json": call.Input},
			},
			whole: map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name, "input": input, "caller": direct},
		})
	}
	return blocks
}

// anthropicStop is turn's stop_reason (Turn.Stop).
func anthropicStop(turn Turn) any {
	switch {
	case turn.Stop != "":
		return turn.Stop
	case turn.CutAt > 0:
		return "max_tokens"
	case len(turn.Calls) > 0:
		return "tool_use"
	default:
		return "end_turn"
	}
}

// anthropicMessage is a message object of content and stop, with no usage yet.
func (s *Stream) anthropicMessage(content []any, stop any) map[string]any {
	if content == nil {
		content = []any{}
	}
	return map[string]any{
		"model": s.model, "id": s.id, "type": "message", "role": "assistant", "content": content,
		"container": nil, "stop_reason": stop, "stop_sequence": nil, "stop_details": nil, "diagnostics": nil,
	}
}

// The three forms of an Anthropic usage member: a message_start's, with its cache detail and its
// service and no output detail; a message_delta's, with the output detail alone; and a whole
// message's, with both.
const (
	usageStart = iota
	usageDelta
	usageWhole
)

// anthropicUsage is the usage member of form, with output tokens and turn's thinking tokens and
// web searches.
func (s *Stream) anthropicUsage(turn Turn, output, form int) map[string]any {
	u := map[string]any{
		"input_tokens":                s.usage.Input,
		"cache_creation_input_tokens": s.usage.CacheWrite,
		"cache_read_input_tokens":     s.usage.CacheRead,
		"output_tokens":               output,
	}
	if form != usageDelta {
		u["cache_creation"] = map[string]any{"ephemeral_5m_input_tokens": s.usage.CacheWrite, "ephemeral_1h_input_tokens": 0}
		u["service_tier"], u["inference_geo"], u["speed"] = "standard", "global", "standard"
	}
	if form != usageStart {
		thinking := 0
		if turn.Thinking != nil {
			thinking = max(tokens(turn.Thinking.Text), 1)
		}
		u["output_tokens_details"] = map[string]any{"thinking_tokens": thinking}
		if turn.Search != nil {
			u["server_tool_use"] = map[string]any{"web_search_requests": 1, "web_fetch_requests": 0}
		}
	}
	return u
}

func (s *Stream) finishAnthropic(turn Turn) {
	for i, block := range anthropicBlocks(turn) {
		s.event("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": block.start})
		if i == 0 {
			s.event("ping", map[string]any{"type": "ping"})
		}
		for _, delta := range block.deltas {
			s.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": delta})
		}
		s.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
	}
	s.event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": anthropicStop(turn), "stop_sequence": nil, "stop_details": nil, "container": nil},
		"usage": s.anthropicUsage(turn, outputTokens(turn), usageDelta),
	})
	s.event("message_stop", map[string]any{"type": "message_stop"})
}

// ---- OpenAI Responses ----------------------------------------------------------------------------

// responsesEvent writes one Responses event of type typ: its members, its sequence number and the
// model, which the gateway adds to each.
func (s *Stream) responsesEvent(typ string, members map[string]any) {
	members["type"], members["sequence_number"], members["model"] = typ, s.seq, s.model
	s.seq++
	s.event("", members)
}

// response is the response object of a Responses event: its status, its output items and, once
// it ends, its usage, with the members the gateway's answers carry, those that echo the request
// among them.
func (s *Stream) response(status string, output []any, usage map[string]any) map[string]any {
	if output == nil {
		output = []any{}
	}
	effort := s.echo.effort
	if effort == "" {
		effort = "medium"
	}
	var summary any
	if s.echo.summary {
		summary = "detailed"
	}
	r := map[string]any{
		"id": s.id, "object": "response", "created_at": s.created, "model": s.model, "status": status, "output": output,
		"background": false, "frequency_penalty": 0.0, "presence_penalty": 0.0, "metadata": map[string]any{},
		"parallel_tool_calls": true, "temperature": 1.0, "top_p": 0.98, "truncation": "disabled", "store": s.echo.store,
		"service_tier": "auto", "top_logprobs": 0, "input_transformations": []any{}, "prompt_cache_retention": "24h",
		"image": map[string]any{"context_compression": "disabled"}, "access_programs": map[string]any{"cyber": "standard"},
		"safety_identifier": "modelfake-safety-identifier",
		"reasoning":         map[string]any{"effort": effort, "summary": summary, "context": "all_turns", "mode": "standard"},
		"tool_usage": map[string]any{
			"image_gen": map[string]any{
				"input_tokens": 0, "output_tokens": 0, "total_tokens": 0,
				"input_tokens_details":  map[string]any{"text_tokens": 0, "image_tokens": 0},
				"output_tokens_details": map[string]any{"image_tokens": 0, "text_tokens": 0},
			},
			"web_search": map[string]any{"num_requests": 0},
		},
		"tools": orRaw(s.echo.tools, "[]"), "tool_choice": orRaw(s.echo.toolChoice, `"auto"`),
		"text": orRaw(s.echo.text, `{"format":{"type":"text"},"verbosity":"medium"}`),
	}
	if s.echo.instructions != nil {
		r["instructions"] = s.echo.instructions
	}
	if s.echo.maxOutput != nil {
		r["max_output_tokens"] = s.echo.maxOutput
	}
	if usage != nil {
		r["usage"] = usage
	}
	if status == "completed" {
		r["completed_at"] = time.Now().Unix()
	}
	return r
}

func orRaw(raw json.RawMessage, otherwise string) json.RawMessage {
	if raw != nil {
		return raw
	}
	return json.RawMessage(otherwise)
}

// responsesItem is one output item: the item as response.output_item.added announces it and as
// response.output_item.done ends it, and the events between.
type responsesItem struct {
	added, done map[string]any
	between     func(s *Stream, index int)
}

// responsesItems are turn's output items in order: each reasoning item, followed, where it says
// so, by the next of the turn's calls as a computer_call or a function_call item; then the calls
// left, as function_call items; then the text, as a message.
func responsesItems(turn Turn, incomplete bool) []responsesItem {
	var items []responsesItem
	calls := turn.Calls
	status := "completed"
	if incomplete {
		status = "incomplete"
	}
	call := func(kind string) {
		if len(calls) == 0 {
			return
		}
		c := calls[0]
		calls = calls[1:]
		if kind == "computer_call" {
			var action any = map[string]any{}
			if json.Valid([]byte(c.Input)) {
				action = json.RawMessage(c.Input)
			}
			id := newID("cu_modelfake_")
			item := func(status string) map[string]any {
				return map[string]any{"type": "computer_call", "id": id, "call_id": c.ID, "action": action, "pending_safety_checks": []any{}, "status": status}
			}
			items = append(items, responsesItem{added: item("in_progress"), done: item("completed")})
			return
		}
		id := newID("fc_modelfake_")
		itemStatus := "completed"
		if incomplete && len(calls) == 0 {
			itemStatus = status
		}
		items = append(items, responsesItem{
			added: map[string]any{"type": "function_call", "id": id, "call_id": c.ID, "name": c.Name, "arguments": "", "status": "in_progress"},
			done:  map[string]any{"type": "function_call", "id": id, "call_id": c.ID, "name": c.Name, "arguments": c.Input, "status": itemStatus},
			between: func(s *Stream, index int) {
				s.responsesEvent("response.function_call_arguments.delta", map[string]any{"item_id": id, "output_index": index, "delta": c.Input, "obfuscation": "modelfake"})
				// The gateway finalizes a call's arguments also where the output bound cut them:
				// arguments-done carries the arguments as cut, and the item's status says the call
				// is incomplete (testdata/captured/responses-cut-function-call.sse).
				s.responsesEvent("response.function_call_arguments.done", map[string]any{"item_id": id, "output_index": index, "arguments": c.Input})
			},
		})
	}
	for _, r := range turn.Reasoning {
		id := r.ID
		if id == "" {
			id = newID("rs_modelfake_")
		}
		summary := []any{}
		if r.Summary != "" {
			summary = append(summary, map[string]any{"type": "summary_text", "text": r.Summary})
		}
		item := map[string]any{"type": "reasoning", "id": id, "summary": summary, "content": []any{}, "encrypted_content": r.EncryptedContent}
		items = append(items, responsesItem{added: item, done: item})
		if r.Follow != "" {
			call(r.Follow)
		}
	}
	for len(calls) > 0 {
		call("function_call")
	}
	if turn.Text != "" {
		id := newID("msg_modelfake_")
		text := turn.Text
		part := func(text string) map[string]any {
			return map[string]any{"type": "output_text", "text": text, "annotations": []any{}, "logprobs": []any{}}
		}
		items = append(items, responsesItem{
			added: map[string]any{"type": "message", "id": id, "role": "assistant", "status": "completed", "content": []any{}, "phase": "final_answer"},
			done:  map[string]any{"type": "message", "id": id, "role": "assistant", "status": status, "content": []any{part(text)}, "phase": "final_answer"},
			between: func(s *Stream, index int) {
				at := map[string]any{"item_id": id, "output_index": index, "content_index": 0}
				with := func(members map[string]any) map[string]any {
					for k, v := range at {
						members[k] = v
					}
					return members
				}
				s.responsesEvent("response.content_part.added", with(map[string]any{"part": part("")}))
				s.responsesEvent("response.output_text.delta", with(map[string]any{"delta": text, "logprobs": []any{}, "obfuscation": "modelfake"}))
				s.responsesEvent("response.output_text.done", with(map[string]any{"text": text, "logprobs": []any{}}))
				s.responsesEvent("response.content_part.done", with(map[string]any{"part": part(text)}))
			},
		})
	}
	return items
}

func (s *Stream) finishResponses(turn Turn) {
	stop := turn.Stop
	if stop == "" && turn.CutAt > 0 {
		stop = "incomplete"
	}
	items := responsesItems(turn, stop == "incomplete")
	var output []any
	for i, item := range items {
		s.responsesEvent("response.output_item.added", map[string]any{"output_index": i, "item": item.added})
		if item.between != nil {
			item.between(s, i)
		}
		s.responsesEvent("response.output_item.done", map[string]any{"output_index": i, "item": item.done})
		output = append(output, item.done)
	}
	out := outputTokens(turn)
	reasoning := 0
	for _, r := range turn.Reasoning {
		reasoning += max(tokens(r.Summary+r.EncryptedContent)/8, 1)
	}
	input := s.usage.Input + s.usage.CacheRead + s.usage.CacheWrite
	usage := map[string]any{
		"input_tokens": input,
		"input_tokens_details": map[string]any{
			"cached_tokens": s.usage.CacheRead, "cache_write_tokens": s.usage.CacheWrite,
			"cache_write_tokens_details": map[string]any{"ttl_30m_tokens": 0, "ttl_12h_tokens": s.usage.CacheWrite},
		},
		"output_tokens":         out,
		"output_tokens_details": map[string]any{"reasoning_tokens": reasoning},
		"total_tokens":          input + out,
		"cost":                  0.0,
	}
	switch stop {
	case "incomplete":
		// The gateway's incomplete response carries its cost and no completed_at
		// (testdata/captured/responses-incomplete.sse, responses-cut-function-call.sse).
		r := s.response("incomplete", output, usage)
		r["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
		s.responsesEvent("response.incomplete", map[string]any{"response": r})
	case "failed":
		r := s.response("failed", output, usage)
		r["error"] = map[string]any{"code": "server_error", "message": "modelfake: the turn failed the response"}
		s.responsesEvent("response.failed", map[string]any{"response": r})
	default:
		s.responsesEvent("response.completed", map[string]any{"response": s.response("completed", output, usage)})
	}
	fmt.Fprint(s.w, "data: [DONE]\n\n")
}

// ---- Chat Completions ------------------------------------------------------------------------------

// chunk writes one Chat Completions chunk of delta, finish and usage, with the members of extra.
func (s *Stream) chunk(delta map[string]any, finish string, usage, extra map[string]any) {
	choice := map[string]any{"index": 0, "delta": delta}
	if finish != "" {
		choice["finish_reason"] = finish
	}
	c := map[string]any{"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model, "choices": []any{choice}}
	if usage != nil {
		c["usage"] = usage
	}
	for key, value := range extra {
		c[key] = value
	}
	s.event("", c)
}

// vertexMetadata are the members the gateway writes beside a Gemini thought signature: Vertex
// AI's grounding, URL context, safety and citation metadata, none of them holding anything for a
// turn that searched nothing.
var vertexMetadata = map[string]any{
	"vertex_ai_grounding_metadata": []any{}, "vertex_ai_url_context_metadata": []any{},
	"vertex_ai_safety_ratings": []any{}, "vertex_ai_safety_results": []any{}, "vertex_ai_citation_metadata": []any{},
}

func (s *Stream) finishChat(turn Turn) {
	reasoning := ""
	signature := ""
	if turn.Thinking != nil {
		reasoning, signature = turn.Thinking.Text, turn.Thinking.Signature
	}
	first := map[string]any{"role": "assistant"}
	textSent := false
	if reasoning == "" && turn.Text != "" {
		first["content"] = turn.Text
		textSent = true
	}
	s.chunk(first, "", nil, nil)
	if reasoning != "" {
		s.chunk(map[string]any{"reasoning_content": reasoning}, "", nil, nil)
	}
	if turn.Text != "" && !textSent {
		s.chunk(map[string]any{"content": turn.Text}, "", nil, nil)
	}
	if signature != "" {
		s.chunk(map[string]any{"provider_specific_fields": map[string]any{"thought_signatures": []any{signature}}}, "", nil, vertexMetadata)
	}
	for i, call := range turn.Calls {
		s.chunk(map[string]any{"tool_calls": []any{map[string]any{
			"id": call.ID, "function": map[string]any{"arguments": "", "name": call.Name}, "type": "function", "index": i,
		}}}, "", nil, nil)
		s.chunk(map[string]any{"tool_calls": []any{map[string]any{
			"function": map[string]any{"arguments": call.Input}, "type": "function", "index": i,
		}}}, "", nil, nil)
	}
	finish := turn.Stop
	switch {
	case finish != "":
	case turn.CutAt > 0:
		finish = "length"
	case len(turn.Calls) > 0:
		finish = "tool_calls"
	default:
		finish = "stop"
	}
	s.chunk(map[string]any{}, finish, nil, nil)
	s.chunk(map[string]any{}, "", s.chatUsage(turn), nil)
	fmt.Fprint(s.w, "data: [DONE]\n\n")
}

// chatUsage is the usage chunk's usage, in the form the gateway gives the model's family: Gemini's
// counts its text tokens and names cached tokens only where there are some.
func (s *Stream) chatUsage(turn Turn) map[string]any {
	out := outputTokens(turn)
	reasoning := 0
	if turn.Thinking != nil && turn.Thinking.Text != "" {
		reasoning = max(tokens(turn.Thinking.Text), 1)
	}
	prompt := s.usage.Input + s.usage.CacheRead + s.usage.CacheWrite
	usage := map[string]any{"completion_tokens": out, "prompt_tokens": prompt, "total_tokens": prompt + out, "cost": 0.0}
	if strings.HasPrefix(s.model, "gemini") {
		usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": reasoning, "text_tokens": max(out-reasoning, 0)}
		details := map[string]any{"text_tokens": prompt}
		if s.usage.CacheRead > 0 {
			details["cached_tokens"] = s.usage.CacheRead
		}
		usage["prompt_tokens_details"] = details
		return usage
	}
	usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": reasoning}
	usage["prompt_tokens_details"] = map[string]any{"cached_tokens": s.usage.CacheRead}
	return usage
}
