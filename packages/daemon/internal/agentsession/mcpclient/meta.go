package mcpclient

import "github.com/google/uuid"

// The _meta keys of every tools/call the harness sends, beside the reserved traceparent. A server
// such as Dispatch's reads the session from them, and toolCallId, the tool_planned call id, is its
// idempotency key.
const (
	metaNamespace       = "dev.theorem.legion"
	MetaSessionID       = metaNamespace + "/sessionId"
	MetaRootSessionID   = metaNamespace + "/rootSessionId"
	MetaParentSessionID = metaNamespace + "/parentSessionId"
	MetaSubagent        = metaNamespace + "/subagent"
	MetaAgent           = metaNamespace + "/agent"
	MetaToolCallID      = metaNamespace + "/toolCallId"
	MetaTraceparent     = "traceparent"
)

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

// Map is m as a call's _meta. A root session's call holds no parentSessionId, and a field left
// empty is left out, but sessionId, rootSessionId and subagent are always there.
func (m Meta) Map() map[string]any {
	out := map[string]any{
		MetaSessionID:     m.Session.String(),
		MetaRootSessionID: m.Root.String(),
		MetaSubagent:      m.Subagent,
	}
	if m.Parent != nil {
		out[MetaParentSessionID] = m.Parent.String()
	}
	if m.Agent != "" {
		out[MetaAgent] = m.Agent
	}
	if m.CallID != "" {
		out[MetaToolCallID] = m.CallID
	}
	if m.Traceparent != "" {
		out[MetaTraceparent] = m.Traceparent
	}
	return out
}
