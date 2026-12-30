package api

import "reflect"

type historicalStallStoppedRequest struct {
	GrantID    string `json:"grantId"`
	ToolCallID string `json:"toolCallId"`
	Tool       string `json:"tool"`
	Stop       string `json:"stop"`
	Exits      int    `json:"exits,omitempty"`
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: stallStoppedContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/stall/stopped": reflect.TypeFor[historicalStallStoppedRequest](),
		},
	})
}
