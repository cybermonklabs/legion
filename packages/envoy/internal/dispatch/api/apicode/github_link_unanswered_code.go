package apicode

import "net/http"

// GitHubLinkUnanswered is a GitHub link completion whose code exchange or account lookup failed,
// other than by GitHub's refusal: GITHUB_LINK_FAILED, as GitHubLinkFailed is named, at 502.
var GitHubLinkUnanswered = server("GITHUB_LINK_FAILED", http.StatusBadGateway, "GitHub's code exchange or account lookup for the GitHub link failed, other than by refusing it.")
