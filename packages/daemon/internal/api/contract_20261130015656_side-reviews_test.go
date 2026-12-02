package api

import "reflect"

// The test rows of the side-reviews entry (contract_20261130015656_side-reviews.go): the two routes
// it adds, each of which decodes a body the controller's plugin sends. It adds no answer, since both
// routes answer the empty object, and no key to the state, so it has no answer fixtures, no state
// rows and no band to carry.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: sideReviewsContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/pull-request-reviewer": reflect.TypeFor[PullRequestReviewerRequest](),
			"POST /legion/v1/pull-request-verdict":  reflect.TypeFor[PullRequestVerdictRequest](),
		},
	})
}
