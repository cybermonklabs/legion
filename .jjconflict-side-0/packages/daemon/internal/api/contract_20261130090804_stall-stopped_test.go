package api

import "reflect"

// The test rows of the stall-stopped entry (contract_20261130090804_stall-stopped.go): the one
// route it adds, which decodes a body the plugin sends. Its answer is the empty object, an answer
// older than the entry, so it adds no answer fixture.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: stallStoppedContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/stall/stopped": reflect.TypeFor[StallStoppedRequest](),
		},
	})
}
