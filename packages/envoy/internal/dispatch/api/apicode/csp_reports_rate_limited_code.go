package apicode

import "net/http"

// CSPReportsRateLimited is a POST /api/csp-reports whose reports the process's report limit has
// no room for now.
var CSPReportsRateLimited = server("CSP_REPORTS_RATE_LIMITED", http.StatusTooManyRequests, "The process's limit on CSP reports has no room for these reports now. Retry after the seconds Retry-After gives.")
