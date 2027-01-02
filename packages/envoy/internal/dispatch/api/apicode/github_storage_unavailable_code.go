package apicode

import "net/http"

// GitHubStorageUnavailable is the GitHub proxy's refusal when it cannot verify CI receipt coverage.
var GitHubStorageUnavailable = server("GITHUB_STORAGE_UNAVAILABLE", http.StatusServiceUnavailable)
