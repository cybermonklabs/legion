package bus_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Every subject the stream carries has a family of eventline's table of its own, in each of its
// forms: each pattern the stream stores (StreamCarriedSubjects), the notification subjects, the
// listener's own lanes and a reader's own lanes among them, read from that list, so a subject or a
// lane added to the stream without a row of the table fails here, naming it. Each pattern that ends
// in > is tried with tails that give its subjects their project form where its family has one (an
// agent subject, an issue's topic, a kept role lane, and the failed-delivery report of an agent
// subject), and any other pattern as it is, and every form contracts.TopicForms gives a subject must
// land on the subject's family. The test fails unless those four families were each tried in two
// forms.
//
// internal/bus imports eventline, so eventline cannot take a prefix from it, and its table writes
// each one as a literal; each one that a constant here names is that constant: a subject one token
// past the constant is the family's, and the constant alone, with no token after it, is not. The
// prefixes of slack, whatsapp and team have no constant, and the stream's own subjects above name
// them.
func TestEveryStoredSubjectPatternHasAFamily(t *testing.T) {
	t.Parallel()
	tails := []string{
		"INFRA.ses_a",
		"issue.INFRA.INFRA-12.comment.created",
		"role.INFRA.legion-infra-infra-12-tester",
		"deploy-squad",
	}
	patterns := bus.StreamCarriedSubjects()
	twoForms := map[string]bool{}
	for _, pattern := range patterns {
		prefix, wildcard := strings.CutSuffix(pattern, ">")
		tried := tails
		if !wildcard {
			tried = []string{""}
		}
		for _, tail := range tried {
			subject := prefix + tail
			forms := contracts.TopicForms(subject)
			family := eventline.SubjectFamily(subject)
			if family == eventline.OtherFamily {
				t.Errorf("SubjectFamily(%q), under the stream subject %s, = %q, want a family of its own", subject, pattern, family)
			}
			for _, form := range forms {
				if got := eventline.SubjectFamily(form); got != family {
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
		bus.DispatchTopicPrefix + ">",
		bus.KeptTopicPrefix + ">",
		bus.ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	} {
		if !twoForms[pattern] {
			t.Errorf("no subject under %s was tried in two forms", pattern)
		}
	}

	for _, row := range []struct{ family, constant string }{
		{"agent", contracts.AgentTopicPrefix},
		{"dispatch", bus.DispatchTopicPrefix},
		{"github", contracts.GithubTopicPrefix},
		{"legion", contracts.LegionNoticeTopicPrefix},
		{"ghostwispr", contracts.GhostWisprTopicPrefix},
		{"envoy_brokerwake", native.BrokerWakePrefix},
		{"envoy_exceptions", bus.ExceptionTopicPrefix},
		{"envoy_kept", bus.KeptTopicPrefix},
		{"envoy_notice", native.NoticePrefix},
		{"envoy_resume", bus.SessionResumeSubjectPrefix},
		{"envoy_takeover", bus.TakeoverSubjectPrefix},
		{"envoy_direct_send", bus.DirectSendReceiptPrefix},
		{"envoy_github_rate", contracts.GithubRateTopicPrefix},
	} {
		if got := eventline.SubjectFamily(row.constant + "x"); got != row.family {
			t.Errorf("SubjectFamily(%q) = %q, want %q: the table's %s prefix is not %q", row.constant+"x", got, row.family, row.family, row.constant)
		}
		if got := eventline.SubjectFamily(row.constant); got == row.family {
			t.Errorf("SubjectFamily(%q) = %q: the table's %s prefix is shorter than %q", row.constant, got, row.family, row.constant)
		}
	}
}
