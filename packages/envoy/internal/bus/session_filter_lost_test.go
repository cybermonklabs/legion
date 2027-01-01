package bus

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A consumer that a restart or a registration finds without a topic of the stored row has lost the
// topic only if a list of this build would follow it and the consumer has gone past a message.
func TestLostTopics(t *testing.T) {
	t.Parallel()
	const followed, lost, wildcard = "notifications.team.followed", "notifications.team.lost", "notifications.team.>"
	forms := func(topics ...string) []string { return SessionConsumerFilters(nil, topics) }
	const subagent = contracts.AgentTopicPrefix + "INFRA." + contracts.TaskSubagentPrefix + "YQ~worker"
	for _, row := range []struct {
		name          string
		found         []string
		held, follows []string
		fresh         bool
		want          []string
	}{
		{name: "the consumer follows every held topic", found: forms(followed, lost), held: []string{followed, lost}, follows: []string{followed, lost}},
		{name: "a held topic is not on the consumer", found: forms(followed), held: []string{followed, lost}, follows: []string{followed, lost}, want: []string{lost}},
		{name: "no pull has reached the consumer", found: forms(followed), held: []string{followed, lost}, follows: []string{followed, lost}, fresh: true},
		{name: "the call follows a further topic", found: forms(followed), held: []string{followed}, follows: []string{followed, lost}},
		{name: "a wildcard on the consumer covers the topic", found: forms(wildcard), held: []string{lost}, follows: []string{lost}},
		{name: "a wildcard that the call follows puts the topic back", found: forms(followed), held: []string{lost}, follows: []string{wildcard}, want: []string{lost}},
		{name: "the consumer follows one spelling alone, as an earlier build's does", found: []string{followed}, held: []string{followed}, follows: []string{followed}},
		{name: "the call no longer follows the topic", found: forms(followed), held: []string{followed, lost}, follows: []string{followed}},
		{name: "no filter of this build follows the topic", found: forms(followed), held: []string{followed, subagent}, follows: []string{followed, subagent}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			step := SessionConsumerStep{Kind: ConsumerFound, Filters: row.found, Passed: !row.fresh}
			if got := step.LostTopics(row.held, row.follows); !slices.Equal(got, row.want) {
				t.Errorf("the topics that %v lost of %v = %v, want %v", row.found, row.held, got, row.want)
			}
		})
	}
}
