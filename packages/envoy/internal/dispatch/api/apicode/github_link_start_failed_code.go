package apicode

import "net/http"

// GitHubLinkStartFailed is a GitHub account link's start that could not sign its state or flow,
// or record its pending flow.
var GitHubLinkStartFailed = server("GITHUB_LINK_START_FAILED", http.StatusInternalServerError, "The start of a GitHub link could not sign its state or flow, or could not record its pending flow.")
