package gateway

import (
	"context"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func (c *conn) provenance(ctx context.Context, actor event.Actor, p legionacp.ProvenanceParams) (legionacp.ProvenanceResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.ProvenanceResult{}, err
	}
	if p.ToolCallID == "" || strings.ContainsRune(p.ToolCallID, 0) {
		return legionacp.ProvenanceResult{}, invalidParams("toolCallId %q names no call", p.ToolCallID)
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Read); err != nil {
		return legionacp.ProvenanceResult{}, logError(sid, err)
	}
	start, err := c.g.log.ToolCallStart(ctx, sid, p.ToolCallID)
	if err != nil {
		return legionacp.ProvenanceResult{}, logError(sid, err)
	}
	return legionacp.ProvenanceResult{
		SessionID:     sid.String(),
		RootSessionID: start.Root.String(),
		ToolCallID:    p.ToolCallID,
		ToolName:      start.Tool,
		Started:       start.Started,
		Open:          start.Open,
		LiveEpoch:     start.Live,
	}, nil
}
