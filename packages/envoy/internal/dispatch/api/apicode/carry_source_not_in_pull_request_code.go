package apicode

import "net/http"

// CarrySourceNotInPullRequest refuses to carry a check result between commits that Dispatch does
// not know as heads or former heads of the same open or merged pull request of the issue.
var CarrySourceNotInPullRequest = both("CARRY_SOURCE_NOT_IN_PULL_REQUEST", http.StatusConflict)
