package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A row or a fact that carries no check identity — one queued, or made, before the rows carried
// one — names only a check of generation 0, which a release before the generation opened and which
// binds none. So it changes nothing of a check bound to a generation, while a check of the release
// before still takes it as it took it. An identity names its own check and no other.
func TestAZeroIdentityNamesOnlyAnUnboundCheck(t *testing.T) {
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

// The record adapts GitHub's conclusion word to the role-facing meaning without changing the
// fence's conclusion: only the word skipped says the run did nothing. A neutral run, a legacy
// run with no word and a run the settlement's lists name failed or cancelled still decide.
func TestACheckRunSaysNothingOnlyWhenGitHubSkippedIt(t *testing.T) {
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

type seedAcceptanceFixture struct {
	Store
	mirror []DispatchIssueRow
	record []Issue
}

func (s seedAcceptanceFixture) DispatchIssuesOf(context.Context, pgx.Tx, []string) ([]DispatchIssueRow, error) {
	return s.mirror, nil
}

func (s seedAcceptanceFixture) IssuesByKey(context.Context, pgx.Tx, []string) ([]Issue, error) {
	return s.record, nil
}

func TestSeedAcceptedKeepsMirrorAndReassertionFences(t *testing.T) {
	const key = "ACME-1"
	for _, tc := range []struct {
		name       string
		mirror     string
		ownDone    bool
		reasserted bool
		want       Acceptance
	}{
		{"accepted mirror", "done", false, false, Acceptance{By: texts.AcceptedByDispatch, Status: "done"}},
		{"new mirror supersedes record status", "todo", false, false, Acceptance{}},
		{"reasserted mirror accepts nothing", "done", false, true, Acceptance{}},
		{"own close still counts", "todo", true, false, Acceptance{By: texts.AcceptedByRecord, Status: "done"}},
		{"own close survives reasserted status", "done", true, true, Acceptance{By: texts.AcceptedByRecord, Status: "done"}},
		{"no mirror reads record status", "", false, false, Acceptance{By: texts.AcceptedByDispatch, Status: "done"}},
		{"no mirror refuses reasserted record status", "", false, true, Acceptance{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := Issue{Key: key, Status: "todo", DispatchStatus: "done", Phase: phase.Implementing}
			if tc.ownDone {
				recorded.Status = DoneStatus
			}
			fixture := seedAcceptanceFixture{record: []Issue{recorded}}
			if tc.mirror != "" {
				fixture.mirror = []DispatchIssueRow{{Key: key, Status: tc.mirror}}
			}
			got, err := SeedAccepted(t.Context(), fixture, nil, key, map[string]bool{"done": tc.reasserted})
			if err != nil || got != tc.want {
				t.Errorf("SeedAccepted = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
