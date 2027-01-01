package driver

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func mustEvent(t *testing.T, k event.Kind, author event.Author, body any) event.Event {
	t.Helper()
	ev, err := event.New(k, author, body)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func say(text string) agentloop.CallResult {
	return agentloop.CallResult{Step: agentloop.Step{Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: text}}, Finish: "stop"}}
}

func text(items []event.Item) string {
	var b strings.Builder
	for _, item := range items {
		if item.Type != event.ItemMessage || item.Role != event.RoleAssistant {
			continue
		}
		for _, p := range item.Content {
			b.WriteString(p.Text + p.Refusal)
		}
	}
	return b.String()
}
