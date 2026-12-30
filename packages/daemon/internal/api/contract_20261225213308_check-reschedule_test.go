package api

import (
	"reflect"
	"testing"
	"time"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: checkRescheduleContract,
		requests: map[string]reflect.Type{
			"POST " + checkRescheduleRoute: reflect.TypeFor[CheckRescheduleRequest](),
		},
		answers: func(t *testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerCheckReschedule: {roots: typesOf(CheckRescheduleResponse{}), bodies: []any{
					CheckRescheduleResponse{WakeAt: time.Date(2026, 12, 26, 21, 0, 0, 0, time.UTC)},
				}},
			}
		},
	})
}
