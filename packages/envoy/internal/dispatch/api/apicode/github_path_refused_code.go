package apicode

import "net/http"

// GitHubPathRefused is a GitHub path or query the GitHub proxy does not serve.
var GitHubPathRefused = server("GITHUB_PATH_REFUSED", http.StatusNotFound)
