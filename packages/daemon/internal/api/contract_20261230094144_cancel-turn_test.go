package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: cancelTurnContract,
		requests: map[string]reflect.Type{
			"POST " + cancelTurnPath: reflect.TypeFor[CancelTurnRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerCancelTurn: {roots: typesOf(CancelTurnResponse{}), bodies: []any{CancelTurnResponse{Cancelled: true}}},
			}
		},
	})
}
