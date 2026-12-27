package api

import (
	"reflect"
	"testing"
	"time"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: currentTaskContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/task":      reflect.TypeFor[ClaimTaskRequest](),
			"POST /legion/v1/handoff/complete": reflect.TypeFor[HandoffCompleteRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerClaimTaskRead: {roots: typesOf(ClaimTaskReadResponse{}), bodies: []any{
					claimTaskReadGolden,
					ClaimTaskReadResponse{State: TaskStateNone},
					ClaimTaskReadResponse{State: TaskStateHeld, Held: TaskHeldPause},
				}},
			}
		},
	})
}

var claimTaskReadGolden = ClaimTaskReadResponse{State: TaskStateTask, DeliveryID: "outbox:43", Task: "Your declared wait has elapsed.",
	Started: true, More: true, Kind: TaskKindNews, Directory: "/workspace/LEGION-208",
	Wait: &WaitView{ID: "wait-a", Issue: "LEGION-208", Generation: 1, Task: "main", Kind: "testing", Position: 2, Attempt: 1,
		Claim: "legion-legion-legion-208-tester", WaitingOn: "the check result",
		WakeAt: time.Date(2026, 12, 27, 19, 0, 0, 0, time.UTC), DeclaredAt: time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC),
		TakenEntry: 3, TakenDelivery: "outbox:42"}}

func TestClaimTaskReadAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "claim-task-read.json", claimTaskReadGolden)
}
