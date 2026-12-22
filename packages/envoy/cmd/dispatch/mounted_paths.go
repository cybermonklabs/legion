package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// appModule is the module whose code serves the process mux's mounts.
const appModule = "app"

var healthzPath = routing.Mount(appModule, routing.ProcessMux, http.MethodGet, "/healthz", "Reports whether Dispatch can serve requests.")
var readyzPath = routing.Mount(appModule, routing.ProcessMux, http.MethodGet, "/readyz", "Reports whether release prerequisites and process registration have completed and the database answers.")
var livezPath = routing.Mount(appModule, routing.ProcessMux, http.MethodGet, "/livez", "Confirms that the HTTP listener can answer requests without checking dependencies.")
var metricsPath = routing.Mount(appModule, routing.ProcessMux, http.MethodGet, "/metrics", "Serves the process metrics in Prometheus format.")
var routerPath = routing.Mount(appModule, routing.ProcessMux, "", "/", "Sends requests not handled by the process mux to the Dispatch router.")
