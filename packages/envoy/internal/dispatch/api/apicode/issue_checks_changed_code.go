package apicode

import "net/http"

// IssueChecksChanged asks the caller to retry a close when the inputs to the issue's
// Verification checks keep changing during the close attempts.
var IssueChecksChanged = both("ISSUE_CHECKS_CHANGED", http.StatusServiceUnavailable)
