package apicode

import "net/http"

// GitHubLinkUnanswered is a GitHub link completion GitHub did not answer, or answered in a way
// that names no token or account: GITHUB_LINK_FAILED, as GitHubLinkFailed is named, at 502.
var GitHubLinkUnanswered = server("GITHUB_LINK_FAILED", http.StatusBadGateway)
