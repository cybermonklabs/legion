package apicode

import (
	"net/http"
)

var (
	GitHubAppUnconfigured = both("GITHUB_APP_UNCONFIGURED", http.StatusServiceUnavailable, "The GitHub App has no key configured on this server.")
	GitHubUnreadable      = both("GITHUB_UNREADABLE", http.StatusBadGateway, "GitHub did not answer, or failed, a read Dispatch needs for the request, so nothing was recorded.")
)

var (
	InvalidRepository = both("INVALID_REPOSITORY", http.StatusBadRequest, "The repository named is not written as owner/name.")
)

var (
	NothingToAge = both("NOTHING_TO_AGE", http.StatusNotFound, "No durable GitHub state matches the GitHub state test hook's aging.")
)
