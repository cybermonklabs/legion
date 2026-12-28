package apicode

import "net/http"

// GitHubTokenUnavailable is the GitHub proxy's read when the proxy has no GitHub App key.
var GitHubTokenUnavailable = server("GITHUB_TOKEN_UNAVAILABLE", http.StatusServiceUnavailable, "The GitHub proxy has no GitHub App key, so it cannot read GitHub.")
