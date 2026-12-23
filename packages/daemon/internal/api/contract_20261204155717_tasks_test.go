package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  tasksContract,
		states: func(t *testing.T) []State { return []State{taskStateFixture(t)} },
	})
}

// taskStateFixture is the state route's snapshot of the daemon's task seed.
func taskStateFixture(t *testing.T) State {
	t.Helper()
	return composedFixture(t, apifixture.Path("state-tasks.json"))
}

func TestIssueTaskRecordGolden(t *testing.T) {
	t.Parallel()
	stateGolden(t, "issue-task-record.json", taskStateFixture(t).Issues[recordGoldenIssue])
}
