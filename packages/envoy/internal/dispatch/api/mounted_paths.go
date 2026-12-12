package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var documentSocketPath = routing.Mount(routing.RouterMux, http.MethodGet, "/ws/doc/{room}", "Opens a document room WebSocket when the document service supports it.")
var documentFollowSocketPath = routing.Mount(routing.RouterMux, http.MethodGet, documentSocketPath.Pattern()+contracts.DocumentFollowSocketSuffix, "Opens a read-only document room WebSocket when the document service supports it.")
var liveSocketPath = routing.Mount(routing.RouterMux, http.MethodGet, liveSocketPattern, "Opens a WebSocket for live Dispatch updates.")
