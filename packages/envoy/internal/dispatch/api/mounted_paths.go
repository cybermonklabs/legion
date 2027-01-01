package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var documentSocketPath = routing.Mount(core.ModuleAPI, routing.RouterMux, http.MethodGet, "/ws/doc/{room}", "Opens a document room WebSocket when the document service supports it.")
var liveSocketPath = routing.Mount(core.ModuleAPI, routing.RouterMux, http.MethodGet, "/ws/live", "Opens a WebSocket for live Dispatch updates.")
