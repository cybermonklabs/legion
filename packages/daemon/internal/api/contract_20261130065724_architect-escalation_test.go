package api

import "reflect"

type historicalEscalateRequest struct {
	GrantID   string `json:"grantId"`
	RequestID string `json:"requestId"`
	Reason    string `json:"reason"`
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: architectEscalationContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/escalations": reflect.TypeFor[historicalEscalateRequest](),
		},
	})
}
