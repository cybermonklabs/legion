package mailrules_test

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	rules "github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
)

func TestTopicGrantContainmentMatchesBusSubjects(t *testing.T) {
	patterns := []string{">", "notifications.>", "notifications.*", "notifications.sample", "notifications.sample.>", "notifications.sample.*", "notifications.*.>", "notifications.*.item", "notifications.sample.item.>"}
	for _, topic := range patterns[1:] {
		for _, grant := range patterns {
			got := rules.JudgeTopic(topic, rules.TopicFacts{Allowed: []string{grant}, Member: "full", ProjectAccess: "open"})
			want := "no_right"
			if bus.SubjectContains(grant, topic) {
				want = ""
			}
			if got.Reason != want || got.Later || got.Omit {
				t.Fatalf("grant %q topic %q: %+v; want reason %q", grant, topic, got, want)
			}
		}
	}
}

func TestTopicLeavesOutMatchesBusSubjectOverlap(t *testing.T) {
	topics := []string{"notifications.>", "notifications.*", "notifications.*.>", "notifications.github.>", "notifications.github.owner.repo.>", "notifications.*.*.*.ci.>", "notifications.*.*", "notifications.dispatch.*.>", "notifications.sample.>", "notifications.github"}
	draw := rand.New(rand.NewPCG(8632, 4032))
	tokens := []string{"*", "github", "dispatch", "agent", "role", "envoy", "owner", "repo", "ci", "sample"}
	for range 256 {
		parts := []string{"notifications"}
		for range 1 + draw.IntN(5) {
			parts = append(parts, tokens[draw.IntN(len(tokens))])
		}
		if draw.IntN(2) == 0 {
			parts = append(parts, ">")
		}
		topics = append(topics, strings.Join(parts, "."))
	}
	for _, topic := range topics {
		got := rules.JudgeTopic(topic, rules.TopicFacts{Allowed: []string{">"}, Member: "full", ProjectAccess: "open"})
		if got.Reason != "" || got.Omit {
			continue
		}
		ci := bus.SubjectsOverlap(topic, "notifications.github.*.*.ci.>")
		direct := bus.SubjectsOverlap(topic, "notifications.agent.*") || bus.SubjectsOverlap(topic, "notifications.role.>") || bus.SubjectsOverlap(topic, "notifications.envoy.>") || bus.SubjectsOverlap(topic, "notifications.dispatch.agent.>")
		if slices.Contains(got.LeavesOut, "ci_events") != ci || slices.Contains(got.LeavesOut, "direct_mail") != direct {
			t.Fatalf("topic %q leaves out %v; bus overlap says CI %t, direct %t", topic, got.LeavesOut, ci, direct)
		}
	}
}
