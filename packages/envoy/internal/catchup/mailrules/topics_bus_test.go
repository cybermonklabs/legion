package mailrules_test

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	rules "github.com/sjawhar/envoy/internal/catchup/mailrules"
)

const rateLane = "notifications.envoy.github_rate.>"

var closedLanes = []string{"notifications.role.>", "notifications.legion.>", "notifications.envoy.>", "notifications.dispatch.agent.>", "notifications.github._._.merge_state.>"}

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

func drawnTopics() []string {
	topics := []string{"notifications.>", "notifications.*", "notifications.*.>", "notifications.github.>", "notifications.github.owner.repo.>", "notifications.*.*.*.ci.>", "notifications.*.*", "notifications.dispatch.*.>", "notifications.sample.>", "notifications.github", rateLane}
	draw := rand.New(rand.NewPCG(8632, 4032))
	starts := []string{"notifications", "notifications", "notifications", "notifications.envoy", "notifications.envoy.github_rate", "notifications.github._._", "notifications.github._._.merge_state"}
	tokens := []string{"*", "github", "dispatch", "agent", "role", "legion", "envoy", "github_rate", "merge_state", "owner", "repo", "ci", "sample"}
	for range 1024 {
		parts := []string{starts[draw.IntN(len(starts))]}
		for range 1 + draw.IntN(5) {
			parts = append(parts, tokens[draw.IntN(len(tokens))])
		}
		if draw.IntN(2) == 0 {
			parts = append(parts, ">")
		}
		topics = append(topics, strings.Join(parts, "."))
	}
	return topics
}

func TestClosedLaneMatchesBusSubjects(t *testing.T) {
	for _, topic := range drawnTopics() {
		want := !bus.SubjectContains(rateLane, topic) && slices.ContainsFunc(closedLanes, func(lane string) bool { return bus.SubjectContains(lane, topic) })
		if got := rules.ClosedLane(topic); got != want {
			t.Fatalf("topic %q is closed: %t; bus containment says %t", topic, got, want)
		}
	}
}

func TestTopicLeavesOutMatchesBusSubjectOverlap(t *testing.T) {
	for _, topic := range drawnTopics() {
		got := rules.JudgeTopic(topic, rules.TopicFacts{Allowed: []string{">"}, Member: "full", ProjectAccess: "open"})
		if got.Reason != "" || got.Omit {
			continue
		}
		const events = "notifications.github.*.*.ci.>"
		ci := bus.SubjectsOverlap(topic, events) && !bus.SubjectContains(events, topic)
		direct := !bus.SubjectContains(rateLane, topic) && (bus.SubjectsOverlap(topic, "notifications.agent.*") || slices.ContainsFunc(closedLanes, func(lane string) bool { return bus.SubjectsOverlap(topic, lane) }))
		if slices.Contains(got.LeavesOut, "ci_events") != ci || slices.Contains(got.LeavesOut, "direct_mail") != direct {
			t.Fatalf("topic %q leaves out %v; bus overlap says CI %t, direct %t", topic, got.LeavesOut, ci, direct)
		}
	}
}
