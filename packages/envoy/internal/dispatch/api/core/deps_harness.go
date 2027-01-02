package core

import (
	"context"

	"github.com/google/uuid"
)

// HarnessMCPPattern is where Dispatch's MCP server is mounted, beside the route table, as a socket of
// SocketMounts is: each call carries a harness run's bearer.
const HarnessMCPPattern = "/api/v2/mcp"

// RunGrantBearerPrefix begins the bearer of a harness run: a run of Rewrite or Define on a Legion
// harness session, which calls Dispatch's MCP server with it. Only POST /api/v2/mcp takes such a
// bearer (RunGrantOffItsRoute).
const RunGrantBearerPrefix = "dhr_"

// RunGrantOffItsRoute is the refusal of a harness run's bearer at any other route than
// POST /api/v2/mcp, before any lookup of it.
const RunGrantOffItsRoute = "a harness run's bearer is accepted only at POST /api/v2/mcp"

// ToolCallProvenance tells Dispatch's MCP server whether the harness stands behind one tools/call:
// the calling session committed a tool_started for the call's toolCallId. Its source is an
// authenticated operation of the harness gateway; Dispatch reads no table of the harness.
type ToolCallProvenance interface {
	// Started answers the facts of the committed tool_started of toolCallID in session. An error is
	// a call the source cannot confirm, and the server then runs nothing.
	Started(ctx context.Context, session uuid.UUID, toolCallID string) (ToolCallFacts, error)
}

// ToolCallFacts are what a call's committed tool_started says, as ToolCallProvenance answers it.
type ToolCallFacts struct {
	// Session holds the committed tool_started, and Root is its root session.
	Session, Root uuid.UUID
	// ToolCallID is the call's id, the toolCallId of its tool_planned.
	ToolCallID string
	// Server is the MCP server the call was admitted to; Dispatch takes only "dispatch".
	Server string
	// LiveEpoch says that the tool_started committed at the session's current live lease epoch.
	LiveEpoch bool
}

// HarnessDeps are what Dispatch's MCP server needs beside the store.
type HarnessDeps struct {
	// Provenance confirms each tools/call. Nil, as no deployment configures one yet, refuses every
	// tools/call 409 STALE_HARNESS_CALL.
	Provenance ToolCallProvenance
}
