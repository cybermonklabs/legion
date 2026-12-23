package api

import "reflect"

func init() {
	registerEntryTestRows(entryTestRows{
		entry: reviewAssignmentContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/reviews/assign": reflect.TypeFor[ReviewAssignRequest](),
		},
	})
}
