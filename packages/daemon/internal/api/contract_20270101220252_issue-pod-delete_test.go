package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: issuePodDeleteContract,
		requests: map[string]reflect.Type{
			"POST " + issuePodDeletePath: reflect.TypeFor[PodDeleteRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerPodDelete: {roots: typesOf(PodDeleteResponse{}), bodies: []any{PodDeleteResponse{Pod: "legion-legion-209", TriesGoOn: true}}},
			}
		},
	})
}
