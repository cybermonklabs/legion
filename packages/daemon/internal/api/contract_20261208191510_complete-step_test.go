package api

import "reflect"

// The complete-step entry adds one plugin request. Its existing empty-object answer already has
// a fixture, and the route adds no key to that answer, so no answer row is needed here.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: completeStepContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/steps/complete": reflect.TypeFor[CompleteStepRequest](),
		},
	})
}
