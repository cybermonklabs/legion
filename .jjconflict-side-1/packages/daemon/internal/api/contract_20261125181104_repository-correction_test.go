package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: repositoryCorrectionContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/owed": reflect.TypeFor[OwedRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerOwed: {roots: typesOf(OwedResponse{}), bodies: []any{OwedResponse{
					Owes: true, Work: "the testing phase of LEGION-208", Architect: "legion-legion-legion-208-architect",
				}}},
			}
		},
	})
}
