package apicode

import "net/http"

// GitHubRateLimited is the GitHub proxy's read that GitHub's current or recorded rate limit
// blocked.
var GitHubRateLimited = server("GITHUB_RATE_LIMITED", http.StatusServiceUnavailable, "GitHub's current or recorded rate limit stops the GitHub proxy's read.")
