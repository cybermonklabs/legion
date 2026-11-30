package api

import "reflect"

// The test rows of the step-verdicts entry (contract_20261130095336_step-verdicts.go): the route it
// adds, which decodes a body the reviewer's and the architect's plugins send. It adds no answer,
// since the route answers the empty object, and no key to the state, so it has no answer fixtures,
// no state rows and no band to carry.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: stepVerdictsContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/review-verdict": reflect.TypeFor[ReviewVerdictRequest](),
		},
	})
}
