package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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

//nolint:paralleltest // testing.AllocsPerRun counts every allocation of the process, and panics in a parallel test.
func TestStreamCapturesReadsATopicLiterallyAndAllocatesNothing(t *testing.T) {
	for _, tc := range []struct {
		topic string
		want  bool
	}{
		{"private.PUB.notifications.legion.wake", true},
		{"private.*.notifications.legion.wake", true},
		{"private..notifications.legion.wake", false},
		{"private.notifications.legion.wake", false},
		{"private.PUB.PUB.notifications.legion.wake", false},
		{"private.PUB.notifications.legion.wake.more", false},
		{"private.PUB.notifications.legion.wakes", false},
		{"private.PUB.notifications.legion.pub.wake", false},
		{"private.PUB.notifications.dispatch.issue.PUB.PUB-1.issue.updated", false},
		{"private.>", false},
		{"notifications.legion.wake", true},
		{"notifications.github.pr.1.checks", true},
		{"notifications.github.>", true},
		{"notifications.github.", false},
		{"notifications.github", false},
		{"notifications.githubx.pr", false},
		{"notifications.role.reviewer", false},
	} {
		if got := StreamCaptures(tc.topic); got != tc.want {
			t.Errorf("StreamCaptures(%q) = %t, want %t", tc.topic, got, tc.want)
		}
		if allocations := testing.AllocsPerRun(100, func() { StreamCaptures(tc.topic) }); allocations != 0 {
			t.Errorf("StreamCaptures(%q) makes %v allocations, want none: a publish can ask it", tc.topic, allocations)
		}
	}
}

func TestStreamCapturesAgreesWithTheNATSRulesOnEachStoredSubject(t *testing.T) {
	t.Parallel()
	for _, subject := range streamCarriedSubjects {
		taken := strings.NewReplacer("*", "x", ">", "y").Replace(subject)
		if !StreamCaptures(taken) {
			t.Errorf("StreamCaptures(%q) = false, and the stream carries %s", taken, subject)
		}
		for _, topic := range []string{taken + ".more", taken[:strings.LastIndex(taken, ".")]} {
			if got, want := StreamCaptures(topic), subjectsCapture(streamCarriedSubjects, topic); got != want {
				t.Errorf("StreamCaptures(%q) = %t beside %s, want %t", topic, got, subject, want)
			}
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
			if tokens, whole := TokensOverlap(strings.Split(a, "."), strings.Split(b, ".")), subjectsOverlap(a, b); tokens != whole {
				t.Fatalf("%q and %q: TokensOverlap = %t, subjectsOverlap = %t; want one answer", a, b, tokens, whole)
			}
		}
	}
}

func TestNoSubjectOfTheListenersDurableOrStreamReachesAList(t *testing.T) {
	t.Parallel()
	for _, subject := range slices.Concat(StreamSubjects(), StreamCarriedSubjects()) {
		if subjectsOverlap(subject, native.SessionListPrefix+">") {
			t.Errorf("%s reaches the lists under %s, which only the read service and fan-out read", subject, native.SessionListPrefix)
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
			t.Errorf("StreamSubjects() = %q, want %s among them before the stream captures it", StreamSubjects(), lane)
		}
		if slices.Contains(StreamCarriedSubjects(), lane) {
			t.Errorf("StreamCarriedSubjects() = %q, want no %s among them: a listener's start would capture it with no read of the consumers", StreamCarriedSubjects(), lane)
		}
		if filters := RetentionDurableConfig().FilterSubjects; slices.ContainsFunc(filters, func(filter string) bool { return SubjectsOverlap(filter, lane) }) {
			t.Errorf("the retention durable's filters %q reach %s, which the stream does not carry", filters, lane)
		}
	}
}
