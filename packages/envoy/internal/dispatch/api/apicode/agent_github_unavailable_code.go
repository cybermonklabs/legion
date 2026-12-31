package apicode

// AgentGitHubUnavailable refuses a GitHub read when the server holds no GitHub App, GitHub gives it
// no token for the repository, or GitHub does not answer the read.
var AgentGitHubUnavailable = frame("GITHUB_UNAVAILABLE")
