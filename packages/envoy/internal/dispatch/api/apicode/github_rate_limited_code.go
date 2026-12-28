package apicode

import "net/http"

// GitHubRateLimited is the GitHub proxy's read that GitHub refused for its rate limit.
var GitHubRateLimited = server("GITHUB_RATE_LIMITED", http.StatusServiceUnavailable)
