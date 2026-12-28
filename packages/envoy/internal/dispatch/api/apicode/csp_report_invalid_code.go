package apicode

import "net/http"

// CSPReportInvalid is a POST /api/csp-reports whose body does not decode as its type's shape, or
// holds no report.
var CSPReportInvalid = server("CSP_REPORT_INVALID", http.StatusBadRequest, "A POST /api/csp-reports body cannot be read, or holds no report of its type's shape.")
