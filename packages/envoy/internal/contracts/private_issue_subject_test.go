package contracts

import "testing"

func TestPrivateIssueSubjectsKeepTheirWrapperAndOwner(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ subject, project, issue, kind string }{
		{"private.BB.notifications.dispatch.issue.BB-1.comment.created", "BB", "BB-1", "comment.created"},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", "BB", "BB-1", TaskDependencyChangedEvent},
		{"private.BB.notifications.dispatch.issue.BB.AA-1.issue.updated", "BB", "AA-1", "issue.updated"},
		{"private.AA.notifications.dispatch.issue.BB.BB-1.issue.updated", "", "", ""},
		{"private.*.notifications.dispatch.issue.BB.BB-1.issue.updated", "", "", ""},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.issue..updated", "", "", ""},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.>", "", "", ""},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.", "", "", ""},
		{"notifications.dispatch.issue.BB.BB-1.issue.updated", "", "", ""},
	} {
		project, issue, kind, valid := PrivateDispatchIssueSubjectParts(row.subject)
		if project != row.project || issue != row.issue || kind != row.kind || valid != (row.project != "") {
			t.Errorf("subject %q names %q/%q/%q, valid %t; want %q/%q/%q", row.subject, project, issue, kind, valid, row.project, row.issue, row.kind)
		}
	}
}

func TestPrivateIssueFiltersPreserveTheFollowedFamily(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ topic, want string }{
		{"notifications.>", "private.*.notifications.dispatch.issue.>"},
		{"notifications.dispatch.>", "private.*.notifications.dispatch.issue.>"},
		{"notifications.dispatch.issue.>", "private.*.notifications.dispatch.issue.>"},
		{"notifications.dispatch.issue.BB.>", "private.BB.notifications.dispatch.issue.BB.>"},
		{"notifications.dispatch.issue.BB.BB-1.>", "private.BB.notifications.dispatch.issue.BB.BB-1.>"},
		{"notifications.dispatch.issue.BB-1.>", "private.*.notifications.dispatch.issue.BB-1.>"},
		{"notifications.dispatch.issue.*.BB-1.workflow.task.dependency_changed", "private.*.notifications.dispatch.issue.*.BB-1.workflow.task.dependency_changed"},
		{"notifications.dispatch.issue.BB.BB-1.issue.updated", "private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated"},
		{"notifications.dispatch.record.>", ""},
		{"private.BB.notifications.dispatch.issue.BB.>", ""},
		{"notifications.dispatch.issue.BB.>.issue.updated", ""},
		{"notifications.dispatch.issue.BB.BB-1.", ""},
		{"notifications.dispatch.issue.BB.BB-1.issue.*updated", ""},
	} {
		got, valid := PrivateDispatchIssueFilter(row.topic)
		if got != row.want || valid != (row.want != "") {
			t.Errorf("private filter of %q = %q, %t; want %q", row.topic, got, valid, row.want)
		}
	}
}
