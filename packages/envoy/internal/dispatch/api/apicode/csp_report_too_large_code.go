package apicode

import "net/http"

// CSPReportTooLarge is a POST /api/csp-reports whose body passes 64 KiB, or holds more reports
// than the report limit's burst, which it can never take at once.
var CSPReportTooLarge = server("CSP_REPORT_TOO_LARGE", http.StatusRequestEntityTooLarge, "A POST /api/csp-reports body is larger than 64 KiB, or holds more reports than the report limit takes at once.")
