package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTakeTaskKeyOfTheNamedTask(t *testing.T) {
	t.Parallel()
	closed := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name, task, want string
		block            string
		slots            []dispatch.WorkflowTaskSlot
	}{
		{"block ID", "build", "b1", "b1", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "b1"}}},
		{"default plan", "build", "default/build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}}},
		{"key carried from a default plan", "build", "default/build", "b1", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}}},
		{"cancelled slot of the same ID before the open one", "build", "b1", "b1", []dispatch.WorkflowTaskSlot{
			{ID: "build", Key: "default/build", Cancelled: true}, {ID: "build", Key: "b1"}}},
		{"only a cancelled slot", "build", "build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build", Cancelled: true}}},
		{"closed slot", "build", "default/build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build", ClosedAt: &closed}}},
		{"a key", "default/build", "default/build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}}},
		{"a key before an ID", "build", "build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}, {ID: "other", Key: "build"}}},
		{"the plan", "@plan", "@plan", "", []dispatch.WorkflowTaskSlot{{ID: "@plan", Key: "default/@plan"}}},
		{"unknown name", "missing", "missing", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			definitions := []dispatch.WorkflowTask{{ID: "build", BlockID: test.block}, {ID: "other", BlockID: "build"}}
			source := dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: definitions}, Tasks: test.slots}
			if got := originalTaskKey(source, test.task); got != test.want {
				t.Fatalf("originalTaskKey(%q) = %q, want %q", test.task, got, test.want)
			}
		})
	}
}
