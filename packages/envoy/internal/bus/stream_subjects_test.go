package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestStreamCapturesOnlyThePrivateRecordFamily(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		topic string
		want  bool
	}{
		{"private.B.notifications.dispatch.record.B.B-1.plan.recorded", true},
		{"private.B.notifications.dispatch.record.B.B-1.step.recorded", true},
		{"private.A.notifications.dispatch.record.A.A-1.plan.recorded", true},
		{"notifications.dispatch.record.A.A-1.plan.recorded", true},
		{"private.B.notifications.dispatch.issue.B.B-1.created", false},
		{"private.B.notifications.legion.B.state", false},
		{"private.B.extra.notifications.dispatch.record.B.B-1.plan.recorded", false},
		{"private.B.notifications.dispatch.records.B.B-1.plan.recorded", false},
		{"private.B.notifications.dispatch.record", false},
	} {
		if got := StreamCaptures(row.topic); got != row.want {
			t.Errorf("StreamCaptures(%q) = %t, want %t", row.topic, got, row.want)
		}
	}
}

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

func TestTokensOverlapAnswersAsSubjectsOverlap(t *testing.T) {
	t.Parallel()
	var subjects []string
	var grow func(prefix string, tokens int)
	grow = func(prefix string, tokens int) {
		for _, token := range []string{"", "a", "ab", "*", ">"} {
			subjects = append(subjects, prefix+token)
			if tokens > 1 {
				grow(prefix+token+".", tokens-1)
			}
		}
	}
	grow("", 3)
	for _, a := range subjects {
		for _, b := range subjects {
			if tokens, whole := tokensOverlap(strings.Split(a, "."), strings.Split(b, ".")), subjectsOverlap(a, b); tokens != whole {
				t.Fatalf("%q and %q: tokensOverlap = %t, subjectsOverlap = %t; want one answer", a, b, tokens, whole)
			}
		}
	}
}

func TestNoSubjectOfTheListenersDurableOrStreamReachesAList(t *testing.T) {
	t.Parallel()
	for _, subject := range slices.Concat(StreamSubjects(), StreamCarriedSubjects()) {
		if subjectsOverlap(subject, ListTopicPrefix+">") {
			t.Errorf("%s reaches the lists under %s, which only the read service and fan-out read", subject, ListTopicPrefix)
		}
	}
}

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
