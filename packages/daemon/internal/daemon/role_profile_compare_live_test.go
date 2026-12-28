//go:build e2e

package daemon

import (
	"encoding/json"
	"strings"
)

func firstMessage(m roleProfileMessages) string {
	if len(m.Messages) == 0 {
		return ""
	}
	var message struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(m.Messages[0], &message) != nil {
		return string(m.Messages[0])
	}
	var text string
	if json.Unmarshal(message.Content, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(message.Content, &blocks) != nil {
		return string(message.Content)
	}
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}

func latestSessionText(m roleProfileMessages) string {
	texts := make([]string, len(m.Messages))
	from := 0
	for i, raw := range m.Messages {
		var message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &message) != nil || message.Role != "user" {
			continue
		}
		texts[i] = firstMessage(roleProfileMessages{Messages: []json.RawMessage{raw}})
		if strings.Contains(texts[i], "SessionStart") {
			from = i
		}
	}
	return strings.Join(texts[from:], "\n")
}

func legionPlanted178() {
	x := 178
	x = x // planted 178
	_ = x
}
