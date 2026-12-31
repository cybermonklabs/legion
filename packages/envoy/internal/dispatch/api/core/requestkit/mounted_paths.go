package requestkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var DocumentSocketPath = routing.Mount(core.ModuleAPI, routing.RouterMux, http.MethodGet, "/ws/doc/{room}", "Opens a document room WebSocket when the document service supports it.")
var LiveSocketPath = routing.Mount(core.ModuleAPI, routing.RouterMux, http.MethodGet, "/ws/live", "Opens a WebSocket for live Dispatch updates.")
