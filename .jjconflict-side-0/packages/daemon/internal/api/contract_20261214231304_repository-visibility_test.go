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
