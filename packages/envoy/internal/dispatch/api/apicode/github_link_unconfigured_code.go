package apicode

import "net/http"

// GitHubLinkUnconfigured is a GitHub account link's start on a server whose GitHub link names no
// client id, client secret, web origin or callback, and a completion on a server that also keeps
// no connections (no database or no signing key).
var GitHubLinkUnconfigured = server("GITHUB_LINK_UNCONFIGURED", http.StatusServiceUnavailable)
