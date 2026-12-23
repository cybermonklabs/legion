package bus

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

// subjectsCapture matches a literal topic against stream subjects by NATS's wildcard rules: `*` is
// one token, a last `>` one or more.
func TestSubjectsCaptureMatchesByNATSWildcardRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		subjects []string
		topic    string
		want     bool
	}{
		{[]string{"notifications.github.>"}, "notifications.github.pr.1.checks", true},
		{[]string{"notifications.github.>"}, "notifications.github.pr", true},
		{[]string{"notifications.github.>"}, "notifications.github", false},
		{[]string{"notifications.github.>"}, "notifications.githubx.pr", false},
		{[]string{"notifications.*.checks"}, "notifications.github.checks", true},
		{[]string{"notifications.*.checks"}, "notifications.github.pr.checks", false},
		{[]string{"notifications.*.checks"}, "notifications.github", false},
		{[]string{"notifications.*"}, "notifications.team", true},
		{[]string{"notifications.*"}, "notifications.team.deploy", false},
		{[]string{"notifications.*.>"}, "notifications.team.deploy", true},
		{[]string{"notifications.*.>"}, "notifications.team", false},
		{[]string{"notifications.team.deploy"}, "notifications.team.deploy", true},
		{[]string{"notifications.team.deploy"}, "notifications.team.deployx", false},
		{[]string{">"}, "anything.at.all", true},
		{[]string{"notifications.agent.>", "notifications.github.>"}, "notifications.github.pr.1", true},
		{[]string{"notifications.agent.>", "notifications.github.>"}, "notifications.team.deploy", false},
		{nil, "notifications.github.pr.1", false},
	} {
		if got := subjectsCapture(tc.subjects, tc.topic); got != tc.want {
			t.Errorf("subjectsCapture(%q, %q) = %t, want %t", tc.subjects, tc.topic, got, tc.want)
		}
	}
}

// readStreamSubjects answers from the server, so a subject another build added to the stream after
// this binary started is in the list, though this binary does not compile it in. What it reads at
// the start is every subject the stream itself carries (streamCarriedSubjects), the listener's own
// lanes included (listenerOwnStreamLanes: the kept, resume and takeover lanes), which the consumer
// filters do not take (streamSubjects).
func TestReadStreamSubjectsReadsASubjectAddedAtRuntime(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const added = "notifications.twobuild.>"
	if subjects, err := readStreamSubjects(client.JS()); err != nil || !slices.Equal(subjects, streamCarriedSubjects) {
		t.Fatalf("readStreamSubjects at start = %q, %v; want %q", subjects, err, streamCarriedSubjects)
	}

	info, err := client.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	extended := info.Config
	extended.Subjects = append(slices.Clone(extended.Subjects), added)
	if _, err := client.JS().UpdateStream(&extended); err != nil {
		t.Fatalf("add %s to the stream: %v", added, err)
	}

	subjects, err := readStreamSubjects(client.JS())
	if err != nil {
		t.Fatalf("readStreamSubjects: %v", err)
	}
	if !slices.Contains(subjects, added) {
		t.Fatalf("readStreamSubjects = %q, missing %q", subjects, added)
	}
	if !subjectsCapture(subjects, "notifications.twobuild.box-a.1") {
		t.Fatalf("the read subjects %q do not capture a topic under %s", subjects, added)
	}
}

// The two envoy lanes, the broker's wake and the notice lane, are in the list every consumer
// filter over the notification subjects takes (StreamSubjects), the listener's durable's among
// them, and in nothing the stream carries: not in the stream's own subjects
// (StreamCarriedSubjects), which a listener's start captures with no read of the consumers, nor in
// a retention durable's filters, which come from them. So the stream stores nothing on either lane
// until an operator's held update captures it, and every consumer already names it then.
func TestTheEnvoyLanesAreFilteredAndNotCarried(t *testing.T) {
	t.Parallel()
	lanes := []string{"notifications.envoy.brokerwake.>", "notifications.envoy.notice.>"}
	for _, lane := range lanes {
		if !slices.Contains(StreamSubjects(), lane) {
			t.Errorf("StreamSubjects() = %q, want %s among them: every consumer filter names the lane before the stream captures it", StreamSubjects(), lane)
		}
		if slices.Contains(StreamCarriedSubjects(), lane) {
			t.Errorf("StreamCarriedSubjects() = %q, want no %s among them: a listener's start would capture it with no read of the consumers", StreamCarriedSubjects(), lane)
		}
		if filters := RetentionDurableConfig().FilterSubjects; slices.ContainsFunc(filters, func(filter string) bool { return SubjectsOverlap(filter, lane) }) {
			t.Errorf("the retention durable's filters %q reach %s, which the stream does not carry", filters, lane)
		}
	}
}
