package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Every subject the stream carries has a family of its own, in each of its forms: each subject the
// notification subjects name (StreamSubjects) and each of the listener's own lanes
// (ListenerOwnLanes), read from those lists, so a subject or a lane added to the stream without a
// row of the family table fails here, naming it. Each pattern is tried with tails that give its
// subjects their project form where its family has one (an agent subject, an issue's topic, a
// kept role lane, and the failed-delivery report of an agent subject), and every form
// contracts.TopicForms gives a subject must land on the subject's family. The row fails unless
// those four families were each tried in two forms.
func TestEveryStoredSubjectPatternHasAFamily(t *testing.T) {
	t.Parallel()
	tails := []string{
		"INFRA.ses_a",
		"issue.INFRA.INFRA-12.comment.created",
		"role.INFRA.legion-infra-infra-12-tester",
		"deploy-squad",
	}
	patterns := StreamSubjects()
	for _, lane := range ListenerOwnLanes() {
		patterns = append(patterns, lane+">")
	}
	twoForms := map[string]bool{}
	for _, pattern := range patterns {
		prefix, wildcard := strings.CutSuffix(pattern, ">")
		if !wildcard {
			t.Fatalf("the stream subject %q is no prefix followed by >", pattern)
		}
		for _, tail := range tails {
			subject := prefix + tail
			forms := contracts.TopicForms(subject)
			family := SubjectFamily(subject)
			if family == otherFamily {
				t.Errorf("SubjectFamily(%q), under the stream subject %s, = %q, want a family of its own", subject, pattern, family)
			}
			for _, form := range forms {
				if got := SubjectFamily(form); got != family {
					t.Errorf("SubjectFamily(%q) = %q, want %q, the family of its other form %q", form, got, family, subject)
				}
			}
			if len(forms) > 1 {
				twoForms[pattern] = true
			}
		}
	}
	for _, pattern := range []string{
		contracts.AgentTopicPrefix + ">",
		DispatchTopicPrefix + ">",
		KeptTopicPrefix + ">",
		ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	} {
		if !twoForms[pattern] {
			t.Errorf("no subject under %s was tried in two forms", pattern)
		}
	}
}

// A subject under no row of the family table is other: the CI lane notifications.ci., which is on
// a stream of its own; a role lane, which the stream never stores; a subject a newer build adds to
// the deployed stream; a family's own prefix with no token after it; and a subject outside the
// notifications namespace. other is the last value of the fixed list the census's series take,
// and every family SubjectFamily gives is on that list.
func TestASubjectOutsideTheTableIsOther(t *testing.T) {
	t.Parallel()
	families := SubjectFamilies()
	if len(families) == 0 || families[len(families)-1] != otherFamily {
		t.Fatalf("SubjectFamilies() = %q, want other last", families)
	}
	for _, subject := range []string{
		"notifications.ci.github.acme.widgets.pull.12",
		contracts.RoleTopicPrefix + "legion-infra-infra-12-tester",
		"notifications.newfamily.x",
		"notifications.envoy.newlane.x",
		"notifications.agent",
		contracts.AgentTopicPrefix,
		"_INBOX.census",
		"",
	} {
		if got := SubjectFamily(subject); got != otherFamily {
			t.Errorf("SubjectFamily(%q) = %q, want %q", subject, got, otherFamily)
		}
	}
	for _, subject := range []string{contracts.LegacyAgentSubject("ses_a"), "notifications.github.acme.widgets.push", KeptRoleSubject("role-x")} {
		if family := SubjectFamily(subject); !slices.Contains(families, family) {
			t.Errorf("SubjectFamily(%q) = %q, which SubjectFamilies() = %q does not list", subject, family, families)
		}
	}
}
