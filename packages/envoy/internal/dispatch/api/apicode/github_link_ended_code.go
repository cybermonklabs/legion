package apicode

import "net/http"

// GitHubLinkEnded is a GitHub link completion whose connection generation changed since the link
// started, or whose claimed flow was gone when the server tried to record the completion.
var GitHubLinkEnded = server("GITHUB_LINK_ENDED", http.StatusConflict)
