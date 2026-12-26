package codexbridge

import (
	"context"
	"encoding/json"
	"io"
	"strings"
)

type roleEvent struct {
	Event             string           `json:"event"`
	Text              string           `json:"text,omitempty"`
	LastAssistantText string           `json:"lastAssistantText,omitempty"`
	Refused           bool             `json:"refused,omitempty"`
	Outcome           *roleTurnOutcome `json:"outcome,omitempty"`
}

type roleTurnOutcome struct {
	Sequence      uint64             `json:"sequence"`
	ProviderError *roleProviderError `json:"providerError,omitempty"`
}

type roleProviderError struct {
	Message    string `json:"message"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Code       string `json:"code,omitempty"`
}

type roleOutput struct {
	events chan roleEvent
	done   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	warn   func(string)
}

func startRoleOutput(ctx context.Context, input io.WriteCloser, warn func(string)) *roleOutput {
	ctx, cancel := context.WithCancel(ctx)
	role := &roleOutput{events: make(chan roleEvent, 16), done: make(chan struct{}), ctx: ctx, cancel: cancel, warn: warn}
	go func() {
		defer close(role.done)
		defer input.Close()
		encoder := json.NewEncoder(input)
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case event := <-role.events:
				if err := encoder.Encode(event); err != nil {
					if ctx.Err() == nil && warn != nil {
						warn("the Codex role lifecycle stopped accepting turn events")
					}
					return
				}
			}
		}
	}()
	return role
}

func (role *roleOutput) close() {
	role.cancel()
	<-role.done
}

func (b *bridge) lifecycle(event roleEvent) {
	role := b.roleLifecycle
	if role == nil || role.ctx.Err() != nil {
		return
	}
	select {
	case <-role.done:
		return
	default:
	}
	select {
	case role.events <- event:
	default:
		role.cancel()
		if role.warn != nil {
			role.warn("the Codex role lifecycle stopped reading before its turn event queue filled")
		}
	}
}

func (b *bridge) textItem(params json.RawMessage) (turnEvent, bool) {
	var n struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		Item     struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"item"`
	}
	if err := json.Unmarshal(params, &n); err != nil || n.ThreadID != b.threadID || n.TurnID == "" {
		return turnEvent{}, false
	}
	result := turnEvent{method: "item/completed", id: n.TurnID}
	switch n.Item.Type {
	case "agentMessage":
		result.assistantText = n.Item.Text
	case "userMessage":
		var text []string
		for _, part := range n.Item.Content {
			if part.Type == "text" {
				text = append(text, part.Text)
			}
		}
		result.userText = strings.Join(text, "\n")
	}
	return result, result.userText != "" || result.assistantText != ""
}
