//go:build testhooks

package github

// GithubAgeInput is the body of the test hook that ages durable GitHub state.
type GithubAgeInput struct {
	Kind         string `json:"kind" enum:"visibility,proof,denial,token,pending_link,read_claim"`
	Repository   string `json:"repository,omitempty"`
	GitHubUserID string `json:"github_user_id,omitempty"`
	Person       string `json:"person,omitempty"`
	AgeMS        *int64 `json:"age_ms,omitempty"`
	ExpiresInMS  *int64 `json:"expires_in_ms,omitempty"`
}

// GithubAuthorityAnswer is what the test hook that reads durable GitHub authority answers.
type GithubAuthorityAnswer struct {
	ValidatedAtMS *int64  `json:"validated_at_ms,omitempty"`
	Generation    *string `json:"generation,omitempty"`
}
