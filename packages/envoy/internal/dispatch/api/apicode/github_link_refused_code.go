package apicode

import "net/http"

// GitHubLinkRefused is a GitHub link completion whose code GitHub refused to exchange, or whose
// token GitHub's /user refused.
var GitHubLinkRefused = server("GITHUB_LINK_REFUSED", http.StatusBadRequest, "GitHub refused to exchange the link's code, or refused the token on its account lookup.")
