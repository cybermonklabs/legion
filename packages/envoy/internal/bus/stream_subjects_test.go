package bus

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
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

// Over generated stream subjects and topics, subjectsCapture retains a publish exactly where the
// reference matcher (listenerwire.Match) matches one of the subjects: with no subject, empty
// tokens, and a `>` that is not last, which the deployed stream of a newer build may hold.
func TestSubjectsCaptureAgreesWithTheReferenceMatcher(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(594, 11))
	tokens := func(alphabet ...string) string {
		drawn := make([]string, 1+rng.IntN(5))
		for i := range drawn {
			drawn[i] = alphabet[rng.IntN(len(alphabet))]
		}
		return strings.Join(drawn, ".")
	}
	for range 5000 {
		subjects := make([]string, rng.IntN(4))
		for i := range subjects {
			subjects[i] = tokens("a", "b", "c", "", "*", ">")
		}
		topic := tokens("a", "b", "c", "")
		want := slices.ContainsFunc(subjects, func(subject string) bool { return listenerwire.Match(subject, topic) })
		if got := subjectsCapture(subjects, topic); got != want {
			t.Fatalf("subjectsCapture(%q, %q) = %t, listenerwire.Match says %t", subjects, topic, got, want)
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
