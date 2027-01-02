package agentloop

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestChatSendsToolImagesAfterAllParallelResults(t *testing.T) {
	s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 4, Completion: 2}, "Both images arrived."))
	req := changeRequest(t, s, OpenAIChat, "test", false)
	req.History = []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Read the two images."}}},
		{Role: Assistant, Blocks: []Block{
			{Kind: ToolCallBlock, ToolCallID: "call_first", Name: "read", Input: json.RawMessage(`{}`)},
			{Kind: ToolCallBlock, ToolCallID: "call_second", Name: "read", Input: json.RawMessage(`{}`)},
		}},
		{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "call_first", Name: "read", Content: []Block{
			{Kind: TextBlock, Text: "first output"}, {Kind: ImageBlock, MediaType: "image/png", Data: screenshotData},
		}}}},
	}
	req.Input = []Message{
		{Role: ToolRole, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "call_second", Name: "read", Content: []Block{
			{Kind: TextBlock, Text: "second output"}, {Kind: ImageBlock, MediaType: "image/gif", Data: diagramData},
		}}}},
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Compare them."}}},
	}
	req.Prefix = new(RequestPrefix)
	out, err := Call(t.Context(), req)
	if err != nil || out.Fault != "" {
		t.Fatalf("Call = %+v, %v", out, err)
	}
	posts := s.requests()
	if len(posts) != 1 {
		t.Fatalf("got %d requests, want 1", len(posts))
	}
	var body struct {
		Messages []struct {
			Role       string
			ToolCallID string `json:"tool_call_id"`
			Content    json.RawMessage
		}
	}
	if err := json.Unmarshal(posts[0].body, &body); err != nil {
		t.Fatal(err)
	}
	for i, msg := range body.Messages {
		if msg.Role != "assistant" {
			continue
		}
		if i+4 >= len(body.Messages) {
			t.Fatalf("missing images or user input: %s", posts[0].body)
		}
		first, second, images, next := body.Messages[i+1], body.Messages[i+2], body.Messages[i+3], body.Messages[i+4]
		if first.Role != "tool" || first.ToolCallID != "call_first" || string(first.Content) != `"first output"` ||
			second.Role != "tool" || second.ToolCallID != "call_second" || string(second.Content) != `"second output"` {
			t.Fatalf("tool results must be adjacent and text only: %s", posts[0].body)
		}
		if images.Role != "user" || next.Role != "user" || !strings.Contains(string(next.Content), "Compare them.") {
			t.Fatalf("images must be one user message before the real next prompt: %s", posts[0].body)
		}
		for _, want := range []string{"not a person", "call_first", "call_second", "data:image/png;base64," + screenshotData, "data:image/gif;base64," + diagramData} {
			if !strings.Contains(string(images.Content), want) {
				t.Errorf("attachment message lacks %q: %s", want, images.Content)
			}
		}
		if req.History[2].Blocks[0].Content[1].Data != screenshotData || req.Input[0].Blocks[0].Content[1].Data != diagramData {
			t.Fatal("the wire conversion mutated original history")
		}
		return
	}
	t.Fatalf("no assistant tool call message: %s", posts[0].body)
}
