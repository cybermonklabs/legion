package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type slotlessTaskPod struct {
	*fake.Runtime
	placements atomic.Int32
}

func (p *slotlessTaskPod) TaskPodPlacement(context.Context, string, claim.Agent, claim.Role) (string, runtime.PodLack, error) {
	p.placements.Add(1)
	return "team-pod", runtime.PodLack{Slot: true, Role: true}, nil
}

func TestATakeOfAnOwnerTaskAsksNoWorkerPodPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		task    dispatch.WorkflowTask
		refused bool
	}{
		{name: "the owner's acceptance", task: dispatch.WorkflowTask{ID: "accept", Role: "acceptance", Type: "review", Agent: "owner"}},
		{name: "the owner's implementation", task: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"}},
		{name: "a reviewer", task: dispatch.WorkflowTask{ID: "review", Role: "reviewer"}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := &slotlessTaskPod{Runtime: fake.NewRuntime()}
			err := outsideTakePodRefusal(t.Context(), pod, custodyTestIssue, tc.task, taskRuntimeRole(tc.task.Role))
			if !tc.refused {
				if err != nil || pod.placements.Load() != 0 {
					t.Fatalf("the take of %s answered %v after %d pod place reads, want no refusal and no read", tc.name, err, pod.placements.Load())
				}
				return
			}
			if !errors.Is(err, api.ErrTaskTakeRefused) || err == nil || !strings.Contains(err.Error(), "the worker pod lacks") || pod.placements.Load() != 1 {
				t.Fatalf("the take of %s answered %v after %d pod place reads, want one read and a refusal naming what the worker pod lacks", tc.name, err, pod.placements.Load())
			}
		})
	}
}
