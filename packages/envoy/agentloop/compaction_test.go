package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestCallCompactionOpenAI(t *testing.T) {
	t.Parallel()
	fixture := sseFixture(t, "compaction-openai.sse")
	item := fixtureCompaction(t, fixture, "response.output_item.done", "item")
	var expected struct {
		ID        string `json:"id"`
		Encrypted string `json:"encrypted_content"`
	}
	if err := json.Unmarshal(item, &expected); err != nil {
		t.Fatal(err)
	}
	s := newStandIn(t, fixture, openaiStream(openaiUsage{}, "", openaiMessage("msg_1", "replayed")))
	req := callRequest(t, s, OpenAIResponses)
	req.Compact = &CompactRequest{}
	req.OutputTokens = 20_000
	result := compactionCall(t, req)
	block := onlyCompaction(t, result)
	if block.ItemID != expected.ID || block.Encrypted != expected.Encrypted || len(block.Raw) != 0 {
		t.Fatalf("compaction block did not preserve the fixture's item id and encrypted content, or carried unexpected Raw")
	}
	if len(result.Step.Native) != 1 || !bytes.Equal(result.Step.Native[0], item) {
		t.Fatal("the native reply did not keep the recorded compaction item byte for byte")
	}
	initial := s.requests()[0].decoded(t)["input"].([]any)
	if got := initial[len(initial)-1]; !reflect.DeepEqual(got, map[string]any{"type": "compaction_trigger"}) {
		t.Fatalf("the last input item = %v; want only a compaction trigger", got)
	}

	req.Compact = nil
	req.History = []Message{{Role: Assistant, Blocks: []Block{block}}}
	compactionCall(t, req)
	input := s.requests()[1].decoded(t)["input"].([]any)
	want := map[string]any{"type": "compaction", "id": block.ItemID, "encrypted_content": block.Encrypted}
	if len(initial) != 3 || len(input) != 3 || !reflect.DeepEqual(input[0], initial[0]) ||
		!reflect.DeepEqual(input[1], want) || !reflect.DeepEqual(input[2], initial[1]) {
		t.Fatal("the replay did not send the recorded item between the unchanged system prompt and question")
	}
	for _, item := range input {
		if item.(map[string]any)["type"] == "compaction_trigger" {
			t.Fatal("ordinary replay triggered another compaction")
		}
	}
}

func TestCallCompactionOpenAIIgnoresNormalReplyRequirements(t *testing.T) {
	t.Parallel()
	fixture := sseFixture(t, "compaction-openai.sse")
	limitToOne := func(req *CallRequest) {
		other := req.Tools[0]
		other.Name = "other"
		req.Tools = append(req.Tools, other)
		req.ToolChanges = []ToolChange{{After: 0, Allowed: []string{req.Tools[0].Name}}}
	}
	for _, row := range []struct {
		name       string
		configure  func(*CallRequest)
		wantChoice any
	}{
		{"required tool", func(req *CallRequest) { req.ToolChoice = ToolChoice{Type: ToolChoiceRequired} }, "auto"},
		{"structured reply", func(req *CallRequest) { req.Final = json.RawMessage(proseSchema) }, "auto"},
		{"implicit forced choice", limitToOne, "auto"},
		{"allowed tools", func(req *CallRequest) {
			limitToOne(req)
			req.Model.ToolChanges = true
			req.ToolChoice = ToolChoice{Type: ToolChoiceRequired}
		}, map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{map[string]any{"type": "function", "name": "read"}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newStandIn(t, fixture)
			req := callRequest(t, s, OpenAIResponses)
			req.Compact = &CompactRequest{}
			req.OutputTokens = 20_000
			row.configure(&req)
			result, err := Call(t.Context(), req)
			sent := s.requests()
			if len(sent) != 1 {
				t.Fatalf("Call: %v, fault %s: %s; sent %d requests, want one", err, result.Fault, result.Detail, len(sent))
			}
			body := sent[0].decoded(t)
			if !reflect.DeepEqual(body["tool_choice"], row.wantChoice) {
				t.Errorf("tool_choice = %v; want %v", body["tool_choice"], row.wantChoice)
			}
			if text, _ := body["text"].(map[string]any); text["format"] != nil {
				t.Errorf("the compaction request carried a structured output format: %v", text["format"])
			}
			if got, _ := body["tools"].([]any); len(got) != len(req.Tools) {
				t.Errorf("the compaction request offered %d tools, want %d", len(got), len(req.Tools))
			}
			if err != nil || result.Fault != "" {
				t.Fatalf("Call: %v, fault %s: %s", err, result.Fault, result.Detail)
			}
			onlyCompaction(t, result)
		})
	}
}

func TestCallCompactionOpenAIOutputTokens(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, openaiStream(openaiUsage{}, "", openaiMessage("msg_1", "response")),
		openaiStream(openaiUsage{}, "max_output_tokens", openaiMessage("msg_2", "cut off")))
	req := callRequest(t, s, OpenAIResponses)
	req.Compact = &CompactRequest{}
	req.OutputTokens = 19_999
	if _, err := Call(t.Context(), req); err == nil || !strings.Contains(err.Error(), "max_output_tokens") || !strings.Contains(err.Error(), "20000") {
		t.Errorf("a cap under the provider's minimum gave %v; want the Responses compaction limit", err)
	}
	if len(s.attempts()) != 0 {
		t.Fatal("the invalid bound reached the provider")
	}
	req.OutputTokens = 0
	compactionCall(t, req)
	body := s.requests()[0].decoded(t)
	if _, sent := body["max_output_tokens"]; sent {
		t.Fatalf("an unset bound reached the provider as %v", body["max_output_tokens"])
	}
	input := body["input"].([]any)
	if !reflect.DeepEqual(input[len(input)-1], map[string]any{"type": "compaction_trigger"}) {
		t.Fatal("the request without a bound did not ask for compaction")
	}
	result, err := Call(t.Context(), req)
	if err != nil || result.Fault != FaultLength || !strings.Contains(result.Detail, "the provider's default") {
		t.Fatalf("Call: %v, fault %s: %s; want a length fault naming the provider's default", err, result.Fault, result.Detail)
	}
}

func TestCallCompactionAnthropic(t *testing.T) {
	t.Parallel()
	startOnly := anthropicStream("compaction", anthropicUsage{}, map[string]any{
		"type": "compaction", "content": "The label is E28.", "encrypted_content": "opaque", "signature": "signed",
		"tool_changes": []any{map[string]any{"type": "tool_removal", "tool_name": "inventory"}},
	})
	for _, row := range []struct {
		name    string
		fixture reply
		request *CompactRequest
	}{
		{"recorded", sseFixture(t, "compaction-anthropic.sse"), &CompactRequest{}},
		{"start only with tool changes", startOnly, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newStandIn(t, row.fixture)
			req := callRequest(t, s, AnthropicMessages)
			req.Compact = row.request
			req.OnText = func(delta string) error { return fmt.Errorf("compaction leaked into OnText: %q", delta) }
			result := compactionCall(t, req)
			block := onlyCompaction(t, result)
			start := fixtureCompaction(t, row.fixture, "content_block_start", "content_block")
			if !bytes.Equal(block.Raw, start) {
				t.Fatal("the start-only compaction block did not match the fixture byte for byte")
			}
			var raw struct{ Content, Signature string }
			if err := json.Unmarshal(block.Raw, &raw); err != nil || raw.Signature == "" || raw.Content == "" || raw.Content != block.Text {
				t.Fatal("the block did not keep the fixture's signed summary")
			}
			if result.FinishRaw != "compaction" {
				t.Fatalf("raw finish = %q; want compaction", result.FinishRaw)
			}
			if len(result.Step.Native) != 1 || !bytes.Equal(result.Step.Native[0], block.Raw) {
				t.Fatal("the compaction block and the provider's native block were not kept together")
			}
			sent := s.requests()[0]
			body := sent.decoded(t)
			var want any
			if row.request != nil {
				want = map[string]any{"type": "summarize"}
				assertCompactionBeta(t, sent)
			}
			if !reflect.DeepEqual(body["compaction"], want) || body["context_management"] != nil {
				t.Fatalf("compaction = %v, want %v; context_management = %v", body["compaction"], want, body["context_management"])
			}
		})
	}

	t.Run("deltas are not prose", func(t *testing.T) {
		fixture := anthropicStream("compaction", anthropicUsage{},
			anthropicText("before"),
			map[string]any{
				"type": "compaction", "content": nil,
				"deltas": []map[string]any{
					{"type": "compaction_delta", "content": "initial summary", "encrypted_content": "initial"},
					{"type": "signature_delta", "signature": "part-1"},
					{"type": "compaction_delta", "content": "final summary", "encrypted_content": "opaque"},
					{"type": "signature_delta", "signature": "-part-2"},
				},
			},
			anthropicText("after"))
		s := newStandIn(t, fixture).refusingForcedToolUse()
		req := callRequest(t, s, AnthropicMessages)
		req.ToolChoice = ToolChoice{Type: ToolChoiceRequired}
		req.Compact = &CompactRequest{Instructions: "Keep the labels."}
		var prose strings.Builder
		req.OnText = func(delta string) error { prose.WriteString(delta); return nil }
		result := compactionCall(t, req)
		block := onlyCompaction(t, result)
		want := `{"type":"compaction","content":"final summary","encrypted_content":"opaque","signature":"part-1-part-2"}`
		assertBlockJSON(t, block.Raw, want)
		if block.Text != "final summary" || prose.String() != "beforeafter" {
			t.Fatalf("block text = %q, prose = %q", block.Text, prose.String())
		}
		body := s.requests()[0].decoded(t)
		if body["tool_choice"] != nil || !reflect.DeepEqual(body["compaction"], map[string]any{"type": "summarize", "instructions": "Keep the labels."}) {
			t.Fatalf("forced tool choice or instructions were sent incorrectly: %v, %v", body["tool_choice"], body["compaction"])
		}
	})
}

func TestCallCompactionStartOnlySummaryExceedingReplyLimit(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, anthropicStream("compaction", anthropicUsage{Input: 7, Output: 3}, map[string]any{
		"type": "compaction", "content": "The label is E28.", "signature": "signed",
	}))
	req := callRequest(t, s, AnthropicMessages)
	req.Compact = &CompactRequest{}
	req.ReplyLimit = 8
	result, err := Call(t.Context(), req)
	if err != nil || result.Fault != FaultTooLarge || len(result.Step.Blocks) != 0 || result.FinishRaw != "" {
		t.Fatalf("oversized compaction returned %+v, %v; want only a size fault", result, err)
	}
	if result.Step.Usage != (Usage{}) || result.AttemptUsage().Input != 7 || result.AttemptUsage().Output != 3 {
		t.Fatalf("billable attempt usage must not create a reply: step %+v, attempt %+v", result.Step.Usage, result.AttemptUsage())
	}
}

func TestAnthropicCompactionKeepsInlineToolChanges(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, sseFixture(t, "compaction-anthropic.sse"))
	req := changeRequest(t, s, AnthropicMessages, "claude-opus-5-5", true)
	req.History, req.Input = conversation()
	req.Prefix = &RequestPrefix{}
	req.ToolChanges = []ToolChange{{After: 4, Allowed: []string{"read"}}}
	req.ToolChoice = ToolChoice{Type: ToolChoiceRequired}
	req.Compact = &CompactRequest{}
	onlyCompaction(t, compactionCall(t, req))

	sent := s.requests()[0]
	want := map[int][]string{5: {"tool_removal bash", "tool_removal write"}}
	if got := systemsIn(t, sent.body); !reflect.DeepEqual(got, want) {
		t.Fatalf("the compaction request carried tool changes %v; want %v", got, want)
	}
	if got := sent.decoded(t)["tool_choice"]; got != nil {
		t.Fatalf("the compaction request still carried tool_choice: %v", got)
	}
	if got := betas(sent.header); !slices.Contains(got, InlineToolsBeta) {
		t.Fatalf("the compaction request carried betas %v; want %s", got, InlineToolsBeta)
	}
	assertCompactionBeta(t, sent)
}

func TestReplayAnthropicCompactionBlock(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		t.Run(string(kind), func(t *testing.T) {
			raw := json.RawMessage(`{"type":"compaction","content":"A summary.","encrypted_content":"opaque","signature":"signed","tool_changes":[{"type":"tool_removal","tool_name":"inventory"}]}`)
			// The second block has no readable text. Its position and opaque fields still matter.
			opaque := json.RawMessage(`{"type":"compaction","content":null,"encrypted_content":"opaque-only","signature":"second"}`)
			s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{}, anthropicText("replayed")))
			req := callRequest(t, s, kind)
			req.History = []Message{{Role: Assistant, Blocks: []Block{
				{Kind: CompactionBlock, Text: "A summary.", Raw: raw}, {Kind: CompactionBlock, Raw: opaque},
			}}}
			compactionCall(t, req)
			sent := s.requests()[0]
			body := sent.decoded(t)
			blocks := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
			if len(blocks) != 2 {
				t.Fatalf("the first message has %d blocks, want 2", len(blocks))
			}
			for i, original := range []json.RawMessage{raw, opaque} {
				var want map[string]any
				if err := json.Unmarshal(original, &want); err != nil {
					t.Fatal(err)
				}
				if i == 1 {
					want["cache_control"] = map[string]any{"type": "ephemeral"}
				}
				got := blocks[i].(map[string]any)
				if got["signature"] != want["signature"] {
					t.Fatalf("block %d signature = %q; want %q", i, got["signature"], want["signature"])
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("block %d = %v; want %v", i, got, want)
				}
			}
			if body["compaction"] != nil {
				t.Fatal("ordinary replay requested another compaction")
			}
			assertCompactionBeta(t, sent)
		})
	}
}

func TestRequestPrefixReplaysSignedCompaction(t *testing.T) {
	t.Parallel()
	s := newStandInAnsweringEvery(t, anthropicStream("end_turn", anthropicUsage{}, anthropicText("replayed")))
	req := callRequest(t, s, AnthropicMessages)
	req.NoCache = true
	const raw = `{"type":"compaction","content":"A summary.","signature":"signed"}`
	req.History = []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Earlier question."}}},
		{Role: Assistant, Blocks: []Block{{Kind: CompactionBlock, Text: "A summary.", Raw: json.RawMessage(raw)}}},
	}
	req.Input = []Message{{Role: User, Blocks: []Block{
		{Kind: TextBlock, Text: "Continue: ", Pieces: []string{"keep the ", "label <E28>."}},
	}}}
	prefix := &RequestPrefix{}
	for _, cache := range []*RequestPrefix{nil, prefix, prefix} {
		req.Prefix = cache
		compactionCall(t, req)
	}
	got := s.requests()
	if len(got) != 3 || !bytes.Contains(got[0].body, []byte(raw)) {
		t.Fatal("the uncached request did not replay the signed block")
	}
	if !bytes.Equal(got[1].body, got[0].body) || !bytes.Equal(got[2].body, got[0].body) {
		t.Fatal("replaying the signed block with a request prefix changed the request")
	}
	assertCompactionBeta(t, got[2])
	if prefix.reused < 2 {
		t.Fatal("the warmed prefix did not reuse the earlier question and signed compaction message")
	}
	if prefix.spliced != 2 {
		t.Fatalf("the cold and warm prefix calls spliced %d newest texts; want one per call", prefix.spliced)
	}

	// Extend the warmed history: the first signed block is already cached, but the
	// second still needs to replace its SDK placeholder in the fresh suffix.
	const second = `{"type":"compaction","content":null,"signature":"second"}`
	req.History = append(req.History,
		Message{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Another question."}}},
		Message{Role: Assistant, Blocks: []Block{{Kind: CompactionBlock, Raw: json.RawMessage(second)}}},
	)
	compactionCall(t, req)
	req.Prefix = nil
	compactionCall(t, req)
	got = s.requests()
	if len(got) != 5 || !bytes.Contains(got[3].body, []byte(raw)) ||
		!bytes.Contains(got[3].body, []byte(second)) || !bytes.Equal(got[3].body, got[4].body) {
		t.Fatal("a warmed prefix did not replay both signed blocks exactly as an uncached request")
	}
}

func TestCompactionBlockDroppedForOtherKinds(t *testing.T) {
	t.Parallel()
	openai := Block{Kind: CompactionBlock, ItemID: "cmp_foreign", Encrypted: "foreign-ciphertext"}
	anthropic := Block{Kind: CompactionBlock, Text: "foreign summary", Raw: json.RawMessage(`{"type":"compaction","content":"foreign summary","signature":"foreign-signature"}`)}
	for _, row := range []struct {
		kind  Kind
		block Block
		reply reply
	}{
		{AnthropicMessages, openai, anthropicStream("end_turn", anthropicUsage{}, anthropicText("ordinary"))},
		{OpenAIChat, openai, chatStream("stop", chatUsage{}, "ordinary")},
		{OpenAIResponses, anthropic, openaiStream(openaiUsage{}, "", openaiMessage("msg_1", "ordinary"))},
	} {
		t.Run(string(row.kind), func(t *testing.T) {
			s := newStandIn(t, row.reply, row.reply)
			req := callRequest(t, s, row.kind)
			req.History = []Message{{Role: Assistant, Blocks: []Block{row.block, {Kind: TextBlock, Text: "portable history"}}}}
			compactionCall(t, req)
			req.History[0].Blocks = req.History[0].Blocks[1:]
			compactionCall(t, req)
			got := s.requests()
			if len(got) != 2 || !bytes.Contains(got[1].body, []byte("portable history")) {
				t.Fatal("the comparison did not send the portable history")
			}
			if !bytes.Equal(got[0].body, got[1].body) || !reflect.DeepEqual(got[0].header.Values("anthropic-beta"), got[1].header.Values("anthropic-beta")) {
				t.Fatalf("the foreign block changed the request:\n%s\nwant:\n%s", got[0].body, got[1].body)
			}
		})
	}
}

func TestCompactionPreservesUnchangedRequestBytes(t *testing.T) {
	t.Parallel()
	const before = ` { "system" : "A\u0026B", "messages" : [ { "role":"assistant", "content":[ {"type":"compaction","content":"placeholder","cache_control": { "type" : "ephemeral" }} ] } ], "output_config": { "effort" : "high", "format":{} }, "stop_sequences":["X"], "context_management":{}, "tool_choice": {"type":"none"} } `
	const after = ` { "system" : "A\u0026B", "messages" : [ { "role":"assistant", "content":[ {"signature":"a\u003cb","type":"compaction","content":"keep", "n":1e+9,"cache_control":{ "type" : "ephemeral" }} ] } ], "output_config": { "effort" : "high" }, "tool_choice": {"type":"none"} ,"compaction":{"type":"summarize"}} `
	raw := json.RawMessage(`{"signature":"a\u003cb","type":"compaction","content":"keep", "n":1e+9}`)
	if got := rewriteCompaction([]byte(before), []json.RawMessage{raw}, &CompactRequest{}, false); string(got) != after {
		t.Fatalf("body\n%s\nwant\n%s", got, after)
	}
}

func assertCompactionBeta(t *testing.T, sent recorded) {
	t.Helper()
	for _, value := range sent.header.Values("anthropic-beta") {
		for _, beta := range strings.Split(value, ",") {
			if strings.TrimSpace(beta) == "compact-2026-09-04" {
				return
			}
		}
	}
	t.Fatalf("anthropic-beta = %q; want compact-2026-09-04", sent.header.Values("anthropic-beta"))
}

func compactionCall(t *testing.T, req CallRequest) CallResult {
	t.Helper()
	result, err := Call(context.Background(), req)
	if err != nil || result.Fault != "" {
		t.Fatalf("Call: %v, fault %s: %s", err, result.Fault, result.Detail)
	}
	return result
}

func onlyCompaction(t *testing.T, result CallResult) Block {
	t.Helper()
	var block Block
	for _, b := range result.Step.Blocks {
		if b.Kind != CompactionBlock {
			continue
		}
		if block.Kind != "" {
			t.Fatal("the call returned more than one compaction block")
		}
		block = b
	}
	if block.Kind == "" {
		t.Fatal("the call returned no compaction block")
	}
	return block
}

func assertBlockJSON(t *testing.T, raw json.RawMessage, expected string) {
	t.Helper()
	var got, want map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the block is not a JSON object: %v", err)
	}
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("block = %v; want %v", got, want)
	}
}

func fixtureCompaction(t *testing.T, fixture reply, eventType, field string) json.RawMessage {
	t.Helper()
	for _, line := range bytes.Split(fixture.body, []byte("\n")) {
		data, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}
		var event map[string]json.RawMessage
		if json.Unmarshal(data, &event) == nil && string(event["type"]) == `"`+eventType+`"` {
			var block struct{ Type string }
			if json.Unmarshal(event[field], &block) == nil && block.Type == "compaction" {
				return event[field]
			}
		}
	}
	t.Fatalf("the fixture has no %s event with a compaction %s", eventType, field)
	return nil
}
