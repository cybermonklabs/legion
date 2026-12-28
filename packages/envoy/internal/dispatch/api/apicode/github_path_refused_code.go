package apicode

import "net/http"

// GitHubPathRefused is a GitHub path or query the GitHub proxy does not serve.
var GitHubPathRefused = server("GITHUB_PATH_REFUSED", http.StatusNotFound, "The GitHub proxy does not serve the GitHub path or query: it reads a pull request, an issue, a commit's check runs or a commit's workflow runs only.")
