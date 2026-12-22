package api

import "testing"

func init() {
	registerEntryTestRows(entryTestRows{
		entry: taskStopResultContract,
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerTaskStop: {roots: typesOf(TaskStopResponse{}), bodies: []any{
					TaskStopResponse{}, TaskStopResponse{Message: taskStopNoPlanMessage},
				}},
			}
		},
	})
}

func TestTaskStopAwaitingPlanGolden(t *testing.T) {
	golden(t, "task-stop-awaiting-plan.json", TaskStopResponse{Message: taskStopNoPlanMessage})
}
