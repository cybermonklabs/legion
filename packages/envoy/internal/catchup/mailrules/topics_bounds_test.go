package mailrules

import (
	"strings"
	"testing"
)

func TestTopicSubjectLimitCountsBytes(t *testing.T) {
	for _, tc := range []struct {
		name, topic, reason string
	}{
		{"ascii at 4032", "notifications." + strings.Repeat("x", 4018), ""},
		{"ascii at 4033", "notifications." + strings.Repeat("x", 4019), "not_a_topic"},
		{"utf8 at 4032", "notifications." + strings.Repeat("\u00e9", 2009), ""},
		{"utf8 at 4033", "notifications." + strings.Repeat("\u00e9", 2009) + "x", "not_a_topic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := JudgeTopic(tc.topic, TopicFacts{Allowed: []string{">"}, Member: "full", ProjectAccess: "open"})
			if got.Reason != tc.reason || got.Later || got.Omit {
				t.Fatalf("topic of %d bytes: %+v", len(tc.topic), got)
			}
		})
	}
}
