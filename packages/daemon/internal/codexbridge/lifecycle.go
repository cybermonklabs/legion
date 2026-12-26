package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

type roleEvent struct {
	Event             string           `json:"event"`
	Text              string           `json:"text,omitempty"`
	ClientID          string           `json:"clientId,omitempty"`
	TurnID            string           `json:"turnId,omitempty"`
	Digest            string           `json:"digest,omitempty"`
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

const roleProbeInterval = 5 * time.Second

type roleOutput struct {
	input  io.WriteCloser
	events chan roleEvent
	done   chan struct{}
	exited <-chan struct{}
	ctx    context.Context
	cancel context.CancelCauseFunc
}

func startRoleOutput(ctx context.Context, input io.WriteCloser) *roleOutput {
	ctx, cancel := context.WithCancelCause(ctx)
	role := &roleOutput{input: input, events: make(chan roleEvent, 16), done: make(chan struct{}), ctx: ctx, cancel: cancel}
	if process, ok := input.(interface{ Done() <-chan struct{} }); ok {
		role.exited = process.Done()
	}
	go func() {
		defer close(role.done)
		var probe <-chan time.Time
		if role.exited != nil {
			ticker := time.NewTicker(roleProbeInterval)
			defer ticker.Stop()
			probe = ticker.C
		}
		encoder := json.NewEncoder(input)
		for ctx.Err() == nil {
			var event roleEvent
			select {
			case <-ctx.Done():
				return
			case event = <-role.events:
			case <-probe:
				event = roleEvent{Event: "probe"}
			}
			if err := encoder.Encode(event); err != nil {
				cancel(fmt.Errorf("the Codex role lifecycle stopped accepting events: %w", err))
				return
			}
		}
	}()
	return role
}

func (role *roleOutput) err() error {
	if role == nil {
		return nil
	}
	if err := context.Cause(role.ctx); err != nil {
		return err
	}
	select {
	case <-role.exited:
		return errors.New("the Codex role lifecycle process exited")
	default:
		return nil
	}
}

func (role *roleOutput) close() {
	role.cancel(context.Canceled)
	_ = role.input.Close()
	<-role.done
}

func (b *bridge) lifecycle(event roleEvent) {
	role := b.roleLifecycle
	if role == nil || role.err() != nil {
		return
	}
	select {
	case role.events <- event:
	default:
		role.cancel(errors.New("the Codex role lifecycle event queue is full"))
	}
}

func (b *bridge) itemEvent(method string, params json.RawMessage) (turnEvent, bool) {
	var n nativeItemNotification
	if err := json.Unmarshal(params, &n); err != nil || n.ThreadID != b.threadID || n.TurnID == "" {
		return turnEvent{}, false
	}
	event := turnEvent{method: method, id: n.TurnID}
	switch method {
	case "item/commandExecution/outputDelta", "item/commandExecution/terminalInteraction":
		event.tool.kind = "commandExecution"
	case "item/fileChange/patchUpdated":
		event.tool.kind = "fileChange"
	case "item/mcpToolCall/progress":
		event.tool.kind = "mcpToolCall"
	}
	if event.tool.kind != "" {
		event.toolID = n.ItemID
		return event, event.toolID != ""
	}
	switch n.Item.Type {
	case "commandExecution", "fileChange", "webSearch", "imageView", "imageGeneration":
		event.tool.name = n.Item.Type
	case "collabAgentToolCall":
		if n.Item.SenderThreadID != b.threadID {
			return turnEvent{}, false
		}
		event.tool.name = n.Item.Tool
	case "mcpToolCall", "dynamicToolCall":
		event.tool.name = n.Item.Tool
	case "userMessage", "agentMessage":
		if method != "item/completed" || b.roleLifecycle == nil {
			return turnEvent{}, false
		}
		if n.Item.Type == "agentMessage" {
			event.assistantText = n.Item.Text
			return event, event.assistantText != ""
		}
		var text []string
		for _, part := range n.Item.Content {
			if part.Type == "text" {
				text = append(text, part.Text)
			}
		}
		event.clientID = n.Item.ClientID
		event.userText = strings.Join(text, "\n")
		return event, event.userText != ""
	}
	event.toolID = n.Item.ID
	event.tool.kind = n.Item.Type
	switch n.Item.Status {
	case "failed", "declined", "interrupted":
		event.toolFailed = true
	}
	return event, event.toolID != "" && event.tool.name != ""
}
