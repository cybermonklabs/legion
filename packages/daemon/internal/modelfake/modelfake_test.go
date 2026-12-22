package modelfake_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols" // registers the SDKs agentloop runs Anthropic and Responses on

	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

// contractKey is the one key each API of a contract test's stand-in takes.
const contractKey = "modelfake-key-contract"

// capturedDir holds the model gateway's answers (testdata/captured/README.md).
const capturedDir = "testdata/captured"

// gatewayAnswer is one capture as manifest.tsv lists it: the status and Content-Type the gateway
// answered with, the body it sent and the request it answered.
type gatewayAnswer struct {
	answer
	request []byte
}

// answer is one HTTP answer: its status, its Content-Type and its body.
type answer struct {
	status      int
	contentType string
	body        []byte
}

// readCaptures reads manifest.tsv and each capture and request it lists, by the capture's file.
func readCaptures(t *testing.T) map[string]gatewayAnswer {
	t.Helper()
	manifest, err := os.ReadFile(filepath.Join(capturedDir, "manifest.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	captures := map[string]gatewayAnswer{}
	for i, line := range strings.Split(strings.TrimSpace(string(manifest)), "\n") {
		if i == 0 {
			continue // the header
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			t.Fatalf("manifest.tsv line %d holds %d fields, want 4: %q", i+1, len(fields), line)
		}
		status, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatalf("manifest.tsv line %d: status %q: %v", i+1, fields[1], err)
		}
		body, err := os.ReadFile(filepath.Join(capturedDir, fields[0]))
		if err != nil {
			t.Fatal(err)
		}
		request, err := os.ReadFile(filepath.Join(capturedDir, fields[3]))
		if err != nil {
			t.Fatal(err)
		}
		captures[fields[0]] = gatewayAnswer{answer: answer{status: status, contentType: fields[2], body: body}, request: request}
	}
	return captures
}

// captureRow is one capture and the stand-in's turn of the same kind: the API the capture is of,
// the key the row's request carries, and the turn the stand-in answers that request with.
type captureRow struct {
	file string
	api  modelfake.API
	key  string
	turn modelfake.Turn
}

// readNote is the one tool call the captures' tool turns make, as the stand-in's turns make it.
var readNote = modelfake.Call{ID: "call_contract_1", Name: "read_note", Input: `{"path":"NOTES.md"}`}

var captureRows = []captureRow{
	{file: "anthropic-text.sse", api: modelfake.Anthropic, key: contractKey, turn: modelfake.Turn{Text: "plum"}},
	{file: "anthropic-tool-use.sse", api: modelfake.Anthropic, key: contractKey, turn: modelfake.Turn{Calls: []modelfake.Call{readNote}}},
	{file: "anthropic-thinking.sse", api: modelfake.Anthropic, key: contractKey, turn: modelfake.Turn{
		Thinking: &modelfake.Thinking{Text: "Count the multiples of 7 and of 11, less those of 77, less those of 13 among them.", Signature: "c2lnbmF0dXJlLW9mLXRoZS10aGlua2luZw=="},
		Text:     "1924",
	}},
	{file: "anthropic-web-search.json", api: modelfake.Anthropic, key: contractKey, turn: modelfake.Turn{
		Search: &modelfake.Search{
			Query: "latest stable Go release",
			Results: []modelfake.SearchResult{
				{URL: "https://go.dev/doc/devel/release", Title: "Release History - The Go Programming Language", PageAge: "3 days ago"},
				{URL: "https://go.dev/dl/", Title: "All releases - The Go Programming Language"},
			},
			Cited: "go1.27.5 (released 2026-12-02) includes security fixes.",
		},
		Text: "The latest stable Go release is go1.27.5.",
	}},
	{file: "anthropic-tool-use-forced.json", api: modelfake.Anthropic, key: contractKey, turn: modelfake.Turn{Calls: []modelfake.Call{readNote}}},
	{file: "anthropic-error-401.json", api: modelfake.Anthropic, key: "a-key-of-another-audience", turn: modelfake.Turn{Text: "unused"}},
	{file: "responses-function-call.sse", api: modelfake.Responses, key: contractKey, turn: modelfake.Turn{Calls: []modelfake.Call{readNote}}},
	{file: "responses-reasoning-text.sse", api: modelfake.Responses, key: contractKey, turn: modelfake.Turn{
		Reasoning: []modelfake.Reasoning{{ID: "rs_contract_1", EncryptedContent: "ZW5jcnlwdGVkLXJlYXNvbmluZw=="}},
		Text:      "391",
	}},
	{file: "chat-tool-calls.sse", api: modelfake.Chat, key: contractKey, turn: modelfake.Turn{
		Thinking: &modelfake.Thinking{Text: "I read the note with the read_note tool."},
		Calls:    []modelfake.Call{readNote},
	}},
	{file: "chat-text.sse", api: modelfake.Chat, key: contractKey, turn: modelfake.Turn{
		Text:     "plum",
		Thinking: &modelfake.Thinking{Signature: "dGhvdWdodC1zaWduYXR1cmU="},
	}},
	{file: "responses-incomplete.sse", api: modelfake.Responses, key: contractKey, turn: modelfake.Turn{
		Reasoning: []modelfake.Reasoning{{ID: "rs_contract_1", EncryptedContent: "ZW5jcnlwdGVkLXJlYXNvbmluZw=="}},
		Stop:      "incomplete",
	}},
	{file: "responses-cut-function-call.sse", api: modelfake.Responses, key: contractKey, turn: modelfake.Turn{
		Reasoning: []modelfake.Reasoning{{ID: "rs_contract_1", EncryptedContent: "ZW5jcnlwdGVkLXJlYXNvbmluZw=="}},
		Calls:     []modelfake.Call{{ID: "call_contract_cut", Name: "reply", Input: `{"text":"The sea begins wherever the land ends."}`}},
		CutAt:     24,
	}},
}

// apiPath is the path a client of api adds to its base URL (modelfake.Fake.BaseURL).
func apiPath(api modelfake.API) string {
	switch api {
	case modelfake.Anthropic:
		return "/v1/messages"
	case modelfake.Responses:
		return "/responses"
	default:
		return "/chat/completions"
	}
}

// askStandIn sends request, with row's key, to a stand-in that answers every request of row's API
// with row's turn, and answers what the stand-in answered.
func askStandIn(t *testing.T, row captureRow, request []byte) answer {
	t.Helper()
	fake := modelfake.Start(t, modelfake.Options{Keys: map[modelfake.API]string{row.api: contractKey}})
	fake.Script(modelfake.Rule{API: row.api, Turn: row.turn})
	return send(t, fake, row.api, row.key, apiPath(row.api), request)
}

// send posts body to path under fake's base URL for api, with key as the API sends one (none when
// empty), and answers what the stand-in answered.
func send(t *testing.T, fake *modelfake.Fake, api modelfake.API, key, path string, body []byte) answer {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, fake.BaseURL(api, "contract")+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	switch {
	case key == "":
	case api == modelfake.Anthropic:
		req.Header.Set("x-api-key", key)
	default:
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if api == modelfake.Anthropic {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{status: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: got}
}

// TestEachTurnHasTheShapeOfTheGatewaysAnswer holds the stand-in to the model gateway's answers:
// for each capture, the stand-in answers the capture's own request with its turn of the same kind,
// and the two answers have the same status and Content-Type; the same order of events, with their
// `event:` lines, a run of deltas of one kind counted once (runsOf); the same key paths in each
// event, with the same JSON types, the same values of the members a decoder branches on and the
// same order of typed array elements (pathsOf); and the same stop reason. No other value, no id,
// text or time, is compared.
func TestEachTurnHasTheShapeOfTheGatewaysAnswer(t *testing.T) {
	captures := readCaptures(t)
	if len(captures) != len(captureRows) {
		t.Errorf("manifest.tsv lists %d captures, and the test has %d rows", len(captures), len(captureRows))
	}
	for _, row := range captureRows {
		t.Run(row.file, func(t *testing.T) {
			captured, ok := captures[row.file]
			if !ok {
				t.Fatalf("manifest.tsv lists no %s", row.file)
			}
			for _, diff := range shapeDiffs(row.api, captured.answer, askStandIn(t, row, captured.request)) {
				t.Error(diff)
			}
		})
	}
}

// TestAChangedShapeFailsItsRow is the contract's planted faults: a capture changed in one event, one
// key, one value a decoder branches on, the order of its events or blocks, or a repeated event
// fails the comparison of TestEachTurnHasTheShapeOfTheGatewaysAnswer, which names what changed,
// while the capture as taken passes it.
func TestAChangedShapeFailsItsRow(t *testing.T) {
	captures := readCaptures(t)
	for _, plant := range []struct {
		name, file, names string
		change            func([]byte) []byte
	}{
		{
			name: "content_block_stop renamed", file: "anthropic-thinking.sse", names: "content_block_stop",
			change: func(body []byte) []byte {
				return bytes.ReplaceAll(body, []byte("content_block_stop"), []byte("content_block_end"))
			},
		},
		{
			name: "encrypted_content taken out", file: "responses-reasoning-text.sse", names: "encrypted_content",
			change: func(body []byte) []byte {
				return regexp.MustCompile(`,?"encrypted_content":"[^"]*"`).ReplaceAll(body, nil)
			},
		},
		{
			name: "a text delta made a thinking delta", file: "anthropic-text.sse", names: "thinking_delta",
			change: replace(`"type":"text_delta"`, `"type":"thinking_delta"`),
		},
		{
			name: "a text block made a thinking block", file: "anthropic-text.sse", names: "content_block.type",
			change: replace(`"content_block":{"type":"text"`, `"content_block":{"type":"thinking"`),
		},
		{
			name: "every event line taken out", file: "anthropic-text.sse", names: "event:",
			change: func(body []byte) []byte {
				return regexp.MustCompile(`(?m)^event:.*\n`).ReplaceAll(body, nil)
			},
		},
		{
			name: "message_stop sent twice", file: "anthropic-text.sse", names: "message_stop",
			change: repeatEvent(`"type":"message_stop"`),
		},
		{
			name: "the signature delta moved before the thinking", file: "anthropic-thinking.sse", names: "signature_delta",
			change: moveEvent(`"type":"signature_delta"`, `"type":"thinking_delta"`),
		},
		{
			name: "a reasoning item made a message", file: "responses-reasoning-text.sse", names: "item.type",
			change: replace(`"type":"reasoning"`, `"type":"message"`),
		},
		{
			name: "an added call's status made completed", file: "responses-function-call.sse", names: "item.status",
			change: func(body []byte) []byte {
				return regexp.MustCompile(`("type":"function_call",[^{}]*"status":)"in_progress"`).ReplaceAll(body, []byte(`${1}"completed"`))
			},
		},
		{
			name: "a chunk made a whole completion", file: "chat-text.sse", names: `object: the gateway's is "chat.completion"`,
			change: replace(`"object":"chat.completion.chunk"`, `"object":"chat.completion"`),
		},
		{
			name: "a tool call's type made custom", file: "chat-tool-calls.sse", names: "tool_calls[].type",
			change: func(body []byte) []byte {
				return regexp.MustCompile(`("tool_calls":\[\{[^\]]*"type":)"function"`).ReplaceAll(body, []byte(`${1}"custom"`))
			},
		},
		{
			name: "the blocks in reverse order", file: "anthropic-web-search.json", names: "content: the gateway's is array of text,",
			change: func(body []byte) []byte {
				var answer map[string]json.RawMessage
				var content []json.RawMessage
				if json.Unmarshal(body, &answer) != nil || json.Unmarshal(answer["content"], &content) != nil {
					return body
				}
				slices.Reverse(content)
				answer["content"], _ = json.Marshal(content)
				changed, _ := json.Marshal(answer)
				return changed
			},
		},
	} {
		t.Run(plant.name, func(t *testing.T) {
			captured := captures[plant.file]
			row := rowOf(t, plant.file)
			got := askStandIn(t, row, captured.request)
			if diffs := shapeDiffs(row.api, captured.answer, got); len(diffs) > 0 {
				t.Fatalf("the capture as taken fails its row, so the change is no test of it:\n%s", strings.Join(diffs, "\n"))
			}
			changed := captured.answer
			changed.body = plant.change(captured.body)
			if bytes.Equal(changed.body, captured.body) {
				t.Fatalf("the change left %s as it was", plant.file)
			}
			diffs := shapeDiffs(row.api, changed, got)
			named := slices.IndexFunc(diffs, func(diff string) bool { return strings.Contains(diff, plant.names) })
			if named < 0 {
				t.Fatalf("%s with %s: the row's comparison names no %s; it says:\n%s", plant.file, plant.name, plant.names, strings.Join(diffs, "\n"))
			}
			t.Logf("%s with %s fails its row: %s", plant.file, plant.name, diffs[named])
		})
	}
}

// replace is a planted change that replaces each from in a capture with to.
func replace(from, to string) func([]byte) []byte {
	return func(body []byte) []byte { return bytes.ReplaceAll(body, []byte(from), []byte(to)) }
}

// moveEvent is a planted change that moves a stream's first event holding what to just before its
// first event holding before; it leaves a stream where what does not follow before as it is.
func moveEvent(what, before string) func([]byte) []byte {
	return func(body []byte) []byte {
		events := strings.Split(string(body), "\n\n")
		from := slices.IndexFunc(events, func(e string) bool { return strings.Contains(e, what) })
		to := slices.IndexFunc(events, func(e string) bool { return strings.Contains(e, before) })
		if from < 0 || to < 0 || to > from {
			return body
		}
		moved := events[from]
		events = slices.Insert(slices.Delete(events, from, from+1), to, moved)
		return []byte(strings.Join(events, "\n\n"))
	}
}

// repeatEvent is a planted change that sends a stream's first event holding what twice.
func repeatEvent(what string) func([]byte) []byte {
	return func(body []byte) []byte {
		events := strings.Split(string(body), "\n\n")
		at := slices.IndexFunc(events, func(e string) bool { return strings.Contains(e, what) })
		if at < 0 {
			return body
		}
		return []byte(strings.Join(slices.Insert(events, at, events[at]), "\n\n"))
	}
}

// TestAComputerCallHasTheFieldsOfOpenAIsSchema holds the one item no capture shows, since the
// gateway serves no computer use, to OpenAI's published OpenAPI document: the computer_call item
// a reasoning item is followed by carries every member ComputerToolCall requires and no member it
// does not name, as openai/openai-openapi's openapi.yaml at commit
// 1c2902a03821b09497e07aac5182d20ab7ea1546 (components.schemas.ComputerToolCall) gives them.
func TestAComputerCallHasTheFieldsOfOpenAIsSchema(t *testing.T) {
	required := []string{"type", "id", "call_id", "pending_safety_checks", "status"}
	named := append([]string{"action", "actions"}, required...)
	row := captureRow{api: modelfake.Responses, key: contractKey, turn: modelfake.Turn{
		Reasoning: []modelfake.Reasoning{{ID: "rs_contract_1", EncryptedContent: "ZW5jcnlwdGVk", Follow: "computer_call"}},
		Calls:     []modelfake.Call{{ID: "call_contract_cu", Name: "computer", Input: `{"type":"click","button":"left","x":10,"y":20}`}},
	}}
	got := askStandIn(t, row, []byte(`{"model":"gpt-6.1-sol","stream":true,"input":"Click the button."}`))
	items := 0
	for _, e := range readEvents(got.body) {
		var event struct {
			Type string         `json:"type"`
			Item map[string]any `json:"item"`
		}
		if json.Unmarshal([]byte(e.data), &event) != nil || event.Item["type"] != "computer_call" {
			continue
		}
		items++
		for _, key := range required {
			if _, ok := event.Item[key]; !ok {
				t.Errorf("%s: the computer_call item lacks %s, which ComputerToolCall requires: %v", event.Type, key, event.Item)
			}
		}
		for key := range event.Item {
			if !slices.Contains(named, key) {
				t.Errorf("%s: the computer_call item holds %s, which ComputerToolCall does not name: %v", event.Type, key, event.Item)
			}
		}
	}
	if items != 2 {
		t.Errorf("the stream holds %d computer_call items; want the one item added and done:\n%s", items, got.body)
	}
}

// TestTheCacheKeysOnThePrefixTheProviderReads holds the stand-in's prompt cache to the prefix each
// provider caches. Anthropic hashes the tools, then the system prompt, then the messages, a change
// to the tools invalidates the whole cache, and it writes and reads the cache only at a breakpoint,
// so a breakpoint on a block that changes reads nothing
// (https://platform.claude.com/docs/en/build-with-claude/prompt-caching); OpenAI caches the tools
// and the structured-output format with the messages, so each must be the same for a hit
// (https://platform.openai.com/docs/guides/prompt-caching). On each API the same request again
// reads cached tokens, and one that changes only its tools reads none; on the two OpenAI APIs, one
// that changes only its output format reads none; on Anthropic, one whose marked system block
// changes reads none.
func TestTheCacheKeysOnThePrefixTheProviderReads(t *testing.T) {
	const system = "You read the repository's notes with the read_note tool."
	user := map[string]any{"role": "user", "content": "Read the note NOTES.md."}
	request := func(api modelfake.API, tool, format, now string) []byte {
		var r map[string]any
		switch api {
		case modelfake.Anthropic:
			// Written by hand so the block's cache_control follows its text, as Anthropic's SDKs
			// write it: the mark then covers the text.
			block, err := json.Marshal(system + " It is now " + now + ".")
			if err != nil {
				t.Fatal(err)
			}
			r = map[string]any{
				"model": "claude-sonnet-5-5", "max_tokens": 64, "stream": true,
				"tools":    []any{map[string]any{"name": tool, "description": "Read one note.", "input_schema": map[string]any{"type": "object"}}},
				"system":   json.RawMessage(`[{"type":"text","text":` + string(block) + `,"cache_control":{"type":"ephemeral"}}]`),
				"messages": []any{user},
			}
		case modelfake.Responses:
			r = map[string]any{
				"model": "gpt-6.1-sol", "stream": true, "instructions": system,
				"tools": []any{map[string]any{"type": "function", "name": tool, "parameters": map[string]any{"type": "object"}}},
				"text":  map[string]any{"format": map[string]any{"type": format}},
				"input": []any{user},
			}
		default:
			r = map[string]any{
				"model": "kimi-k3.1-pro", "stream": true,
				"tools":           []any{map[string]any{"type": "function", "function": map[string]any{"name": tool, "parameters": map[string]any{"type": "object"}}}},
				"response_format": map[string]any{"type": format},
				"messages":        []any{map[string]any{"role": "system", "content": system}, user},
			}
		}
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	for _, api := range []modelfake.API{modelfake.Anthropic, modelfake.Responses, modelfake.Chat} {
		t.Run(string(api), func(t *testing.T) {
			for _, leg := range []struct {
				name, tool, format, now string
				reads                   bool
			}{
				{"the same request", "read_note", "text", "09:00", true},
				{"another tool", "read_file", "text", "09:00", false},
				{"another output format", "read_note", "json_object", "09:00", false},
				{"a mark on a block that changes", "read_note", "text", "09:01", false},
			} {
				switch {
				case api == modelfake.Anthropic && leg.format != "text":
					continue // the request's format is no part of Anthropic's prefix here
				case api != modelfake.Anthropic && leg.now != "09:00":
					continue // the OpenAI APIs set no mark
				}
				t.Run(leg.name, func(t *testing.T) {
					fake := modelfake.Start(t, modelfake.Options{Keys: map[modelfake.API]string{api: contractKey}})
					fake.Script(modelfake.Rule{API: api, Turn: modelfake.Turn{Text: "plum"}})
					first := cachedTokens(t, api, send(t, fake, api, contractKey, apiPath(api), request(api, "read_note", "text", "09:00")))
					second := cachedTokens(t, api, send(t, fake, api, contractKey, apiPath(api), request(api, leg.tool, leg.format, leg.now)))
					if first != 0 || (second > 0) != leg.reads {
						t.Errorf("the first request read %d cached tokens and the second %d; want none, then some: %v", first, second, leg.reads)
					}
				})
			}
		})
	}
}

// TestAnAnthropicMarkMovedToTheNextTurnReadsTheTurnBefore holds the stand-in to how a conversation
// uses Anthropic's cache: each turn marks its last message, so the next turn's request no longer
// marks that message but starts with what the turn before wrote at it, and reads it.
func TestAnAnthropicMarkMovedToTheNextTurnReadsTheTurnBefore(t *testing.T) {
	const head = `{"model":"claude-sonnet-5-5","max_tokens":64,"stream":true,"system":"You read the repository's notes.","messages":[`
	marked := func(text string) string {
		return `{"role":"user","content":[{"type":"text","text":"` + text + `","cache_control":{"type":"ephemeral"}}]}`
	}
	fake := modelfake.Start(t, modelfake.Options{Keys: map[modelfake.API]string{modelfake.Anthropic: contractKey}})
	fake.Script(modelfake.Rule{API: modelfake.Anthropic, Turn: modelfake.Turn{Text: "plum"}})
	first := cachedTokens(t, modelfake.Anthropic, send(t, fake, modelfake.Anthropic, contractKey, "/v1/messages",
		[]byte(head+marked("Read the note NOTES.md.")+`]}`)))
	second := cachedTokens(t, modelfake.Anthropic, send(t, fake, modelfake.Anthropic, contractKey, "/v1/messages",
		[]byte(head+`{"role":"user","content":[{"type":"text","text":"Read the note NOTES.md."}]},`+
			`{"role":"assistant","content":[{"type":"text","text":"plum"}]},`+marked("And the next one?")+`]}`)))
	if first != 0 || second == 0 {
		t.Errorf("the first turn read %d cached tokens and the next %d; want none, then what the first wrote", first, second)
	}
}

// cachedTokens are the cached tokens a streamed answer of api reports: Anthropic's
// cache_read_input_tokens, a Responses usage's cached tokens, or a Chat usage's.
func cachedTokens(t *testing.T, api modelfake.API, got answer) int {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("the stand-in answered %d: %s", got.status, got.body)
	}
	cached := -1
	for _, e := range readEvents(got.body) {
		var event struct {
			Message  struct{ Usage map[string]any } `json:"message"`
			Response struct {
				Usage struct {
					Details map[string]any `json:"input_tokens_details"`
				} `json:"usage"`
			} `json:"response"`
			Usage *struct {
				Details map[string]any `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(e.data), &event) != nil {
			continue
		}
		var n any
		switch {
		case api == modelfake.Anthropic && event.Message.Usage != nil:
			n = event.Message.Usage["cache_read_input_tokens"]
		case api == modelfake.Responses && event.Response.Usage.Details != nil:
			n = event.Response.Usage.Details["cached_tokens"]
		case api == modelfake.Chat && event.Usage != nil:
			n = event.Usage.Details["cached_tokens"]
		}
		if f, ok := n.(float64); ok {
			cached = int(f)
		}
	}
	if cached < 0 {
		t.Fatalf("the answer reports no cached tokens:\n%s", got.body)
	}
	return cached
}

// TestTheKeyIsReadBeforeTheRequest holds the stand-in to the gateway's order: the gateway checks
// the credential before it reads anything of the request (README.md beside the captures), so a
// request of an API with a key that carries another key, or none, is answered with the gateway's
// refusal (anthropic-error-401.json), whatever its path or body.
func TestTheKeyIsReadBeforeTheRequest(t *testing.T) {
	refusal := readCaptures(t)["anthropic-error-401.json"]
	fake := modelfake.Start(t, modelfake.Options{Keys: map[modelfake.API]string{modelfake.Anthropic: contractKey}})
	valid := []byte(`{"model":"claude-sonnet-5-5","max_tokens":64,"messages":[{"role":"user","content":"Hello."}]}`)
	for _, leg := range []struct {
		name, key, path string
		body            []byte
	}{
		{"no credential", "", "/v1/messages", valid},
		{"another key and a body that is no JSON", "a-key-of-another-audience", "/v1/messages", []byte("no JSON")},
		{"another key on a path the stand-in serves no call on", "a-key-of-another-audience", "/v1/nothing", valid},
	} {
		t.Run(leg.name, func(t *testing.T) {
			got := send(t, fake, modelfake.Anthropic, leg.key, leg.path, leg.body)
			for _, diff := range shapeDiffs(modelfake.Anthropic, refusal.answer, got) {
				t.Errorf("%s (%s)", diff, got.body)
			}
		})
	}
}

func rowOf(t *testing.T, file string) captureRow {
	t.Helper()
	for _, row := range captureRows {
		if row.file == file {
			return row
		}
	}
	t.Fatalf("no row of %s", file)
	return captureRow{}
}

// shapeDiffs compares the gateway's answer want with the stand-in's got, and says each way they
// differ in shape.
func shapeDiffs(api modelfake.API, want, got answer) []string {
	var diffs []string
	if want.status != got.status {
		diffs = append(diffs, fmt.Sprintf("status: the gateway answered %d, the stand-in %d (%.300s)", want.status, got.status, got.body))
	}
	if want.contentType != got.contentType {
		diffs = append(diffs, fmt.Sprintf("Content-Type: the gateway answered %q, the stand-in %q", want.contentType, got.contentType))
	}
	if len(diffs) > 0 {
		return diffs
	}
	if strings.HasPrefix(want.contentType, "text/event-stream") {
		return streamDiffs(api, want.body, got.body)
	}
	return documentDiffs(want.body, got.body)
}

// event is one server-sent event: its name, when an `event:` line gives one, and its data.
type event struct {
	name string
	data string
}

// readEvents splits a stream into its events.
func readEvents(body []byte) []event {
	var events []event
	for _, block := range strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n\n") {
		var e event
		var data []string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event:"):
				e.name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		if e.name == "" && len(data) == 0 {
			continue
		}
		e.data = strings.Join(data, "\n")
		events = append(events, e)
	}
	return events
}

// run is a run of events of one kind, and the JSON values of their data.
type run struct {
	kind   string
	values []any
}

// runsOf reads a stream's events as runs (kindOf), each event's data decoded: consecutive deltas
// of one kind are one run, since how many deltas write a block is the model's choice and not the
// API's (joins); every other event is a run of its own, so an event sent twice is two runs.
func runsOf(api modelfake.API, body []byte) ([]run, error) {
	var runs []run
	for i, e := range readEvents(body) {
		var value any
		kind := "[DONE]"
		if e.data != "[DONE]" {
			decoder := json.NewDecoder(strings.NewReader(e.data))
			decoder.UseNumber()
			if err := decoder.Decode(&value); err != nil {
				return nil, fmt.Errorf("event %d (%s) holds no JSON: %v: %.200s", i+1, e.name, err, e.data)
			}
			kind = kindOf(api, e.name, value)
		}
		if n := len(runs); n > 0 && runs[n-1].kind == kind && joins(api, kind) {
			runs[n-1].values = append(runs[n-1].values, value)
			continue
		}
		runs = append(runs, run{kind: kind, values: []any{value}})
	}
	return runs, nil
}

// joins is whether consecutive events of kind are one run: an Anthropic content block's deltas,
// a Responses event that ends in .delta, or a Chat chunk that carries a delta.
func joins(api modelfake.API, kind string) bool {
	if api == modelfake.Chat {
		return kind != "chunk:usage" && kind != "chunk:finish" && kind != "chunk:no-choice"
	}
	return strings.Contains(kind, "content_block_delta/") || strings.HasSuffix(kind, ".delta")
}

// kindOf is an event's kind. On Anthropic and Responses it is its data's type (or its name, where
// the data has none), and the type of its delta where the delta has one, as Anthropic's do; it
// starts with `event:` where an `event:` line names the event, with that name where it differs
// from the type. On Chat, which names no event, it is the chunk's usage, its finish, or the
// members of its delta.
func kindOf(api modelfake.API, name string, value any) string {
	object, _ := value.(map[string]any)
	typ, _ := object["type"].(string)
	if api != modelfake.Chat {
		kind := typ
		if kind == "" {
			kind = name
		}
		if delta, ok := object["delta"].(map[string]any); ok {
			if deltaType, ok := delta["type"].(string); ok {
				kind += "/" + deltaType
			}
		}
		switch {
		case name == "":
			return kind
		case name == typ || typ == "":
			return "event:" + kind
		default:
			return "event:" + name + "|" + kind
		}
	}
	if usage, ok := object["usage"]; ok && usage != nil {
		return "chunk:usage"
	}
	choices, _ := object["choices"].([]any)
	if len(choices) == 0 {
		return "chunk:no-choice"
	}
	choice, _ := choices[0].(map[string]any)
	if finish, ok := choice["finish_reason"]; ok && finish != nil {
		return "chunk:finish"
	}
	delta, _ := choice["delta"].(map[string]any)
	keys := make([]string, 0, len(delta))
	for key := range delta {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return "chunk:" + strings.Join(keys, "+")
}

// streamDiffs compares two streams: the order of their runs, each run's key paths and types, and
// the stop reason.
func streamDiffs(api modelfake.API, want, got []byte) []string {
	wantRuns, err := runsOf(api, want)
	if err != nil {
		return []string{"the gateway's stream: " + err.Error()}
	}
	gotRuns, err := runsOf(api, got)
	if err != nil {
		return []string{"the stand-in's stream: " + err.Error()}
	}
	wantKinds, gotKinds := kinds(wantRuns), kinds(gotRuns)
	if !slices.Equal(wantKinds, gotKinds) {
		i := 0
		for i < len(wantKinds) && i < len(gotKinds) && wantKinds[i] == gotKinds[i] {
			i++
		}
		at := func(kinds []string) string {
			if i < len(kinds) {
				return kinds[i]
			}
			return "nothing"
		}
		return []string{fmt.Sprintf("event %d: the gateway sent %s where the stand-in sent %s\n  gateway:  %s\n  stand-in: %s",
			i+1, at(wantKinds), at(gotKinds), strings.Join(wantKinds, " "), strings.Join(gotKinds, " "))}
	}
	var diffs []string
	for i := range wantRuns {
		for _, diff := range pathDiffs(pathsOf(wantRuns[i].values...), pathsOf(gotRuns[i].values...)) {
			diffs = append(diffs, fmt.Sprintf("event %d (%s): %s", i+1, wantRuns[i].kind, diff))
		}
	}
	if w, g := streamStop(api, wantRuns), streamStop(api, gotRuns); w != g {
		diffs = append(diffs, fmt.Sprintf("stop: the gateway's stream stops for %q, the stand-in's for %q", w, g))
	}
	return diffs
}

func kinds(runs []run) []string {
	kinds := make([]string, len(runs))
	for i, r := range runs {
		kinds[i] = r.kind
	}
	return kinds
}

// streamStop is why a stream ends: Anthropic's stop_reason, a Responses response's status and the
// reason it is incomplete, or Chat's finish_reason.
func streamStop(api modelfake.API, runs []run) string {
	stop := ""
	for _, r := range runs {
		for _, value := range r.values {
			object, _ := value.(map[string]any)
			switch api {
			case modelfake.Anthropic:
				if delta, ok := object["delta"].(map[string]any); ok && object["type"] == "message_delta" {
					stop = fmt.Sprint(delta["stop_reason"])
				}
			case modelfake.Responses:
				if response, ok := object["response"].(map[string]any); ok {
					stop = fmt.Sprint(response["status"])
					if details, ok := response["incomplete_details"].(map[string]any); ok {
						stop += "/" + fmt.Sprint(details["reason"])
					}
				}
			default:
				choices, _ := object["choices"].([]any)
				for _, c := range choices {
					choice, _ := c.(map[string]any)
					if finish, ok := choice["finish_reason"]; ok && finish != nil {
						stop = fmt.Sprint(finish)
					}
				}
			}
		}
	}
	return stop
}

// documentDiffs compares two whole JSON answers: their key paths and types, and the stop reason.
func documentDiffs(want, got []byte) []string {
	decode := func(body []byte) (any, error) {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		return value, decoder.Decode(&value)
	}
	wantValue, err := decode(want)
	if err != nil {
		return []string{fmt.Sprintf("the gateway's answer holds no JSON: %v", err)}
	}
	gotValue, err := decode(got)
	if err != nil {
		return []string{fmt.Sprintf("the stand-in's answer holds no JSON: %v: %.300s", err, got)}
	}
	diffs := pathDiffs(pathsOf(wantValue), pathsOf(gotValue))
	stop := func(value any) string {
		object, _ := value.(map[string]any)
		return fmt.Sprint(object["stop_reason"])
	}
	if w, g := stop(wantValue), stop(gotValue); w != g {
		diffs = append(diffs, fmt.Sprintf("stop: the gateway's answer stops for %q, the stand-in's for %q", w, g))
	}
	return diffs
}

// discriminators are the members whose value a provider's SDK branches on: what a block, an item,
// an event or an object is, what state an item is in, who speaks, and why a turn stopped. pathsOf
// keeps their string values; it keeps no other value, so ids, text and times are not compared.
var discriminators = map[string]bool{"type": true, "object": true, "role": true, "status": true, "stop_reason": true, "finish_reason": true}

// pathsOf is each key path of values, with what it holds there: an object's member as
// `<object>.<key>`, an array's elements as `<array>[]`. What a path holds is its JSON type; a
// discriminator's string value, quoted, in place of `string`; and for an array whose elements
// carry a type, `array of` the order of those types, a run of one type counted once, as the deltas
// of a stream are.
func pathsOf(values ...any) map[string]map[string]bool {
	paths := map[string]map[string]bool{}
	var walk func(path, key string, value any)
	walk = func(path, key string, value any) {
		if path != "" {
			if paths[path] == nil {
				paths[path] = map[string]bool{}
			}
			paths[path][holds(key, value)] = true
		}
		switch v := value.(type) {
		case map[string]any:
			for key, member := range v {
				if path == "" {
					walk(key, key, member)
				} else {
					walk(path+"."+key, key, member)
				}
			}
		case []any:
			for _, element := range v {
				walk(path+"[]", "", element)
			}
		}
	}
	for _, value := range values {
		walk("", "", value)
	}
	return paths
}

// holds is what pathsOf keeps of value, the member key holds.
func holds(key string, value any) string {
	switch v := value.(type) {
	case string:
		if discriminators[key] {
			return strconv.Quote(v)
		}
	case []any:
		var order []string
		for _, element := range v {
			object, _ := element.(map[string]any)
			if typ, ok := object["type"].(string); ok && (len(order) == 0 || order[len(order)-1] != typ) {
				order = append(order, typ)
			}
		}
		if len(order) > 0 {
			return "array of " + strings.Join(order, ", ")
		}
	}
	return jsonType(value)
}

func jsonType(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case json.Number:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	default:
		return "object"
	}
}

// pathDiffs says each path one side holds and the other does not, and each path whose types differ.
func pathDiffs(want, got map[string]map[string]bool) []string {
	types := func(set map[string]bool) string {
		names := make([]string, 0, len(set))
		for name := range set {
			names = append(names, name)
		}
		slices.Sort(names)
		return strings.Join(names, " or ")
	}
	var diffs []string
	for path, wantTypes := range want {
		gotTypes, ok := got[path]
		switch {
		case !ok:
			diffs = append(diffs, fmt.Sprintf("%s: the gateway's holds %s, the stand-in's none", path, types(wantTypes)))
		case types(wantTypes) != types(gotTypes):
			diffs = append(diffs, fmt.Sprintf("%s: the gateway's is %s, the stand-in's %s", path, types(wantTypes), types(gotTypes)))
		}
	}
	for path, gotTypes := range got {
		if _, ok := want[path]; !ok {
			diffs = append(diffs, fmt.Sprintf("%s: the stand-in's holds %s, the gateway's none", path, types(gotTypes)))
		}
	}
	slices.Sort(diffs)
	return diffs
}

// loopAPI is one API as agentloop runs it: the stand-in's API, agentloop's protocol and the model.
type loopAPI struct {
	api   modelfake.API
	kind  agentloop.Kind
	model string
}

var loopAPIs = []loopAPI{
	{modelfake.Anthropic, agentloop.AnthropicMessages, "claude-sonnet-5-5"},
	{modelfake.Responses, agentloop.OpenAIResponses, "gpt-6.1-sol"},
	{modelfake.Chat, agentloop.OpenAIChat, "kimi-k3.1-pro"},
}

// noteSays is what the read_note tool of the agentloop and Oh My Pi tests answers, and the rule of
// the turn after it matches.
const noteSays = "NOTES.md says: the code word is plum."

// replySchema is the Final schema of the agentloop legs that end on the last allowed call.
const replySchema = `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`

// TestAgentloopReadsEveryTurn holds the stand-in to the providers' own SDK decoders, through
// agentloop, which alone imports them: on each API, a text turn, a tool call and the turn after it,
// and a thinking or reasoning turn end with no fault and read as the turn said; and on the last
// call a run's bounds allow, the two outcomes of row A12 the engine names: a reply cut at the
// output bound ends the run with FaultLength, and a reply out of form with FaultMalformed.
func TestAgentloopReadsEveryTurn(t *testing.T) {
	for _, loop := range loopAPIs {
		t.Run(string(loop.api), func(t *testing.T) {
			t.Run("text", func(t *testing.T) {
				result, _ := runLoop(t, loop, 4, nil, modelfake.Rule{API: loop.api, Turn: modelfake.Turn{Text: "plum"}})
				if result.Fault != "" || result.Text != "plum" {
					t.Errorf("the run ended with fault %q (%s) and text %q; want no fault and %q", result.Fault, result.Detail, result.Text, "plum")
				}
			})
			t.Run("tool call", func(t *testing.T) {
				result, calls := runLoop(t, loop, 4, nil,
					modelfake.Rule{API: loop.api, Once: true, Turn: modelfake.Turn{Calls: []modelfake.Call{readNote}}},
					modelfake.Rule{API: loop.api, Contains: []string{noteSays}, Turn: modelfake.Turn{Text: "The code word is plum."}})
				if result.Fault != "" || result.Text != "The code word is plum." || calls != 1 {
					t.Errorf("the run ended with fault %q (%s), text %q and %d read_note calls; want no fault, the turn after the call, and one call", result.Fault, result.Detail, result.Text, calls)
				}
			})
			t.Run("thinking", func(t *testing.T) {
				turn := modelfake.Turn{Text: "391"}
				switch loop.api {
				case modelfake.Anthropic:
					turn.Thinking = &modelfake.Thinking{Text: "Seventeen times twenty-three.", Signature: "c2lnbmF0dXJl"}
				case modelfake.Responses:
					turn.Reasoning = []modelfake.Reasoning{{ID: "rs_contract_1", EncryptedContent: "ZW5jcnlwdGVk"}}
				default:
					turn.Thinking = &modelfake.Thinking{Text: "Seventeen times twenty-three."}
				}
				result, _ := runLoop(t, loop, 4, nil, modelfake.Rule{API: loop.api, Turn: turn})
				if result.Fault != "" || result.Text != "391" || len(result.Steps) != 1 {
					t.Fatalf("the run ended with fault %q (%s), text %q and %d steps; want no fault, %q and one step", result.Fault, result.Detail, result.Text, len(result.Steps), "391")
				}
				blocks := result.Steps[0].Blocks
				switch loop.api {
				case modelfake.Anthropic:
					if !slices.ContainsFunc(blocks, func(b agentloop.Block) bool {
						return b.Kind == agentloop.ThinkingBlock && b.Signature == "c2lnbmF0dXJl"
					}) {
						t.Errorf("the step holds no thinking block with the turn's signature: %+v", blocks)
					}
				case modelfake.Responses:
					if !slices.ContainsFunc(blocks, func(b agentloop.Block) bool {
						return b.Kind == agentloop.ReasoningBlock && b.ItemID == "rs_contract_1" && b.Encrypted == "ZW5jcnlwdGVk"
					}) {
						t.Errorf("the step holds no reasoning block with the item's id and encrypted content: %+v", blocks)
					}
				default:
					if !slices.ContainsFunc(blocks, func(b agentloop.Block) bool {
						return b.Kind == agentloop.ThinkingBlock && b.Text == "Seventeen times twenty-three."
					}) {
						t.Errorf("the step holds no thinking block with the turn's reasoning_content: %+v", blocks)
					}
				}
			})
			// Row A12's legs on the last allowed call: step 1 a tool call, step 2 the last call.
			lastCall := func(t *testing.T, reply modelfake.Turn) agentloop.Result {
				t.Helper()
				result, _ := runLoop(t, loop, 2, json.RawMessage(replySchema),
					modelfake.Rule{API: loop.api, Once: true, Turn: modelfake.Turn{Calls: []modelfake.Call{readNote}}},
					modelfake.Rule{API: loop.api, Contains: []string{noteSays}, Turn: reply})
				return result
			}
			t.Run("last call cut at the output bound", func(t *testing.T) {
				result := lastCall(t, modelfake.Turn{Text: `{"answer":"The code word is plum, and the note goes on"}`, CutAt: 24})
				if result.Fault != agentloop.FaultLength {
					t.Errorf("the run ended with fault %q (%s); want %q", result.Fault, result.Detail, agentloop.FaultLength)
				}
			})
			t.Run("last call malformed", func(t *testing.T) {
				result := lastCall(t, modelfake.Turn{Text: "The code word is plum."})
				if result.Fault != agentloop.FaultMalformed {
					t.Errorf("the run ended with fault %q (%s); want %q", result.Fault, result.Detail, agentloop.FaultMalformed)
				}
			})
		})
	}
}

// runLoop runs agentloop against a stand-in scripted with rules, offering the read_note tool, with
// at most calls model calls and final as the Final schema, and answers the run's result and how
// many times read_note ran.
func runLoop(t *testing.T, loop loopAPI, calls int, final json.RawMessage, rules ...modelfake.Rule) (agentloop.Result, int) {
	t.Helper()
	fake := modelfake.Start(t, modelfake.Options{Keys: map[modelfake.API]string{loop.api: contractKey}})
	fake.Script(rules...)
	ran := 0
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	result, err := agentloop.Run(ctx, agentloop.Request{
		Model: agentloop.Model{
			Endpoint: agentloop.Endpoint{
				Kind: loop.kind, BaseURL: fake.BaseURL(loop.api, "agentloop"),
				Token: func(context.Context) (string, error) { return contractKey, nil },
			},
			ID: loop.model,
		},
		System: "You read the repository's notes with the read_note tool.",
		Input:  []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "Read the note NOTES.md."}}}},
		Tools: []agentloop.Tool{{
			Name: "read_note", Description: "Read one note of the repository.",
			Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`),
			Run: func(context.Context, agentloop.ToolCall) (string, bool) {
				ran++
				return noteSays, false
			},
		}},
		Bounds: agentloop.Bounds{Time: time.Minute, Calls: calls, OutputTokens: 1024},
		Final:  final,
	})
	if err != nil {
		t.Fatalf("agentloop.Run: %v (fault %q: %s)", err, result.Fault, result.Detail)
	}
	return result, ran
}

// ompAPI is one API as Oh My Pi calls it: the stand-in's API, the provider name and API the
// models file gives it, and the model.
type ompAPI struct {
	api                modelfake.API
	provider, ompKind  string
	model              string
	thinkingBlockTypes []string
}

var ompAPIs = []ompAPI{
	{modelfake.Anthropic, "anthropic", "anthropic-messages", "claude-sonnet-5-5", []string{"thinking"}},
	{modelfake.Responses, "openai", "openai-responses", "gpt-6.1-sol", []string{"thinking"}},
	{modelfake.Chat, "gateway", "openai-completions", "kimi-k3.1-pro", []string{"thinking"}},
}

// TestThePinnedOhMyPiReadsEveryTurn holds the stand-in to the pinned Oh My Pi, which every agent
// conversation and every answer of the daemon runs: in RPC mode, on each API, a text turn, a tool
// call, and a thinking or reasoning turn each reach its frames as an assistant message holding
// those content types; and a tool call cut at the output bound, which row A12 reads as `length`,
// reaches them as an assistant message that stopped for length.
//
//nolint:paralleltest // testbin.OMPDir points the process's TMPDIR at its directory (t.Setenv).
func TestThePinnedOhMyPiReadsEveryTurn(t *testing.T) {
	omp := testbin.OMP(t)
	dir := testbin.OMPDir(t)
	home := filepath.Join(dir, "home")
	testbin.OMPHome(t, omp, home)
	fake := modelfake.Start(t, modelfake.Options{Keys: map[modelfake.API]string{
		modelfake.Anthropic: contractKey, modelfake.Responses: contractKey, modelfake.Chat: contractKey,
	}})
	var models strings.Builder
	models.WriteString("providers:\n")
	for _, o := range ompAPIs {
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    auth: apiKey\n    api: %s\n    apiKey: %s\n    models:\n"+
			"      - id: %s\n        name: Stand-in\n        reasoning: true\n        maxTokens: 4096\n",
			o.provider, fake.BaseURL(o.api, "omp"), o.ompKind, contractKey, o.model)
	}
	agent := filepath.Join(home, ".omp", "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "models.yml"), []byte(models.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	// No retry of a failed model call: a turn the stand-in answers wrongly ends the prompt at once,
	// and the leg fails by name, rather than waiting out Oh My Pi's own retries.
	if err := os.WriteFile(filepath.Join(agent, "config.yml"), []byte("retry:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, o := range ompAPIs {
		t.Run(string(o.api), func(t *testing.T) {
			leg := func(t *testing.T, name string, rules ...modelfake.Rule) []ompMessage {
				t.Helper()
				prompt := "OMP-CONTRACT " + string(o.api) + " " + name + ": read the note NOTES.md."
				for i := range rules {
					rules[i].API, rules[i].Label = o.api, "omp"
					rules[i].Contains = append(rules[i].Contains, prompt)
				}
				fake.Script(rules...)
				return ompTurns(t, omp, home, filepath.Join(dir, "sessions", string(o.api), name), o.provider+"/"+o.model, prompt)
			}
			t.Run("text", func(t *testing.T) {
				messages := leg(t, "text", modelfake.Rule{Turn: modelfake.Turn{Text: "plum"}})
				if len(messages) != 1 || !messages[0].holds("text") || messages[0].text() != "plum" {
					t.Errorf("Oh My Pi reported %+v; want one assistant message holding the text %q", messages, "plum")
				}
			})
			t.Run("tool call", func(t *testing.T) {
				messages := leg(t, "tool call",
					modelfake.Rule{Once: true, Turn: modelfake.Turn{Calls: []modelfake.Call{readNote}}},
					modelfake.Rule{Match: func(r modelfake.Request) bool { return strings.Contains(r.Text, "read_note") }, Turn: modelfake.Turn{Text: "The note could not be read."}})
				if len(messages) != 2 || !messages[0].holds("toolCall") || messages[1].text() != "The note could not be read." {
					t.Errorf("Oh My Pi reported %+v; want an assistant message holding the call, then one holding the turn after it", messages)
				}
			})
			t.Run("thinking", func(t *testing.T) {
				turn := modelfake.Turn{Text: "391"}
				switch o.api {
				case modelfake.Anthropic:
					turn.Thinking = &modelfake.Thinking{Text: "Seventeen times twenty-three.", Signature: "c2lnbmF0dXJl"}
				case modelfake.Responses:
					turn.Reasoning = []modelfake.Reasoning{{ID: "rs_contract_1", EncryptedContent: "ZW5jcnlwdGVk"}}
				default:
					turn.Thinking = &modelfake.Thinking{Text: "Seventeen times twenty-three."}
				}
				messages := leg(t, "thinking", modelfake.Rule{Turn: turn})
				if len(messages) != 1 || messages[0].text() != "391" || !slices.ContainsFunc(o.thinkingBlockTypes, messages[0].holds) {
					t.Errorf("Oh My Pi reported %+v; want one assistant message holding a block of %v and the text %q", messages, o.thinkingBlockTypes, "391")
				}
			})
			t.Run("tool call cut at the output bound", func(t *testing.T) {
				// Oh My Pi answers a call cut for length with a tool result of its own and calls the
				// model again; the second rule answers that call, so the prompt ends.
				messages := leg(t, "cut", modelfake.Rule{Once: true, Turn: modelfake.Turn{
					Calls: []modelfake.Call{{ID: "call_contract_cut", Name: "reply", Input: `{"kind":"answered","text":"The code word is plum."}`}},
					CutAt: 16,
				}}, modelfake.Rule{Turn: modelfake.Turn{Text: "Stopped at the output bound."}})
				// Row A12 reads a reply cut at the output bound as `length` on every API. On
				// Responses the gateway sends response.function_call_arguments.done for a cut call,
				// with the arguments as cut, then the item with status `incomplete`
				// (testdata/captured/responses-cut-function-call.sse), and so does the stand-in. Oh My
				// Pi 18.18.6-sami.20261215-204018 takes a call with that event as whole and reports a
				// tool use, so this leg passes on Responses only with an Oh My Pi that reads an
				// incomplete call as cut.
				if len(messages) == 0 || messages[0].StopReason != "length" {
					t.Errorf("Oh My Pi reported %+v; want an assistant message that stopped for length", messages)
				}
			})
		})
	}
}

// ompMessage is the part of an assistant message Oh My Pi reports (a message_end frame) the test
// reads: its content blocks and why it stopped.
type ompMessage struct {
	Role    string `json:"role"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason   string `json:"stopReason"`
	ErrorMessage string `json:"errorMessage"`
}

func (m ompMessage) holds(blockType string) bool {
	return slices.ContainsFunc(m.Content, func(block struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}) bool {
		return block.Type == blockType
	})
}

func (m ompMessage) text() string {
	var text strings.Builder
	for _, block := range m.Content {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	return text.String()
}

// ompTurns runs the pinned Oh My Pi in RPC mode on model, with its built-in tools and everything it
// would read on its own off, in a new session under sessions, gives it prompt, and answers the
// assistant messages it reports until the prompt's result.
func ompTurns(t *testing.T, omp, home, sessions, model, prompt string) []ompMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	work := filepath.Join(sessions, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, omp, "--mode", "rpc", "--session-dir", sessions, "--model", model, "--no-title",
		"--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp")
	cmd.Dir = work
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true", "TMPDIR=" + os.Getenv("TMPDIR")}
	// A child of omp that outlives it can hold stdout or stderr open: those pipes are closed a second
	// after ctx ends, or after the kill below, so neither the read below nor the Wait outlasts that.
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	frame, _ := json.Marshal(map[string]string{"type": "prompt", "id": "contract-prompt", "message": prompt})
	if _, err := stdin.Write(append(frame, '\n')); err != nil {
		t.Fatal(err)
	}
	var messages []ompMessage
	var frames []string
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 1<<20), 8<<20)
	for scanner.Scan() {
		line := scanner.Text()
		frames = append(frames, line)
		var f struct {
			Type    string     `json:"type"`
			ID      string     `json:"id"`
			Success *bool      `json:"success"`
			Error   string     `json:"error"`
			Message ompMessage `json:"message"`
		}
		if json.Unmarshal([]byte(line), &f) != nil {
			continue
		}
		switch {
		case f.Type == "message_end" && f.Message.Role == "assistant":
			messages = append(messages, f.Message)
		case f.Type == "response" && f.ID == "contract-prompt" && f.Success != nil && !*f.Success:
			t.Fatalf("Oh My Pi refused the prompt: %s", f.Error)
		case f.Type == "prompt_result" && f.ID == "contract-prompt":
			return messages
		}
	}
	t.Fatalf("Oh My Pi ended before the prompt's result (%v):\nframes:\n%s\nstderr:\n%s", ctx.Err(), strings.Join(frames, "\n"), stderr.String())
	return nil
}
