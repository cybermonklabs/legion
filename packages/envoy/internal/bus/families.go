package bus

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// subjectFamilyRows is the stream census's table of subject families (docs/architecture.md,
// "Subject families"), beside the subjects the stream carries: the notification subjects
// (streamSubjects) and the listener's own lanes (listenerOwnStreamLanes). Each row is a family's
// name, which the census's series carry in their family label, and the prefix every subject of
// the family begins with: its stream subject without the trailing `>`. A subject belongs to the
// row whose prefix it extends by at least one token, as StreamCaptures reads a stream subject,
// and no two rows' prefixes overlap. The exceptions row covers both of the stream's
// failed-delivery subjects, an agent subject's and a team topic's. A subject under no row is
// otherFamily: one the deployed stream carries beyond this build's list, or a newer build's
// subject during a roll. The CI lane notifications.ci. is on a stream of its own, which the census
// does not read, so it is no row here either.
var subjectFamilyRows = []struct{ family, prefix string }{
	{"agent", contracts.AgentTopicPrefix},
	{"dispatch", DispatchTopicPrefix},
	{"github", contracts.GithubTopicPrefix},
	{"slack", "notifications.slack."},
	{"legion", contracts.LegionNoticeTopicPrefix},
	{"ghostwispr", contracts.GhostWisprTopicPrefix},
	{"whatsapp", "notifications.whatsapp."},
	{"team", "notifications.team."},
	{"envoy_exceptions", ExceptionTopicPrefix},
	{"envoy_kept", KeptTopicPrefix},
	{"envoy_resume", SessionResumeSubjectPrefix},
	{"envoy_takeover", TakeoverSubjectPrefix},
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

// SubjectFamilies returns the fixed list of every value SubjectFamily gives, other last: the label
// list of the census's series by family, so each of them writes every family's series and no
// other.
func SubjectFamilies() []string {
	return slices.Clone(subjectFamilyValues)
}

// SubjectFamily is the family of subject, a subject the stream stores: the family of the row of
// subjectFamilyRows whose prefix subject extends by at least one token, and other for a subject
// under none. It takes a subject in its old form and in its project form (contracts.TopicForms)
// alike, with no read of either: the project token of an agent subject, an issue's topic, a kept
// role lane or a failed-delivery report of one comes after the family's own tokens, so both forms
// extend the same row's prefix.
func SubjectFamily(subject string) string {
	for _, row := range subjectFamilyRows {
		if len(subject) > len(row.prefix) && strings.HasPrefix(subject, row.prefix) {
			return row.family
		}
	}
	return otherFamily
}
