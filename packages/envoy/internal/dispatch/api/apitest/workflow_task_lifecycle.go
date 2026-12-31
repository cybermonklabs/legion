//go:build testhooks

package apitest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

const LifecycleNextHead = "abcdef0123456789abcdef0123456789abcdef01"

func JoinedTask() map[string]any {
	return map[string]any{"id": "join", "role": "joiner", "merges": true}
}

func ReviewOfJoin(id string) map[string]any {
	return map[string]any{"id": id, "role": "reviewer", "attests": []string{"join"}}
}

func TaskSlotIn(t *testing.T, w workflowstore.TaskWorkflow, task string) workflowstore.TaskSlot {
	t.Helper()
	for _, slot := range w.Tasks {
		if slot.ID == task {
			return slot
		}
	}
	t.Fatalf("workflow has no task %s", task)
	return workflowstore.TaskSlot{}
}

func TaskAttemptIn(t *testing.T, w workflowstore.TaskWorkflow, id string) workflowstore.TaskAttempt {
	t.Helper()
	for _, attempt := range w.Attempts {
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("workflow has no attempt %s", id)
	return workflowstore.TaskAttempt{}
}
