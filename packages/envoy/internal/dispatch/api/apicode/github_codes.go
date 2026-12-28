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
	// NothingToAge refuses the GitHub state test hook's aging of durable GitHub state when no such
	// state matches.
	NothingToAge = both("NOTHING_TO_AGE", http.StatusNotFound)
)
