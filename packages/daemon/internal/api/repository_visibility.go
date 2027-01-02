package api

type RepositoryVisibilityRequest struct {
	BootToken  string `json:"bootToken"`
	Generation uint64 `json:"generation"`
	Repository string `json:"repository"`
}
