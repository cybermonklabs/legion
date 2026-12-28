package apicode

import "net/http"

// GitHubLinkUnconfigured is a GitHub account link's start on a server whose GitHub link names no
// client id, client secret, web origin or callback, and a completion on a server with no GitHub
// connection store, no GitHub OAuth client or no callback.
var GitHubLinkUnconfigured = server("GITHUB_LINK_UNCONFIGURED", http.StatusServiceUnavailable, "GitHub account linking is not configured on this server: its start names no client id, client secret, web origin or callback, or its completion has no connection store, OAuth client or callback.")
