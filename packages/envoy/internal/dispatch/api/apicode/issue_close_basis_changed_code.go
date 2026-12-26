package apicode

import "net/http"

// IssueCloseBasisChanged refuses a close that would also change the pull requests that decide
// the issue's Verification checks. Save the links, repository or parent separately before closing.
var IssueCloseBasisChanged = both("ISSUE_CLOSE_BASIS_CHANGED", http.StatusConflict)
