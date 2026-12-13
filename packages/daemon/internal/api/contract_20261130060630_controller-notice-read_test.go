package api

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The test rows of the controller-notice-read entry (contract_20261130060630_controller-notice-read.go):
// the one route it adds, which decodes a body the plugin sends, and the body of the one answer it
// adds, whose notice is carried whole.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: controllerNoticeReadContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/controller/notice": reflect.TypeFor[ControllerNoticeRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerControllerNotice: {roots: typesOf(ControllerNoticeResponse{}), bodies: []any{ControllerNoticeResponse{
					Issue:  "LEGION",
					Notice: json.RawMessage(`{"kind":"tick","origin":"daemon","class":"wake","key":"legion-outbox:1"}`),
				}}},
			}
		},
	})
}
