package apicode

import "net/http"

// GitHubLinkStateInvalid is a GitHub link callback whose state does not verify, has lapsed or
// names an origin the server does not serve, and a completion with no flow cookie, a flow cookie
// or a state that does not verify or has lapsed, a state of another flow or another origin, or a
// flow no pending row holds any more (expired, completed already, or ended by an unlink).
var GitHubLinkStateInvalid = server("GITHUB_LINK_STATE_INVALID", http.StatusBadRequest)
