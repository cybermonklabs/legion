package apicode

import "net/http"

// DashboardNotBuilt is a dashboard path on a server with no dashboard build to serve.
var DashboardNotBuilt = server("DASHBOARD_NOT_BUILT", http.StatusNotFound)
