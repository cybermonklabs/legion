package eventline_test

import (
	"testing"

	"github.com/sjawhar/envoy/eventline"
)

// Each row of the family table takes the subjects under its prefix, in the old form and the
// project form of the families that have both, and a private project's under its public form's row.
// internal/bus's TestEveryStoredSubjectPatternHasAFamily
// holds each prefix to the constant of the package that owns it.
func TestEachRowOfTheFamilyTableTakesItsSubjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ subject, family string }{
		{"notifications.agent.ses_a", "agent"},
		{"notifications.agent.INFRA.ses_a", "agent"},
		{"notifications.dispatch.issue.INFRA-12.comment.created", "dispatch"},
		{"notifications.dispatch.issue.INFRA.INFRA-12.comment.created", "dispatch"},
		{"notifications.github.acme.widgets.push", "github"},
		{"notifications.slack.T1.C1.message", "slack"},
		{"notifications.legion.INFRA.state", "legion"},
		{"notifications.ghostwispr.ses_a.note", "ghostwispr"},
		{"notifications.whatsapp.15550000000.chat.message", "whatsapp"},
		{"notifications.team.deploy-squad", "team"},
		{"notifications.envoy.exceptions.notifications.agent.ses_a", "envoy_exceptions"},
		{"notifications.envoy.exceptions.notifications.agent.INFRA.ses_a", "envoy_exceptions"},
		{"notifications.envoy.exceptions.notifications.team.deploy-squad", "envoy_exceptions"},
		{"notifications.envoy.kept.role.legion-infra-tester", "envoy_kept"},
		{"notifications.envoy.kept.role.INFRA.legion-infra-tester", "envoy_kept"},
		{"notifications.envoy.resume.ses_a", "envoy_resume"},
		{"notifications.envoy.takeover.legion-infra-tester.ses_a.1", "envoy_takeover"},
		{"notifications.envoy.holder.legion-infra-tester", "envoy_holder"},
		{"notifications.envoy.holder.INFRA.lead-reviewer", "envoy_holder"},
		{"private.INFRA.notifications.dispatch.issue.INFRA-12.comment.created", "dispatch"},
		{"private.INFRA.notifications.agent.INFRA.ses_a", "agent"},
	} {
		if got := eventline.SubjectFamily(row.subject); got != row.family {
			t.Errorf("SubjectFamily(%q) = %q, want %q", row.subject, got, row.family)
		}
	}
}

// A subject under no row of the family table is other: the CI lane, which is on a stream of its
// own; a role lane, which the stream never stores; a subject a newer build adds to the deployed
// stream; a family's own prefix with no token after it; a private prefix with no subject of a
// family after its project; and a subject outside the notifications namespace.
func TestASubjectOutsideTheTableIsOther(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{
		"notifications.ci.github.acme.widgets.pull.12",
		"notifications.role.legion-infra-tester",
		"notifications.newfamily.x",
		"notifications.envoy.newlane.x",
		"notifications.agent",
		"notifications.agent.",
		"private.",
		"private.INFRA",
		"private.INFRA.",
		"private.INFRA.notifications.newfamily.x",
		"private.notifications.agent.ses_a",
		"_INBOX.census",
		"",
	} {
		if got := eventline.SubjectFamily(subject); got != "other" {
			t.Errorf("SubjectFamily(%q) = %q, want other", subject, got)
		}
	}
}
