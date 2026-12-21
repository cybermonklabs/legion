package apicode

import "net/http"

// GitHubLinkParamsInvalid is a GitHub link callback that carries GitHub's error, or no code or
// state, and a completion with no code or state, or one too long.
var GitHubLinkParamsInvalid = server("GITHUB_LINK_PARAMS_INVALID", http.StatusBadRequest)
