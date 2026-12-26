package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: takeTaskContract,
		requests: map[string]reflect.Type{
			"POST " + taskTakePath: reflect.TypeFor[TaskTakeRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerTaskTake: {roots: typesOf(TaskTakeResponse{}), bodies: []any{TaskTakeResponse{
					Issue: "SOURCE-12", Task: "@plan", Attempt: "24ba7cc0-9418-4c22-9ce0-52148a4bd885",
				}}},
			}
		},
	})
}
