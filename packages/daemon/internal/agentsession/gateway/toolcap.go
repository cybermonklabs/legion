package gateway

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

const toolRawBytes = 8 << 10

func capToolCall(u acp.SessionUpdate) acp.SessionUpdate {
	if u.ToolCall != nil {
		t := *u.ToolCall
		t.Content, t.RawInput, t.RawOutput = capContent(t.Content), capRaw(t.RawInput), capRaw(t.RawOutput)
		return acp.SessionUpdate{ToolCall: &t}
	}
	t := *u.ToolCallUpdate
	if content, ok := t.Content.Value(); ok {
		t.Content = acp.PatchSet(capContent(content))
	}
	if raw, ok := t.RawInput.Value(); ok {
		t.RawInput = acp.PatchSet(capRaw(raw))
	}
	if raw, ok := t.RawOutput.Value(); ok {
		t.RawOutput = acp.PatchSet(capRaw(raw))
	}
	return acp.SessionUpdate{ToolCallUpdate: &t}
}

func capContent(content []acp.ToolCallContent) []acp.ToolCallContent {
	texts := 0
	for _, item := range content {
		if item.Content != nil && item.Content.Content.Text != nil {
			texts++
		}
	}
	if texts == 0 {
		return content
	}
	budget := (chunkTextBytes - 2*toolRawBytes) / texts
	out := slices.Clone(content)
	for i, item := range out {
		if item.Content == nil || item.Content.Content.Text == nil {
			continue
		}
		short, ok := elide(item.Content.Content.Text.Text, budget)
		if !ok {
			continue
		}
		text := *item.Content.Content.Text
		text.Text = short
		inner := *item.Content
		inner.Content = acp.ContentBlock{Text: &text}
		out[i] = acp.ToolCallContent{Content: &inner}
	}
	return out
}

func elide(text string, budget int) (string, bool) {
	if len(text)*6 <= budget || encodedCost(text) <= budget {
		return text, false
	}
	half := (budget - 128) / 2
	head := prefixWithin(text, half)
	tail := suffixWithin(text[len(head):], half)
	omitted := len(text) - len(head) - len(tail)
	return head + fmt.Sprintf("\n[%d bytes not shown here; /history has the whole result]\n", omitted) + tail, true
}

func capRaw(raw json.RawMessage) json.RawMessage {
	cost := len(raw) + 5*strings.Count(string(raw), "<") + 5*strings.Count(string(raw), ">") + 5*strings.Count(string(raw), "&") +
		3*strings.Count(string(raw), "\u2028") + 3*strings.Count(string(raw), "\u2029")
	if cost <= toolRawBytes {
		return raw
	}
	return json.RawMessage(fmt.Sprintf(`{"bytesNotShown":%d}`, len(raw)))
}
