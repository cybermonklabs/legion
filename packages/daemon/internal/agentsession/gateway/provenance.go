package gateway

import (
	"context"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// provenance answers MethodProvenance for an actor with the Read right on the session, from the
// log's record of the call's start and the session's lease. The gateway says only whether the call
// is a current call of the session; the server that asks keeps its own grants and checks them.
// Server and MCPTool stay empty: this harness calls no MCP server yet.
func (c *conn) provenance(ctx context.Context, actor event.Actor, p legionacp.ProvenanceParams) (legionacp.ProvenanceResult, error) {
	sid, err := sessionID(acp.SessionId(p.SessionID))
	if err != nil {
		return legionacp.ProvenanceResult{}, err
	}
	if p.ToolCallID == "" {
		return legionacp.ProvenanceResult{}, invalidParams("toolCallId names no call")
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
		LiveEpoch:     start.Live,
	}, nil
}
