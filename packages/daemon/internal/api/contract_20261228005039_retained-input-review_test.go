package api

import (
	"maps"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: retainedInputReviewContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/reviews/retained-input": reflect.TypeFor[RetainedReviewRequest](),
			"POST " + PullCreationRoute:              reflect.TypeFor[PullCreationRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerRetainedReview: {roots: typesOf(EmptyResponse{}), bodies: []any{EmptyResponse{}}},
			}
		},
		states: func(*testing.T) []State {
			issue := retainedInputReviewIssue("LEGION-403")
			return []State{{Issues: map[string]Issue{issue.Key: issue}}}
		},
		carry: func(state State) State {
			issue := retainedInputReviewIssue("LEGION-404")
			state.Issues = maps.Clone(state.Issues)
			state.Issues[issue.Key] = issue
			return state
		},
	})
}

func retainedInputReviewIssue(key string) Issue {
	return Issue{Key: key, Tree: key, Generation: 1,
		Phase: phase.Reviewing, Status: "in_progress", Tasks: []TaskView{{
			ID: "join", State: "running", Wait: "retained-input-base", Needs: []string{"input"},
		}}}
}
