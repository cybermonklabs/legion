package api

import "reflect"

// The test rows of the architect-escalation entry (contract_20261130065724_architect-escalation.go):
// the one route it adds, which decodes a body the plugin sends. Its answer is the empty object, an
// answer older than the entry, so it adds no answer fixture.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: architectEscalationContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/escalations": reflect.TypeFor[EscalateRequest](),
		},
	})
}
