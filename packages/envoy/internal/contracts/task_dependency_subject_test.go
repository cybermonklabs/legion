package contracts

import "testing"

func TestTaskDependencySubjectsKeepTheirTargetProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		subject string
		project string
		issue   string
	}{
		{"notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", "BB", "BB-1"},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", "BB", "BB-1"},
		{"private.AA.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", "", ""},
		{"private.BB.notifications.dispatch.issue.BB.AA-1.workflow.task.dependency_changed", "", ""},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.changed", "", ""},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed.extra", "", ""},
		{"private.*.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", "", ""},
		{"notifications.dispatch.issue.BB-1.workflow.task.dependency_changed", "", ""},
	} {
		project, issue, valid := DispatchTaskDependencySubjectParts(row.subject)
		if project != row.project || issue != row.issue || valid != (row.project != "") {
			t.Errorf("subject %q names %q/%q, valid %t; want %q/%q", row.subject, project, issue, valid, row.project, row.issue)
		}
	}
}
