// Package github holds the bodies of the API's GitHub routes. Each type's name is the name of its
// schema in the published documents.
package github

// GitHubAccountStatus is the GitHub account linked to a browser principal.
type GitHubAccountStatus struct {
	State                string  `json:"state" enum:"connected,reconnect_required,unlinked"`
	GitHubUserID         *string `json:"github_user_id"`
	GitHubLogin          *string `json:"github_login"`
	ConnectionGeneration string  `json:"connection_generation"`
}

// GitHubSnippetAnswer is the lines of a GitHub file link, or null.
type GitHubSnippetAnswer struct {
	Snippet *GitHubSnippetLines `json:"snippet"`
}

type GitHubSnippetLines struct {
	Commit string   `json:"commit"`
	Path   string   `json:"path"`
	Lines  []string `json:"lines"`
}

type AppInstallationResponse struct {
	Installed bool `json:"installed"`
}

// GithubAgeInput is the body of the test hook that ages durable GitHub state.
type GithubAgeInput struct {
	Kind         string `json:"kind" enum:"visibility,proof,denial,token,pending_link,read_claim"`
	Repository   string `json:"repository,omitempty"`
	GitHubUserID string `json:"github_user_id,omitempty"`
	Person       string `json:"person,omitempty"`
	AgeMS        *int64 `json:"age_ms,omitempty"`
	ExpiresInMS  *int64 `json:"expires_in_ms,omitempty"`
}

// GithubAuthorityQuery is the query of the test hook that reads durable GitHub authority.
type GithubAuthorityQuery struct {
	Kind         string `query:"kind" enum:"visibility,proof,generation"`
	Repository   string `query:"repository"`
	GitHubUserID string `query:"github_user_id"`
}

type GithubAuthorityAnswer struct {
	ValidatedAtMS *int64  `json:"validated_at_ms,omitempty"`
	Generation    *string `json:"generation,omitempty"`
}
