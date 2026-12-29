package apicode

import (
	"net/http"
)

var (
	GitHubAppUnconfigured = both("GITHUB_APP_UNCONFIGURED", http.StatusServiceUnavailable)
	GitHubUnreadable      = both("GITHUB_UNREADABLE", http.StatusBadGateway)
)

var (
	InvalidRepository = both("INVALID_REPOSITORY", http.StatusBadRequest)
)
