package apicode

// AgentGitHubUnavailable refuses a GitHub read when GitHub gives the server no token for the
// repository, or GitHub does not answer the read.
var AgentGitHubUnavailable = frame("GITHUB_UNAVAILABLE")
