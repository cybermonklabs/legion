package api

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: subWorkflowReportContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/sub-workflows/report": reflect.TypeFor[SubWorkflowReportRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerSubWorkflowReport: {roots: typesOf(SubWorkflowReportResponse{}), bodies: []any{
					SubWorkflowReportResponse{Taken: true},
					SubWorkflowReportResponse{Unchanged: true},
				}},
			}
		},
		states: func(t *testing.T) []State { return []State{withSubWorkflowWitness(populatedState(t))} },
		carry:  withSubWorkflowWitness,
	})
}

func withSubWorkflowWitness(state State) State {
	for key, issue := range state.Issues {
		issue.SubWorkflows = map[string]stateevent.SubWorkflowState{"group": {Generation: 1, BlockID: "block-group", WorkReady: true}}
		state.Issues[key] = issue
	}
	return state
}

func TestSubWorkflowReportAnswerGoldens(t *testing.T) {
	t.Parallel()
	golden(t, "sub-workflow-report.json", SubWorkflowReportResponse{Taken: true})
	golden(t, "sub-workflow-report-unchanged.json", SubWorkflowReportResponse{Unchanged: true})
}
