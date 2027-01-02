package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: issueRetryContract,
		requests: map[string]reflect.Type{
			"POST " + issueRetryPath: reflect.TypeFor[IssueRetryRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerIssueRetry: {roots: typesOf(IssueRetryResponse{}), bodies: []any{IssueRetryResponse{Issues: []string{"LEGION-209"}}}},
			}
		},
	})
}
