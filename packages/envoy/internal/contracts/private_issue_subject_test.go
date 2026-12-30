package contracts

import (
	"slices"
	"testing"
)

func TestPrivateIssueSubjectsKeepTheirWrapperAndOwner(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ subject, project, issue, kind string }{
		{"private.BB.notifications.dispatch.issue.BB.BB-1.comment.created", "BB", "BB-1", "comment.created"},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", "BB", "BB-1", TaskDependencyChangedEvent},
		{"private.BB.notifications.dispatch.issue.BB.AA-1.issue.updated", "BB", "AA-1", "issue.updated"},
		{"private.BB.notifications.dispatch.issue.BB-1.comment.created", "", "", ""},
		{"private.BB.notifications.dispatch.issue.BB.comment.created", "", "", ""},
		{"private.BB.notifications.dispatch.issue.BB.BB-1", "", "", ""},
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

func TestATopicsPrivateIssueFiltersTakeItsEventsUnderTheirProjectAlone(t *testing.T) {
	t.Parallel()
	const every = "private.*.notifications.dispatch.issue.>"
	for _, row := range []struct {
		topic string
		want  []string
	}{
		{"notifications.>", []string{every}},
		{"notifications.dispatch.>", []string{every}},
		{"notifications.dispatch.issue.>", []string{every}},
		{"notifications.*.issue.BB.>", []string{"private.BB.notifications.dispatch.issue.BB.>"}},

		{"notifications.dispatch.issue.BB.>", []string{"private.BB.notifications.dispatch.issue.BB.>"}},
		{"notifications.dispatch.issue.BB.*.>", []string{"private.BB.notifications.dispatch.issue.BB.*.>"}},
		{"notifications.dispatch.issue.BB.*.comment.*", []string{"private.BB.notifications.dispatch.issue.BB.*.comment.*"}},
		{"notifications.dispatch.issue.BB.BB-1.>", []string{"private.BB.notifications.dispatch.issue.BB.BB-1.>"}},
		{"notifications.dispatch.issue.BB.BB-1.issue.updated", []string{"private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated"}},
		{"notifications.dispatch.issue.BB.BB-1", nil},
		{"notifications.dispatch.issue.BB.comment.created", nil},

		{"notifications.dispatch.issue.BB-1.>", []string{"private.BB.notifications.dispatch.issue.BB.BB-1.>"}},
		{"notifications.dispatch.issue.BB-1.issue.updated", []string{"private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated"}},
		{"notifications.dispatch.issue.BB-1.*.created", []string{"private.BB.notifications.dispatch.issue.BB.BB-1.*.created"}},
		{"notifications.dispatch.issue.BB-1", nil},

		{"notifications.dispatch.issue.*", nil},
		{"notifications.dispatch.issue.*.>", []string{"private.*.notifications.dispatch.issue.*.>"}},
		{"notifications.dispatch.issue.*.*.>", []string{"private.*.notifications.dispatch.issue.*.*.>"}},
		{"notifications.dispatch.issue.*.*", []string{"private.*.notifications.dispatch.issue.*.*.*"}},
		{"notifications.dispatch.issue.*.BB-1.>", []string{"private.*.notifications.dispatch.issue.*.BB-1.>"}},
		{"notifications.dispatch.issue.*.BB-1.workflow.task.dependency_changed", []string{"private.*.notifications.dispatch.issue.*.BB-1.workflow.task.dependency_changed"}},
		{"notifications.dispatch.issue.*.comment.created", []string{"private.*.notifications.dispatch.issue.*.*.comment.created"}},
		{"notifications.dispatch.issue.*.comment.>", []string{"private.*.notifications.dispatch.issue.*.*.comment.>"}},
		{"notifications.dispatch.issue.*.*.comment.created", []string{
			"private.*.notifications.dispatch.issue.*.*.comment.created",
			"private.*.notifications.dispatch.issue.*.*.*.comment.created",
		}},
		{"notifications.dispatch.issue.*.*.created.>", []string{
			"private.*.notifications.dispatch.issue.*.*.created.>",
			"private.*.notifications.dispatch.issue.*.*.*.created.>",
		}},
		{"notifications.dispatch.issue.*.*.*", []string{
			"private.*.notifications.dispatch.issue.*.*.*",
			"private.*.notifications.dispatch.issue.*.*.*.*",
		}},

		{"notifications.agent.ses_a", nil},
		{"notifications.dispatch.issue", nil},
		{"notifications.dispatch.record.>", nil},
		{"private.BB.notifications.dispatch.issue.BB.>", nil},
		{"notifications.dispatch.issue.BB.>.issue.updated", nil},
		{"notifications.dispatch.issue.BB.BB-1.", nil},
		{"notifications.dispatch.issue.BB.BB-1.issue.*updated", nil},
	} {
		if got := PrivateDispatchIssueFilters(row.topic); !slices.Equal(got, row.want) {
			t.Errorf("PrivateDispatchIssueFilters(%q) = %q, want %q", row.topic, got, row.want)
		}
		for _, room := range []int{0, 256} {
			dst, ends := append(make([]byte, 0, len("before ")+room), "before "...), []int{len("before ")}
			text, after := AppendPrivateDispatchIssueFilters(dst, ends, row.topic)
			var appended []string
			for index, end := range after[1:] {
				appended = append(appended, string(text[after[index]:end]))
			}
			if !slices.Equal(appended, row.want) || string(text[:after[0]]) != "before " || len(text) != after[len(after)-1] {
				t.Errorf("AppendPrivateDispatchIssueFilters after %q for %q with room for %d bytes = %q ending at %v, want %q after it", "before ", row.topic, room, text, after, row.want)
			}
		}
	}
}

func requireAppends(t *testing.T, name string, appendTo func(dst []byte, topic string) ([]byte, bool), topic, want string) {
	t.Helper()
	const before = "before "
	for _, room := range []int{len(before), 256} {
		dst := append(make([]byte, 0, room), before...)
		got, ok := appendTo(dst, topic)
		if string(got) != before+want || ok != (want != "") {
			t.Errorf("%s(%q, %q) with room for %d bytes = %q, %t; want %q, %t", name, before, topic, room, got, ok, before+want, want != "")
		}
		if string(dst) != before {
			t.Errorf("%s(%q, %q) with room for %d bytes changed the bytes given to %q", name, before, topic, room, dst)
		}
	}
}
