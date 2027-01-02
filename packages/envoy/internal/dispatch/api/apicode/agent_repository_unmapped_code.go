package apicode

// AgentRepositoryUnmapped refuses a GitHub read of a repository that no project the run may read
// names, or one that GitHub sends outside its API.
var AgentRepositoryUnmapped = frame("GITHUB_REPOSITORY_UNMAPPED")
