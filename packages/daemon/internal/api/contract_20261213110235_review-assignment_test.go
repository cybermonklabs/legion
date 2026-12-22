package api

import "reflect"

// The test rows of the review-assignment entry (contract_20261213110235_review-assignment.go): the
// one route it adds, which decodes a body the plugin sends. Its answer is the empty object, an
// answer older than the entry, so it adds no answer fixture.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: reviewAssignmentContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/reviews/assign": reflect.TypeFor[ReviewAssignRequest](),
		},
	})
}
