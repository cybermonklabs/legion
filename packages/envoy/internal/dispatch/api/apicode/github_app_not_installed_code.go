package apicode

import "net/http"

// GitHubAppNotInstalled is a repository the GitHub proxy reads whose Dispatch GitHub App
// installation the proxy found, or remembers, as absent or suspended.
var GitHubAppNotInstalled = server("GITHUB_APP_NOT_INSTALLED", http.StatusNotFound, "Dispatch's GitHub App is not installed on the repository the GitHub proxy would read, or its installation is suspended, as the proxy found or still remembers.")
