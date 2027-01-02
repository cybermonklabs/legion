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
