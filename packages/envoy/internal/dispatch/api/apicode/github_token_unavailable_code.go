package apicode

import "net/http"

// GitHubTokenUnavailable is an installation token the GitHub proxy could not mint.
var GitHubTokenUnavailable = server("GITHUB_TOKEN_UNAVAILABLE", http.StatusServiceUnavailable)
