package apicode

import "net/http"

// IssueChecksUnreadable refuses to close an issue with a merged pull request when every check
// of its Verification document that does not pass is one whose read failed. The caller can retry.
var IssueChecksUnreadable = both("ISSUE_CHECKS_UNREADABLE", http.StatusServiceUnavailable)
