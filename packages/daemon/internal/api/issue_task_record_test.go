package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
)

func taskStateFixture(t *testing.T) State {
	t.Helper()
	return composedFixture(t, apifixture.Path("state-tasks.json"))
}

func TestIssueTaskRecordGolden(t *testing.T) {
	t.Parallel()
	stateGolden(t, "issue-task-record.json", taskStateFixture(t).Issues[recordGoldenIssue])
}
