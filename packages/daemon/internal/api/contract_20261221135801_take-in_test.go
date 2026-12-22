package api

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const takeInFixtureOperation = "f229c725-8f51-4293-815b-2174bda25122"

func init() {
	registerEntryTestRows(entryTestRows{
		entry:    takeInContract,
		requests: map[string]reflect.Type{"POST /legion/v1/children/take-in": reflect.TypeFor[TakeInRequest]()},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerTakeIn: {roots: typesOf(TakeInResponse{}), bodies: []any{
					TakeInResponse{Operation: takeInFixtureOperation, State: record.TakeInPending},
					TakeInResponse{Operation: takeInFixtureOperation, State: record.TakeInTaken},
					TakeInResponse{Operation: takeInFixtureOperation, State: record.TakeInRefused, Code: "TAKE_IN_HELD", Message: "The architect of LEGION-209 holds the work."},
				}},
			}
		},
		states: func(*testing.T) []State {
			return []State{{Admission: Admission{Held: []HeldIssue{
				{Issue: "LEGION-209", Reason: record.HeldTakingIn, HeldBy: []string{"LEGION-208"}},
				{Issue: "LEGION-210", Reason: record.HeldAwaitingPlan},
			}}}}
		},
	})
}

func TestTakeInAnswerGolden(t *testing.T) {
	golden(t, "take-in.json", TakeInResponse{Operation: takeInFixtureOperation, State: record.TakeInPending})
}
