package apicode

import "net/http"

// GitHubLinkParamsInvalid is a GitHub link callback that carries GitHub's error, no code or state,
// or a code too long, and a completion whose form cannot be read, or that has no code or state, or
// one too long.
var GitHubLinkParamsInvalid = server("GITHUB_LINK_PARAMS_INVALID", http.StatusBadRequest, "A GitHub link callback carries GitHub's error, no code or state, or a code longer than its limit, or a completion's form cannot be read, lacks the code or the state, or holds one too long.")
