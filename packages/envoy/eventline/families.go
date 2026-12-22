package eventline

import (
	"slices"
	"strings"
)

// subjectFamilyRows is the table of subject families, beside the subjects the notification stream
// stores: its notification subjects and the listener's own lanes. Each row is a family's name,
// which a line writes as its subject_family, and the prefix every subject of the family begins
// with: its stream subject without the trailing `>`. A subject belongs to the row whose prefix it
// extends by at least one token, and no two rows' prefixes overlap. The exceptions row covers both
// of the stream's failed-delivery subjects, an agent subject's and a team topic's. A subject under
// no row is otherFamily: one the deployed stream stores beyond this build's list, or a newer
// build's subject during a roll. The CI lane notifications.ci. is on a stream of its own, so it is
// no row either.
//
// The prefixes are literals, since this package imports no package of its module; internal/bus's
// TestEveryStoredSubjectPatternHasAFamily holds them to the subjects the stream stores and each to
// the constant that owns it.
var subjectFamilyRows = []struct{ family, prefix string }{
	{"agent", "notifications.agent."},
	{"dispatch", "notifications.dispatch."},
	{"github", "notifications.github."},
	{"slack", "notifications.slack."},
	{"legion", "notifications.legion."},
	{"ghostwispr", "notifications.ghostwispr."},
	{"whatsapp", "notifications.whatsapp."},
	{"team", "notifications.team."},
	{"envoy_exceptions", "notifications.envoy.exceptions."},
	{"envoy_kept", "notifications.envoy.kept."},
	{"envoy_resume", "notifications.envoy.resume."},
	{"envoy_takeover", "notifications.envoy.takeover."},
}

// otherFamily is the family of a subject under no row of subjectFamilyRows, and the last value of
// SubjectFamilies.
const otherFamily = "other"

// subjectFamilyValues is every family subjectFamilyRows names, in the table's order, and then
// otherFamily.
var subjectFamilyValues = func() []string {
	values := make([]string, 0, len(subjectFamilyRows)+1)
	for _, row := range subjectFamilyRows {
		values = append(values, row.family)
	}
	return append(values, otherFamily)
}()

// SubjectFamilies is every value SubjectFamily gives, in the table's order with other last, as a
// list of the caller's own.
func SubjectFamilies() []string {
	return slices.Clone(subjectFamilyValues)
}

// SubjectFamily is the family of subject, a subject the stream stores: the family of the row of
// subjectFamilyRows whose prefix subject extends by at least one token, and other for a subject
// under none. It takes a subject in its old form and in its project form alike, with no read of
// either: the project token of an agent subject, an issue's topic, a kept role lane or a
// failed-delivery report of one comes after the family's own tokens, so both forms extend the same
// row's prefix.
func SubjectFamily(subject string) string {
	for _, row := range subjectFamilyRows {
		if len(subject) > len(row.prefix) && strings.HasPrefix(subject, row.prefix) {
			return row.family
		}
	}
	return otherFamily
}
