package bus

import (
	"slices"
	"strings"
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

// The private wake capture is narrow, and is not a filter for ordinary session consumers.
// Token agreement is the decoder's job; capture is determined by the subject shape alone.
func TestPrivateLegionWakesAreCapturedWithoutSessionFilters(t *testing.T) {
	t.Parallel()
	const pattern = "private.*.notifications.legion.*.wake"
	count := 0
	for _, subject := range StreamCarriedSubjects() {
		if strings.HasPrefix(subject, "private.") {
			count++
			if subject != pattern {
				t.Errorf("the stream carries private pattern %q, want only %q", subject, pattern)
			}
		}
	}
	if count != 1 {
		t.Errorf("the stream carries %d private patterns, want exactly one", count)
	}
	for _, topic := range []string{
		"private.INFRA.notifications.legion.infra.wake",
		"private.Acme-2.notifications.legion.acme2.wake",
		"private.INFRA.notifications.legion.other.wake",
	} {
		if !StreamCaptures(topic) || !subjectsCapture(StreamCarriedSubjects(), topic) {
			t.Errorf("the stream does not capture private wake %q", topic)
		}
		if subjectsCapture(StreamSubjects(), topic) || CanFilterOn(topic) {
			t.Errorf("an ordinary session consumer filter takes private wake %q", topic)
		}
		if !ReachesPrivateStreamSubject("ses_a", topic, []string{"legion-infra-controller"}) {
			t.Errorf("a controller may register private wake %q as a session interest", topic)
		}
	}
	for _, topic := range []string{
		"private.INFRA.notifications.legion.infra.state",
		"private.INFRA.notifications.legion.infra.controller",
		"private.INFRA.notifications.role.INFRA.reviewer",
		"private.INFRA.notifications.envoy.exceptions.notifications.role.INFRA.reviewer",
		"private.INFRA.notifications.agent.ses_a",
		"private.INFRA.notifications.legion.wake",
		"private.INFRA.notifications.legion.infra.wake.extra",
		"private.IN.FRA.notifications.legion.infra.wake",
		"private.INFRA.notifications.legion.in.fra.wake",
		"private.INFRA.notifications.legions.infra.wake",
		"notifications.role.INFRA.reviewer",
		"notifications.envoy.exceptions.notifications.role.INFRA.reviewer",
	} {
		if StreamCaptures(topic) || subjectsCapture(StreamCarriedSubjects(), topic) {
			t.Errorf("the stream captures unrelated lane %q", topic)
		}
	}
}

func TestStreamCaptureRejectsMalformedTokenShapes(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{
		"private..notifications.legion.infra.wake",
		"private.INFRA.notifications.legion..wake",
		"private.INFRA.notifications.legion.infra.wake.",
		"private.IN FRA.notifications.legion.infra.wake",
		"notifications.envoy.fanout.owner.",
		"notifications.github..checks",
	} {
		if StreamCaptures(topic) || subjectsCapture(StreamCarriedSubjects(), topic) {
			t.Errorf("the stream captures malformed subject %q", topic)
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
	uri := testnats.URL(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := Connect([]string{uri})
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
