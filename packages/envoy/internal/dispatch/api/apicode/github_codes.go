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

var (
	NothingToAge = both("NOTHING_TO_AGE", http.StatusNotFound)
)
