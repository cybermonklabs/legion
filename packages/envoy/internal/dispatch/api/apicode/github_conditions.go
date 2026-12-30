package apicode

var (
	// GitHubReadFailed is a read of GitHub that did not answer: a rate limit, a 5xx, a transport
	// failure.
	GitHubReadFailed = Condition{"github read failed"}
)

var (
	// RepositoryPathInvalid is a repository path whose owner or name GitHub does not allow.
	RepositoryPathInvalid = Condition{"repository path invalid"}
	// GitHubAppKeyMissing is a read of GitHub's App on a Dispatch that holds no App key.
	GitHubAppKeyMissing = Condition{"github app key missing"}
)
