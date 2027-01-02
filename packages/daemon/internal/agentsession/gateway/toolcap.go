package gateway

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

const (
	toolRawBytes     = 8 << 10
	toolContentBytes = chunkTextBytes - 2*toolRawBytes
)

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
	costs := make([]int, len(content))
	total := 0
	for i, item := range content {
		costs[i] = itemCost(item)
		total += costs[i]
	}
	if total <= toolContentBytes {
		return content
	}
	out := slices.Clone(content)
	allowed := shares(costs, toolContentBytes)
	for i, item := range out {
		if allowed[i] < costs[i] && !isText(item) {
			out[i] = note(item, costs[i])
			costs[i] = itemCost(out[i])
		}
	}
	allowed = shares(costs, toolContentBytes)
	for i, item := range out {
		if allowed[i] < costs[i] && isText(item) {
			out[i] = shorten(item, costs[i], allowed[i])
		}
	}
	return out
}

func isText(item acp.ToolCallContent) bool {
	return item.Content != nil && item.Content.Content.Text != nil
}

func note(item acp.ToolCallContent, cost int) acp.ToolCallContent {
	return acp.ToolContent(acp.TextBlock(fmt.Sprintf("[%s of %d bytes not shown here; /history has the whole result]", itemKind(item), cost)))
}

func itemCost(item acp.ToolCallContent) int {
	raw, err := json.Marshal(item)
	if err != nil {
		return 0
	}
	return len(raw)
}

func shares(costs []int, budget int) []int {
	order := make([]int, len(costs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(costs[a], costs[b]) })
	out := make([]int, len(costs))
	left := budget
	for n, i := range order {
		out[i] = max(0, min(costs[i], left/(len(order)-n)))
		left -= out[i]
	}
	return out
}

func shorten(item acp.ToolCallContent, cost, allowed int) acp.ToolCallContent {
	text := *item.Content.Content.Text
	short, ok := elide(text.Text, allowed-(cost-encodedCost(text.Text)))
	if !ok {
		return item
	}
	text.Text = short
	inner := *item.Content
	inner.Content = acp.ContentBlock{Text: &text}
	return acp.ToolCallContent{Content: &inner}
}

func itemKind(item acp.ToolCallContent) string {
	switch {
	case item.Content == nil:
		return "content"
	case item.Content.Content.Image != nil:
		return "an image"
	case item.Content.Content.Audio != nil:
		return "audio"
	}
	return "content"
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
