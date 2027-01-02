package harness

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

// HarnessDepsInput is what a deployment gives Dispatch's MCP server: core.HarnessDeps, field for
// field, so api.NewDeps converts it.
type HarnessDepsInput struct {
	// Provenance confirms each tools/call. Nil refuses every tools/call 409 STALE_HARNESS_CALL.
	Provenance core.ToolCallProvenance
}
