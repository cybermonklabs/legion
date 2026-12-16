package api

import "reflect"

func init() {
	registerEntryTestRows(entryTestRows{
		entry: repositoryVisibilityContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/repositories/visibility": reflect.TypeFor[RepositoryVisibilityRequest](),
		},
	})
}

// RepositoryVisibilityRequest is the request body the route this entry added took: the entry's
// record composes the route's shape from it, and private-name-rules-removed retired the route.
type RepositoryVisibilityRequest struct {
	BootToken  string `json:"bootToken"`
	Generation uint64 `json:"generation"`
	Repository string `json:"repository"`
}
