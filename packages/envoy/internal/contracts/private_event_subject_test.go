package contracts

import (
	"slices"
	"testing"
)

func TestPrivateProjectAndDocumentSubjectsKeepTheirWrapperAndOwner(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ subject, project, slug, kind string }{
		{"private.BB.notifications.dispatch.project.BB.project.updated", "BB", "", "project.updated"},
		{"private.BB.notifications.dispatch.project.BB.project.access_changed", "BB", "", "project.access_changed"},
		{"private.BB.notifications.dispatch.document.BB.design-md.artifact.version", "BB", "design-md", "artifact.version"},
		{"private.AA.notifications.dispatch.project.BB.project.updated", "", "", ""},
		{"private.AA.notifications.dispatch.document.BB.design-md.artifact.version", "", "", ""},
		{"private.*.notifications.dispatch.project.BB.project.updated", "", "", ""},
		{"private.BB.notifications.dispatch.project.BB", "", "", ""},
		{"private.BB.notifications.dispatch.project.BB.project..updated", "", "", ""},
		{"private.BB.notifications.dispatch.project.BB.>", "", "", ""},
		{"private.BB.notifications.dispatch.document.BB.design-md", "", "", ""},
		{"private.BB.notifications.dispatch.document.BB..artifact.version", "", "", ""},
		{"private.BB.notifications.dispatch.document.BB.design-md.", "", "", ""},
		{"private.AA.notifications.dispatch.record.BB.BB-1.plan.recorded", "", "", ""},
		{"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded.extra", "", "", ""},
		{"notifications.dispatch.record.BB.BB-1.plan.recorded", "", "", ""},
		{"notifications.dispatch.project.BB.project.updated", "", "", ""},
	} {
		project, kind, isProject := PrivateDispatchProjectSubjectParts(row.subject)
		slug := ""
		if !isProject {
			project, slug, kind, _ = PrivateDispatchDocumentSubjectParts(row.subject)
		}
		if project != row.project || slug != row.slug || kind != row.kind {
			t.Errorf("subject %q names %q/%q/%q, want %q/%q/%q", row.subject, project, slug, kind, row.project, row.slug, row.kind)
		}
		if got := IsPrivateDispatchEventSubject(row.subject); got != (row.project != "") {
			t.Errorf("IsPrivateDispatchEventSubject(%q) = %t", row.subject, got)
		}
	}
	for _, subject := range []string{
		"private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated",
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
	} {
		_, _, project := PrivateDispatchProjectSubjectParts(subject)
		_, _, _, document := PrivateDispatchDocumentSubjectParts(subject)
		if project || document || !IsPrivateDispatchEventSubject(subject) {
			t.Errorf("subject %q: a project event's %t, a document event's %t, a private event's %t, want the last alone",
				subject, project, document, IsPrivateDispatchEventSubject(subject))
		}
	}
}

func TestATopicsPrivateFiltersTakeItsEventsAndRecordsUnderTheirProjectAlone(t *testing.T) {
	t.Parallel()
	every := []string{
		"private.*.notifications.dispatch.issue.>",
		"private.*.notifications.dispatch.project.>",
		"private.*.notifications.dispatch.document.>",
		"private.*.notifications.dispatch.record.>",
	}
	for _, row := range []struct {
		topic string
		want  []string
	}{
		{"notifications.>", every},
		{"notifications.dispatch.>", every},
		{"notifications.dispatch.issue.BB.>", []string{"private.BB.notifications.dispatch.issue.BB.>"}},

		{"notifications.dispatch.project.>", []string{"private.*.notifications.dispatch.project.>"}},
		{"notifications.dispatch.project.BB.>", []string{"private.BB.notifications.dispatch.project.BB.>"}},
		{"notifications.dispatch.project.*.>", []string{"private.*.notifications.dispatch.project.*.>"}},
		{"notifications.dispatch.project.BB.project.updated", []string{"private.BB.notifications.dispatch.project.BB.project.updated"}},
		{"notifications.dispatch.project.*.project.updated", []string{"private.*.notifications.dispatch.project.*.project.updated"}},
		{"notifications.dispatch.project.BB", nil},
		{"notifications.dispatch.project.bb.>", nil},
		{"notifications.dispatch.project.BB.>.updated", nil},

		{"notifications.dispatch.document.>", []string{"private.*.notifications.dispatch.document.>"}},
		{"notifications.dispatch.document.BB.>", []string{"private.BB.notifications.dispatch.document.BB.>"}},
		{"notifications.dispatch.document.BB.design-md.>", []string{"private.BB.notifications.dispatch.document.BB.design-md.>"}},
		{"notifications.dispatch.document.*.*.artifact.version", []string{"private.*.notifications.dispatch.document.*.*.artifact.version"}},
		{"notifications.dispatch.document.BB.design-md", nil},

		{"notifications.dispatch.record.BB.BB-1.>", []string{"private.BB.notifications.dispatch.record.BB.BB-1.>"}},
		{"notifications.dispatch.record.BB.*.step.recorded", []string{"private.BB.notifications.dispatch.record.BB.*.step.recorded"}},
		{"notifications.dispatch.record.BB.BB-1.recorded", nil},

		{"private.BB.notifications.dispatch.project.BB.>", nil},
		{"notifications.agent.ses_a", nil},
	} {
		if got := PrivateDispatchFilters(row.topic); !slices.Equal(got, row.want) {
			t.Errorf("PrivateDispatchFilters(%q) = %q, want %q", row.topic, got, row.want)
		}
	}
}
