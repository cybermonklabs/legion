package apicode

import "net/http"

// GitHubLinkEnded is a GitHub link completion an unlink, a revocation or another completion
// overtook while it exchanged its code.
var GitHubLinkEnded = server("GITHUB_LINK_ENDED", http.StatusConflict)
