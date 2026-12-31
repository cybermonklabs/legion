package github

// AppInstallationResponse is the answer of GET /api/v2/repositories/{owner}/{repo}/app-installation:
// whether Dispatch's GitHub App is installed on the repository.
type AppInstallationResponse struct {
	Installed bool `json:"installed"`
}
