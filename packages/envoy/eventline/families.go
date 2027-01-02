package eventline

import "strings"

var subjectFamilyRows = []struct{ family, prefix string }{
	{"agent", "notifications.agent."},
	{"dispatch", "notifications.dispatch."},
	{"github", "notifications.github."},
	{"slack", "notifications.slack."},
	{"legion", "notifications.legion."},
	{"ghostwispr", "notifications.ghostwispr."},
	{"whatsapp", "notifications.whatsapp."},
	{"team", "notifications.team."},
	{"envoy_brokerwake", "notifications.envoy.brokerwake."},
	{"envoy_exceptions", "notifications.envoy.exceptions."},
	{"envoy_kept", "notifications.envoy.kept."},
	{"envoy_notice", "notifications.envoy.notice."},
	{"envoy_resume", "notifications.envoy.resume."},
	{"envoy_takeover", "notifications.envoy.takeover."},
	{"envoy_direct_send", "envoy.private.direct_send."},
	{"envoy_holder", "notifications.envoy.holder."},
	{"envoy_github_rate", "notifications.envoy.github_rate."},
}

// OtherFamily is the family of a subject under no row of subjectFamilyRows.
const OtherFamily = "other"

// SubjectFamily is the family of subject, a subject the stream stores: the family of the row of
// subjectFamilyRows whose prefix subject extends by at least one token, and other for a subject
// under none. It takes a subject in its old form and in its project form alike, with no read of
// either: the project token of an agent subject, an issue's topic, a kept role lane or a
// failed-delivery report of one comes after the family's own tokens, so both forms extend the same
// row's prefix. A private project's subject, private.<KEY>. before the public form, has the family
// of the public form.
func SubjectFamily(subject string) string {
	if private, ok := strings.CutPrefix(subject, "private."); ok {
		_, subject, _ = strings.Cut(private, ".")
	}
	for _, row := range subjectFamilyRows {
		if len(subject) > len(row.prefix) && strings.HasPrefix(subject, row.prefix) {
			return row.family
		}
	}
	return OtherFamily
}
