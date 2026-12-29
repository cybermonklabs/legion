package api

import "reflect"

func init() {
	registerEntryTestRows(entryTestRows{
		entry: stallStoppedContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/stall/stopped": reflect.TypeFor[StallStoppedRequest](),
		},
	})
}
