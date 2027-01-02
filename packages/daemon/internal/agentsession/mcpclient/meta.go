package mcpclient

import (
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
)

// MetaTraceparent is the _meta key MCP reserves for the W3C trace context of a call.
const MetaTraceparent = "traceparent"

// Meta is the identity a call carries: the calling session, its root, its parent (children only),
// whether a subagent called, the session's agent definition, the call's id, and the W3C trace
// context the call runs in.
type Meta struct {
	Session, Root uuid.UUID
	Parent        *uuid.UUID
	Subagent      bool
	Agent         string
	CallID        string
	Traceparent   string
}

// Map is m as a call's _meta, under legionacp's keys and MetaTraceparent. A root session's call
// holds no parentSessionId, and a field left empty is left out, but sessionId, rootSessionId and
// subagent are always there.
func (m Meta) Map() map[string]any {
	out := map[string]any{
		legionacp.KeySessionID:     m.Session.String(),
		legionacp.KeyRootSessionID: m.Root.String(),
		legionacp.KeySubagent:      m.Subagent,
	}
	if m.Parent != nil {
		out[legionacp.KeyParentSessionID] = m.Parent.String()
	}
	if m.Agent != "" {
		out[legionacp.KeyAgent] = m.Agent
	}
	if m.CallID != "" {
		out[legionacp.KeyToolCallID] = m.CallID
	}
	if m.Traceparent != "" {
		out[MetaTraceparent] = m.Traceparent
	}
	return out
}
