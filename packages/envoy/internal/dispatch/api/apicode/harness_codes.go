package apicode

import "net/http"

// StaleHarnessCall refuses a tools/call at Dispatch's MCP server that no committed tool_started of
// the calling harness session stands behind at its live lease epoch, and every tools/call where the
// deployment configures no source that can tell (core.ToolCallProvenance).
var StaleHarnessCall = v2Only("STALE_HARNESS_CALL", http.StatusConflict, "The MCP tool call is not one the calling harness session started at its live lease epoch, or Dispatch has no source that can confirm it, so nothing ran.")
