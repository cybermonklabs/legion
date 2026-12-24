package apicode

import "net/http"

// GitHubPathRefused is a path of GitHub's the GitHub proxy does not serve.
var GitHubPathRefused = server("GITHUB_PATH_REFUSED", http.StatusNotFound)
