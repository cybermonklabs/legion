package apicode

import "net/http"

// GitHubUpstream is the GitHub proxy's read of GitHub that failed or that GitHub's answer could
// not serve.
var GitHubUpstream = server("GITHUB_UPSTREAM", http.StatusBadGateway, "The GitHub proxy's read of GitHub failed, or GitHub's answer is one the proxy cannot serve.")
