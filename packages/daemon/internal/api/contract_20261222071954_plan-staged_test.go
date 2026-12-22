package api

import "testing"

func init() {
	registerEntryTestRows(entryTestRows{
		entry: planStagedContract,
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerPlanRegister: {bodies: []any{
					PlanRegisterResponse{Staged: &StagedPlanResponse{Operation: takeInFixtureOperation, State: "pending"}},
					PlanRegisterResponse{Staged: &StagedPlanResponse{Operation: takeInFixtureOperation, State: "taken"}},
					PlanRegisterResponse{Staged: &StagedPlanResponse{Operation: takeInFixtureOperation, State: "refused", Code: "TAKE_IN_HELD", Message: "The child started work."}},
				}},
			}
		},
	})
}
