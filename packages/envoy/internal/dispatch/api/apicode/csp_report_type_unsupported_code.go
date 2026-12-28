package apicode

import "net/http"

// CSPReportTypeUnsupported is a POST /api/csp-reports whose Content-Type is none of
// application/csp-report, application/json and application/reports+json.
var CSPReportTypeUnsupported = server("CSP_REPORT_TYPE_UNSUPPORTED", http.StatusUnsupportedMediaType, "A POST /api/csp-reports Content-Type is none of application/csp-report, application/json and application/reports+json.")
