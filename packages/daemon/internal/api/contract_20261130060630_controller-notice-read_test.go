package api

import (
	"encoding/json"
	"reflect"
	"testing"
)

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
