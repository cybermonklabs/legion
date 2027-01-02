package gateway

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func commandInput(hint string) *acp.AvailableCommandInput {
	return &acp.AvailableCommandInput{Unstructured: &acp.UnstructuredCommandInput{Hint: hint}}
}

func (c *conn) advertiseCommands(ctx context.Context, sid uuid.UUID) error {
	if c.optedIn() {
		return nil
	}
	return c.sendUpdate(ctx, sid, acp.SessionUpdate{AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
		AvailableCommands: []acp.AvailableCommand{
			{Name: "compact", Description: "Compact this session's context and wait for the outcome", Input: commandInput("[method]")},
			{Name: "state", Description: "Show this session's state"},
			{Name: "history", Description: "Read a range of recorded events", Input: commandInput("<from> <to>")},
		},
	}}, updateMeta{})
}

func terminalCommand(prompt []acp.ContentBlock) (name, args string) {
	if len(prompt) != 1 || prompt[0].Text == nil {
		return "", ""
	}
	text := prompt[0].Text.Text
	if !strings.HasPrefix(text, "/") {
		return "", ""
	}
	if i := strings.IndexAny(text, " \t\r\n"); i >= 0 {
		return text[:i], text[i+1:]
	}
	return text, ""
}

func (c *conn) slashCommand(ctx context.Context, actor event.Actor, sid uuid.UUID, params acp.PromptRequest) (acp.PromptResponse, bool, error) {
	if c.optedIn() {
		return acp.PromptResponse{}, false, nil
	}
	name, args := terminalCommand(params.Prompt)
	words := strings.Fields(args)
	var result any
	var err error
	switch name {
	case "/state":
		if len(words) != 0 {
			return acp.PromptResponse{}, true, invalidParams("/state takes no arguments")
		}
		result, err = c.state(ctx, actor, legionacp.SessionParams{SessionID: sid.String()})
	case "/history":
		if len(words) != 2 {
			return acp.PromptResponse{}, true, invalidParams("use /history <from> <to>")
		}
		from, fromErr := strconv.ParseInt(words[0], 10, 64)
		to, toErr := strconv.ParseInt(words[1], 10, 64)
		if fromErr != nil || toErr != nil {
			return acp.PromptResponse{}, true, invalidParams("/history needs integer sequence numbers")
		}
		result, err = c.history(ctx, actor, legionacp.HistoryParams{SessionID: sid.String(), From: from, To: to})
	case "/compact":
		if len(words) > 1 {
			return acp.PromptResponse{}, true, invalidParams("use /compact [method]")
		}
		result, err = c.compactAndWait(ctx, actor, sid, params.Meta, strings.Join(words, ""))
	default:
		return acp.PromptResponse{}, false, nil
	}
	if err != nil && ctx.Err() != nil {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, true, nil
	}
	if err != nil {
		return acp.PromptResponse{}, true, err
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return acp.PromptResponse{}, true, err
	}
	if err := c.sendUpdate(ctx, sid, acp.UpdateAgentMessageText(string(data)), updateMeta{}); err != nil {
		if ctx.Err() != nil {
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, true, nil
		}
		return acp.PromptResponse{}, true, err
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, true, nil
}
