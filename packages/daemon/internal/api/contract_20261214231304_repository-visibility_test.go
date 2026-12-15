package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: repositoryVisibilityContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/repositories/visibility": reflect.TypeFor[RepositoryVisibilityRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerRepositoryVisibility: {roots: typesOf(RepositoryVisibilityResponse{}), bodies: []any{
					RepositoryVisibilityResponse{Visibility: "private", ReadAt: "2026-01-01T00:00:00Z"},
				}},
			}
		},
	})
}
