package apicode

import "net/http"

// IssueChecksNotPassing refuses to close an issue with a merged pull request while at least one
// check of its Verification document does not pass for a reason other than a failed read.
var IssueChecksNotPassing = both("ISSUE_CHECKS_NOT_PASSING", http.StatusConflict)
