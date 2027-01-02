package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
)

const (
	screenshotData = "iVBORw0KGgo+/A=="
	diagramData    = "R0lGODlhAQABAIA+/A=="
	redactedData   = "EvAFCkYIBRgCKkCp+/redacted==ThInKiNg"
)

func blocksOfKind(v any, kind string) []map[string]any {
	var found []map[string]any
	switch v := v.(type) {
	case map[string]any:
		if v["type"] == kind {
			found = append(found, v)
		}
		for _, name := range slices.Sorted(maps.Keys(v)) {
			found = append(found, blocksOfKind(v[name], kind)...)
		}
	case []any:
		for _, child := range v {
			found = append(found, blocksOfKind(child, kind)...)
		}
	}
	return found
}

// If this test fails because it is brittle, delete it.
func TestAnImageReplaysToTheWire(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 3, Output: 4}, anthropicText("Both pictures say plum.")))
	f := newFixture(t, s, AnthropicMessages, 1)
	f.req.History = []Message{
		{Role: User, Blocks: []Block{
			{Kind: TextBlock, Text: "What does this say?"},
			{Kind: ImageBlock, MediaType: "image/png", Data: screenshotData},
		}},
		{Role: Assistant, Blocks: []Block{
			{Kind: ToolCallBlock, ToolCallID: "toolu_h1", Name: toolName, Input: json.RawMessage(`{"path":"diagram.gif"}`)},
		}},
		{Role: ToolRole, Blocks: []Block{{
			Kind: ToolResultBlock, ToolCallID: "toolu_h1", Name: toolName,
			Content: []Block{
				{Kind: TextBlock, Text: "the diagram"},
				{Kind: ImageBlock, MediaType: "image/gif", Data: diagramData},
			},
		}}},
	}
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" {
		t.Fatalf("result %+v, want no fault: %s", result, result.Detail)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	images := blocksOfKind(got[0].decoded(t), "image")
	want := []map[string]any{
		{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": screenshotData}},
		{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/gif", "data": diagramData}},
	}
	if !reflect.DeepEqual(images, want) {
		t.Errorf("the wire carries the images as\n%v\nwant the user message's and the tool result's\n%v", images, want)
	}
	for _, data := range []string{screenshotData, diagramData} {
		if !bytes.Contains(got[0].body, []byte(`"data":"`+data+`"`)) {
			t.Errorf("the call does not carry %s byte for byte", data)
		}
	}
}

func TestAnthropicEmptySuccessIsAnEmptyToolResult(t *testing.T) {
	s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 3, Output: 4}, anthropicText("Done.")))
	f := newFixture(t, s, AnthropicMessages, 1)
	f.req.History = []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Make a file."}}},
		{Role: Assistant, Blocks: []Block{{Kind: ToolCallBlock, ToolCallID: "toolu_empty", Name: toolName, Input: json.RawMessage(`{}`)}}},
		{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "toolu_empty", Name: toolName}}},
	}
	out, err := Run(t.Context(), f.req)
	if err != nil || out.Fault != "" {
		t.Fatalf("Run = %+v, %v", out, err)
	}
	requests := s.requests()
	if len(requests) != 1 {
		t.Fatalf("got %d wire requests, want 1", len(requests))
	}
	blocks := blocksOfKind(requests[0].decoded(t), "tool_result")
	if len(blocks) != 1 {
		t.Fatalf("got tool results %+v, want one", blocks)
	}
	if content, present := blocks[0]["content"]; present {
		if parts, ok := content.([]any); !ok || len(parts) != 0 {
			t.Fatalf("empty tool result = %+v, want no text block", blocks[0])
		}
	}
}

func TestAnAssistantTextPartsPhaseReachesTheWire(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, openaiStream(openaiUsage{Input: 5, Output: 2}, "", openaiMessage("msg_1", "It still says plum.")))
	f := newFixture(t, s, OpenAIResponses, 1)
	f.req.History = []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Read note.txt."}}},
		{Role: Assistant, Blocks: []Block{{Kind: TextBlock, Text: "Reading it now.", Phase: "commentary"}}},
	}
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" {
		t.Fatalf("result %+v, want no fault: %s", result, result.Detail)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	var assistant []map[string]any
	for _, item := range inputItems(t, got[0]) {
		if item["role"] == "assistant" {
			assistant = append(assistant, item)
		}
	}
	want := []map[string]any{{"role": "assistant", "content": "Reading it now.", "phase": "commentary"}}
	if !reflect.DeepEqual(assistant, want) {
		t.Errorf("the wire's assistant items are %v, want the text with its phase %v", assistant, want)
	}
}

func TestAStepsTextKeepsTheProvidersPhaseAndReplaysIt(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, openaiStream(openaiUsage{Input: 4, Output: 2}, "", openaiPhasedMessage("msg_p", "final_answer", "It says plum.")))
	result, err := Run(context.Background(), newFixture(t, s, OpenAIResponses, 1).req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" {
		t.Fatalf("result %+v, want no fault: %s", result, result.Detail)
	}
	if len(result.Steps) != 1 {
		t.Fatalf("%d steps, want 1", len(result.Steps))
	}
	blocks := []Block{{Kind: TextBlock, Text: "It says plum.", Phase: "final_answer"}}
	if !reflect.DeepEqual(result.Steps[0].Blocks, blocks) {
		t.Fatalf("the step's blocks are %+v, want the text with the phase the provider gave it %+v", result.Steps[0].Blocks, blocks)
	}

	second := newStandIn(t, openaiStream(openaiUsage{Input: 6, Output: 2}, "", openaiMessage("msg_2", "It still says plum.")))
	g := newFixture(t, second, OpenAIResponses, 1)
	g.req.History = []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Read note.txt."}}},
		{Role: Assistant, Blocks: result.Steps[0].Blocks},
	}
	if result, err := Run(context.Background(), g.req); err != nil || result.Fault != "" {
		t.Fatalf("the run replaying the step: %+v, %v", result, err)
	}
	got := second.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	var assistant []map[string]any
	for _, item := range inputItems(t, got[0]) {
		if item["role"] == "assistant" {
			assistant = append(assistant, item)
		}
	}
	want := []map[string]any{{"role": "assistant", "content": "It says plum.", "phase": "final_answer"}}
	if !reflect.DeepEqual(assistant, want) {
		t.Errorf("the wire's assistant items are %v, want the step's text with its phase %v", assistant, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestRedactedThinkingReplaysToTheWire(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 2, Output: 3}, anthropicText("The note says plum.")))
	f := newFixture(t, s, AnthropicMessages, 1)
	f.req.History = []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Write the plan."}}},
		{Role: Assistant, Blocks: []Block{
			{Kind: ThinkingBlock, Redacted: redactedData},
			{Kind: TextBlock, Text: "The plan is written."},
		}},
	}
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" {
		t.Fatalf("result %+v, want no fault: %s", result, result.Detail)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	redacted := blocksOfKind(got[0].decoded(t), "redacted_thinking")
	want := []map[string]any{{"type": "redacted_thinking", "data": redactedData}}
	if !reflect.DeepEqual(redacted, want) {
		t.Errorf("the wire carries %v, want the redacted thinking %v", redacted, want)
	}
	if !bytes.Contains(got[0].body, []byte(`"data":"`+redactedData+`"`)) {
		t.Error("the call does not carry the redacted payload byte for byte")
	}
}
