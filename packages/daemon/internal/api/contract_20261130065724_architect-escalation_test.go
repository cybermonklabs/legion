package api

import "reflect"

func init() {
	registerEntryTestRows(entryTestRows{
		entry: architectEscalationContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/escalations": reflect.TypeFor[EscalateRequest](),
		},
	})
}
