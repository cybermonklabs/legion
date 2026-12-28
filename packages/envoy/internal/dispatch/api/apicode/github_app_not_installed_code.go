package apicode

import "net/http"

// GitHubAppNotInstalled is a repository the GitHub proxy reads on which Dispatch's GitHub App is
// not installed, or whose installation is suspended.
var GitHubAppNotInstalled = server("GITHUB_APP_NOT_INSTALLED", http.StatusNotFound)
