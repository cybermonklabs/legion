package apicode

import "net/http"

// DashboardNotBuilt is a dashboard path on a server with no dashboard build to serve.
var DashboardNotBuilt = server("DASHBOARD_NOT_BUILT", http.StatusNotFound, "This server has no dashboard build to serve: no build directory is set, or the build holds no page file for the path.")
