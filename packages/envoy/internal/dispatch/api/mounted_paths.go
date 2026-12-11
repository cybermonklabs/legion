package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var documentSocketPath = routing.Mount(routing.RouterMux, http.MethodGet, accesslog.DocumentSocketRoute, "Opens a document room WebSocket when the document service supports it.")
var liveSocketPath = routing.Mount(routing.RouterMux, http.MethodGet, liveSocketPattern, "Opens a WebSocket for live Dispatch updates.")
