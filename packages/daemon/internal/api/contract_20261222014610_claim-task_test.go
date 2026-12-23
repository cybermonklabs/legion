package api

import (
	"reflect"
	"testing"
)

// The test rows of the claim-task entry (dispatch://INFRA-3570): the request of the route it adds,
// a row of pluginRequests, and the answer's fixture, a row of answerFixtures, whose body carries
// both keys of a ClaimTaskResponse, the claim-task.json golden's own value.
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

// claimTaskGolden is the claim-task.json golden's value: a claim answered its pending task, which
// carries every key of a ClaimTaskResponse.
var claimTaskGolden = ClaimTaskResponse{Task: "Test LEGION-208's head.", DeliveryID: "outbox:42"}

// The answer this entry adds, written from the body its answer row above records: claim-task.json
// is a claim answered its pending task, with the delivery's id.
func TestClaimTaskAnswerGolden(t *testing.T) {
	golden(t, "claim-task.json", claimTaskGolden)
}
