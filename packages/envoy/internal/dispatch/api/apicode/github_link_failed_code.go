package apicode

import "net/http"

// GitHubLinkFailed is a GitHub link completion whose flow or connection the database could not
// read or record. GitHubLinkUnanswered answers a completion GitHub did not answer under the same
// name.
var GitHubLinkFailed = server("GITHUB_LINK_FAILED", http.StatusInternalServerError, "The GitHub link's pending flow could not be read or the link could not be recorded.")
