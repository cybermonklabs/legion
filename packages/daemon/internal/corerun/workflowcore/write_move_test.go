package workflowcore

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestWriteMoveRefusesANonRunningMoveThatIsNotARelease(t *testing.T) {
	t.Parallel()
	for _, state := range []workflow.TaskState{workflow.TaskDone, workflow.TaskVerifying} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			core := Core{}
			err := core.writeMove(t.Context(), nil, deferred{
				subject: "LEGION-208",
				line:    line{task: record.PlanTask{Task: "build"}},
				state:   state,
			})
			if err == nil || !strings.Contains(err.Error(), "build") || !strings.Contains(err.Error(), string(state)) {
				t.Fatalf("deferred %s move of build returned %v; want an error naming the task and state", state, err)
			}
		})
	}
}
