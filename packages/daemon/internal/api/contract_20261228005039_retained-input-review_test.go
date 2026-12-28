package api

import (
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
			return []State{{Issues: map[string]Issue{
				"LEGION-403": {Key: "LEGION-403", Tree: "LEGION-403", Generation: 1,
					Phase: phase.Reviewing, Status: "in_progress", Tasks: []TaskView{{
						ID: "join", State: "running", Wait: "retained-input-base", Needs: []string{"input"},
					}}},
			}}}
		},
	})
}
