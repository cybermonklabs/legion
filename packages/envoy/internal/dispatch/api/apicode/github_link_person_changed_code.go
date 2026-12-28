package apicode

import "net/http"

// GitHubLinkPersonChanged is a GitHub link completion by another person, principal or session
// than the one that started its flow.
var GitHubLinkPersonChanged = server("GITHUB_LINK_PERSON_CHANGED", http.StatusForbidden, "The GitHub link was started by another person, principal or session than the one completing it.")
