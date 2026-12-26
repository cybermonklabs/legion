package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: claimTaskContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/task": reflect.TypeFor[ClaimTaskRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerClaimTask: {roots: typesOf(ClaimTaskResponse{}), bodies: []any{claimTaskGolden}},
			}
		},
	})
}

var claimTaskGolden = ClaimTaskResponse{Task: "Test LEGION-208's head.", DeliveryID: "outbox:42"}

// The answer this entry adds, written from the body its answer row above records: claim-task.json
// is a claim answered its pending task, with the delivery's id.
func TestClaimTaskAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "claim-task.json", claimTaskGolden)
}
