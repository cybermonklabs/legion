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
	return c.sendUpdate(ctx, sid, acp.SessionUpdate{AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
		SessionUpdate: "available_commands_update",
		AvailableCommands: []acp.AvailableCommand{
			{Name: "compact", Description: "Compact this session's context", Input: commandInput("[method]")},
			{Name: "state", Description: "Show this session's state"},
			{Name: "history", Description: "Read a range of recorded events", Input: commandInput("<from> <to>")},
		},
	}}, updateMeta{})
}

func (c *conn) slashCommand(ctx context.Context, actor event.Actor, sid uuid.UUID, deliveryID string, prompt []acp.ContentBlock) (acp.PromptResponse, bool, error) {
	var resp acp.PromptResponse
	if len(prompt) != 1 || prompt[0].Text == nil || !strings.HasPrefix(prompt[0].Text.Text, "/") {
		return resp, false, nil
	}
	words := strings.Fields(prompt[0].Text.Text)
	var result any
	var err error
	switch words[0] {
	case "/state":
		if len(words) != 1 {
			return resp, true, invalidParams("/state takes no arguments")
		}
		result, err = c.state(ctx, actor, legionacp.SessionParams{SessionID: sid.String()})
	case "/history":
		if len(words) != 3 {
			return resp, true, invalidParams("use /history <from> <to>")
		}
		from, fromErr := strconv.ParseInt(words[1], 10, 64)
		to, toErr := strconv.ParseInt(words[2], 10, 64)
		if fromErr != nil || toErr != nil {
			return resp, true, invalidParams("/history needs integer sequence numbers")
		}
		result, err = c.history(ctx, actor, legionacp.HistoryParams{SessionID: sid.String(), From: from, To: to})
	case "/compact":
		if len(words) > 2 {
			return resp, true, invalidParams("use /compact [method]")
		}
		method := ""
		if len(words) == 2 {
			method = words[1]
		}
		result, err = c.compact(ctx, actor, legionacp.CompactParams{SessionID: sid.String(), DeliveryID: deliveryID, Method: method})
	default:
		return resp, false, nil
	}
	if err != nil {
		return resp, true, err
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return resp, true, err
	}
	if err := c.sendUpdate(ctx, sid, acp.UpdateAgentMessageText(string(data)), updateMeta{}); err != nil {
		return resp, true, err
	}
	resp.StopReason = acp.StopReasonEndTurn
	return resp, true, nil
}
