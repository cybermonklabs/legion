package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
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

func TestSubjectsOverlapReadsEveryTokenOfALongSubject(t *testing.T) {
	t.Parallel()
	for _, tokens := range []int{1, 2, stackTokens, stackTokens + 1, 3 * stackTokens} {
		start := strings.Repeat("a.", tokens-1)
		literal := start + "a"
		for _, tc := range []struct {
			other string
			want  bool
		}{
			{literal, true},
			{start + "*", true},
			{start + ">", true},
			{start + "b", false},
			{literal + ".a", false},
			{literal + ".*", false},
			{literal + ".>", false},
		} {
			for _, pair := range [][2]string{{literal, tc.other}, {tc.other, literal}} {
				if got := SubjectsOverlap(pair[0], pair[1]); got != tc.want {
					t.Errorf("SubjectsOverlap(%q, %q) = %t, want %t", pair[0], pair[1], got, tc.want)
				}
				want := ""
				if tc.want {
					want = literal
				}
				if meet, ok := SubjectsMeet(pair[0], pair[1]); ok != tc.want || meet != want {
					t.Errorf("SubjectsMeet(%q, %q) = %q, %t, want %q, %t", pair[0], pair[1], meet, ok, want, tc.want)
				}
			}
		}
	}
}

func TestAppendTokensSplitsAsStringsSplitDoes(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{"", ".", "a", "a.", ".a", "a..b", "a.*.>", strings.Repeat(".", 3*stackTokens)} {
		var tokens [stackTokens]string
		if got, want := appendTokens(tokens[:0], subject), strings.Split(subject, "."); !slices.Equal(got, want) {
			t.Errorf("appendTokens(%q) = %q, want %q", subject, got, want)
		}
	}
}

//nolint:paralleltest // testing.AllocsPerRun counts every allocation of the process.
func TestSubjectsOverlapAllocatesNothing(t *testing.T) {
	a := strings.Repeat("a.", stackTokens-1) + "a"
	b := strings.Repeat("*.", stackTokens-1) + "a"
	if allocations := testing.AllocsPerRun(1000, func() { SubjectsOverlap(a, b) }); allocations != 0 {
		t.Errorf("SubjectsOverlap of two subjects of %d tokens allocates %v times, want none", stackTokens, allocations)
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
