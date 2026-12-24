package api

import "reflect"

func init() {
	registerEntryTestRows(entryTestRows{
		entry: escalationToContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/escalations": reflect.TypeFor[EscalateRequest](),
			"POST /legion/v1/phase/retry": reflect.TypeFor[PhaseRetryRequest](),
		},
	})
}
