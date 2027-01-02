package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var documentSocketPath = routing.Mount(core.ModuleAPI, routing.RouterMux, http.MethodGet, "/ws/doc/{room}", "Opens a document room WebSocket when the document service supports it.")
var liveSocketPath = routing.Mount(core.ModuleAPI, routing.RouterMux, http.MethodGet, "/ws/live", "Opens a WebSocket for live Dispatch updates.")
var mcpPath = routing.Mount(core.ModuleAPI, routing.RouterMux, http.MethodPost, core.HarnessMCPPattern, "Serves Dispatch's MCP server to the runs of Rewrite and Define on Legion harness sessions, each call with its run's bearer.")
