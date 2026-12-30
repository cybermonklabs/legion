package record

import (
	"testing"
	"time"
)

func TestAZeroIdentityNamesOnlyAnUnboundCheck(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	unbound := ProductionCheck{Issue: "ACME-1", OpenedAt: opened}
	bound := ProductionCheck{Issue: "ACME-1", OpenedAt: opened, Generation: 3}
	for _, tc := range []struct {
		name     string
		check    ProductionCheck
		openedAt time.Time
		want     bool
	}{
		{"no identity, a check of generation 0", unbound, time.Time{}, true},
		{"no identity, a check of generation 3", bound, time.Time{}, false},
		{"its own identity, a check of generation 3", bound, opened, true},
		{"another identity, a check of generation 3", bound, opened.Add(time.Second), false},
		{"another identity, a check of generation 0", unbound, opened.Add(time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.check.NamedBy(tc.openedAt); got != tc.want {
				t.Errorf("NamedBy(%s) = %t, want %t", tc.openedAt, got, tc.want)
			}
		})
	}
}

func TestACheckRunSaysNothingOnlyWhenGitHubSkippedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  AttemptRun
		want bool
	}{
		{"skipped group and word", AttemptRun{Conclusion: RunSkipped, GitHubConclusion: "skipped"}, true},
		{"skipped word without the group", AttemptRun{GitHubConclusion: "skipped"}, true},
		{"skipped word after stamping", AttemptRun{Conclusion: RunSucceeded, GitHubConclusion: "skipped"}, true},
		{"neutral in the skipped group", AttemptRun{Conclusion: RunSkipped, GitHubConclusion: "neutral"}, false},
		{"neutral without the group", AttemptRun{GitHubConclusion: "neutral"}, false},
		{"a failed list overrides the word", AttemptRun{Conclusion: RunFailed, GitHubConclusion: "skipped"}, false},
		{"a cancelled list overrides the word", AttemptRun{Conclusion: RunCancelled, GitHubConclusion: "skipped"}, false},
		{"a skipped group without a word", AttemptRun{Conclusion: RunSkipped}, false},
		{"a pass", AttemptRun{Conclusion: RunSucceeded, GitHubConclusion: "success"}, false},
		{"an unknown word", AttemptRun{GitHubConclusion: "concluded_somehow"}, false},
		{"a legacy run", AttemptRun{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.run.RanNothing(); got != tc.want {
				t.Fatalf("run %+v RanNothing = %t, want %t", tc.run, got, tc.want)
			}
		})
	}
}
