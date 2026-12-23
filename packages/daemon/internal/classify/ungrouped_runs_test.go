package classify

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const verificationCheck = "Dispatch verification"

func TestAMarkedRunInNoGroupKeepsItsOwnConclusion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		word       string
		conclusion record.RunConclusion
	}{
		{"failure", record.RunFailed},
		{"", ""},
		{"success", record.RunSucceeded},
	} {
		runs := stampedRuns(SettlementCandidate{Head: "head", CheckRuns: []record.AttemptRun{
			{Name: verificationCheck, ID: 2, InNoGroup: true, GitHubConclusion: tc.word, Conclusion: tc.conclusion},
			{Name: "ci-ok", ID: 1},
		}})
		if got := runs[0]; !got.InNoGroup || got.Head != "head" || got.GitHubConclusion != tc.word || got.Conclusion != tc.conclusion {
			t.Errorf("marked run for %q = %+v, want conclusion %q", tc.word, got, tc.conclusion)
		}
		if got := runs[1]; got.Conclusion != record.RunSucceeded {
			t.Errorf("ordinary run = %+v, want succeeded", got)
		}
	}
}

func TestGreenContextsReadsAFailedOrRunningMarkedRunAsNotGreen(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []record.RunConclusion{record.RunFailed, ""} {
		pr, applied := ApplySettlement(record.PullRequest{HeadSHA: "head", CheckedHead: "head"}, SettlementCandidate{
			Head: "head", CheckRuns: []record.AttemptRun{
				{Name: verificationCheck, ID: 2, InNoGroup: true, Conclusion: conclusion},
				{Name: "ci-ok", ID: 1},
			},
		})
		if got := GreenContexts(pr, nil); !applied || !slices.Equal(got, []string{"ci-ok"}) {
			t.Errorf("green contexts for marked %q = %v (applied %t), want only ci-ok", conclusion, got, applied)
		}
	}
}

func TestConflictReadinessRequiresPinnedVerificationRun(t *testing.T) {
	t.Parallel()
	const (
		head   = "head"
		pinned = 5341240
		other  = 5341305
	)
	rules := record.BaseRules{Required: []string{verificationCheck}, VerificationApps: []int64{pinned}}
	primary := func(app int64, conclusion record.RunConclusion, word, secondary string) []record.AttemptRun {
		return []record.AttemptRun{{Name: verificationCheck, ID: 300, AppID: app, Head: head, InNoGroup: true,
			Conclusion: conclusion, GitHubConclusion: word, SecondaryVerificationAppResults: secondary}}
	}
	for _, tc := range []struct {
		name       string
		runs       []record.AttemptRun
		status     bool
		want       record.ConflictWhy
		wantReview record.ConflictWhy
	}{
		{"same-name-status-only", nil, true, record.ConflictCheckNotGreen, record.ConflictCheckNotGreen},
		{"wrong-app-pass", primary(other, record.RunSucceeded, "success", ""), false, record.ConflictCheckNotGreen, record.ConflictCheckNotGreen},
		{"wrong-app-primary-pass-pinned-secondary-fails", primary(other, record.RunSucceeded, "success", "5341240:200:failure;"), false, record.ConflictCheckNotGreen, ""},
		{"wrong-app-primary-fails-pinned-secondary-passes", primary(other, record.RunFailed, "failure", "5341240:200:success;"), false, "", ""},
		{"pinned-primary-passes", primary(pinned, record.RunSucceeded, "success", "5341305:200:failure;"), false, "", ""},
		{"pinned-primary-fails-despite-status", primary(pinned, record.RunFailed, "failure", ""), true, record.ConflictCheckNotGreen, ""},
		{"pinned-primary-skips", primary(pinned, record.RunSkipped, "skipped", ""), false, record.ConflictCheckNotGreen, ""},
		{"pinned-primary-without-github-conclusion", primary(pinned, record.RunSucceeded, "", ""), false, record.ConflictCheckNotGreen, ""},
		{"pinned-secondary-neutral", primary(other, record.RunSucceeded, "success", "5341240:200:neutral;"), false, record.ConflictCheckNotGreen, ""},
		{"pinned-secondary-still-running", primary(other, record.RunSucceeded, "success", "5341240:200:;"), false, record.ConflictCheckNotGreen, ""},
		{"pinned-secondary-on-old-head", []record.AttemptRun{{Name: verificationCheck, ID: 300, AppID: other, Head: "old", InNoGroup: true,
			Conclusion: record.RunSucceeded, GitHubConclusion: "success", SecondaryVerificationAppResults: "5341240:200:success;"}}, true,
			record.ConflictCheckNotGreen, record.ConflictCheckNotGreen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := record.PullRequest{State: record.PullRequestOpen, HeadSHA: head, ConflictingHead: head, CheckedHead: head,
				HeadChecks: record.HeadChecksConcluded, Failing: []string{}, CheckRuns: tc.runs}
			if tc.status {
				pr.Statuses = []record.CommitStatus{keptStatus(verificationCheck, record.CommitStatusSuccess, 1, head)}
			}
			green := GreenContexts(pr, &rules)
			if got, want := slices.Contains(green, verificationCheck), tc.want == ""; got != want {
				t.Errorf("green contexts = %q, want pinned verification green: %t", green, want)
			}
			if got := ConflictNeedsMerge(phase.Implementing, nil, false, phase.Order, &pr, nil, &rules, green); got != tc.want {
				t.Errorf("implementation conflict decision = %q, want %q", got, tc.want)
			}
			var wantMissing []string
			if tc.want == record.ConflictCheckNotGreen {
				wantMissing = []string{verificationCheck}
			}
			if got := RequiredWithNoPass(&rules, green); !slices.Equal(got, wantMissing) {
				t.Errorf("required checks without a pass = %q, want %q", got, wantMissing)
			}
			reviewer := record.PhaseRow{HandoffRecord: "review", HandoffCommit: head}
			if got := ConflictNeedsMerge(phase.Reviewing, nil, false, phase.Order, &pr, &reviewer, &rules, green); got != tc.wantReview {
				t.Errorf("technical review conflict decision = %q, want %q", got, tc.wantReview)
			}
		})
	}
}

func TestAMarkedRunsNewConclusionAtTheSameIDReplacesTheOld(t *testing.T) {
	t.Parallel()
	first := SettlementCandidate{Head: "head", Generation: 5, Snapshot: "snapshot", CheckRuns: []record.AttemptRun{
		{Name: verificationCheck, ID: 2, InNoGroup: true, Conclusion: record.RunFailed, GitHubConclusion: "failure"},
	}}
	pr, _ := ApplySettlement(record.PullRequest{HeadSHA: "head", CheckedHead: "head"}, first)
	if len(pr.CheckRuns) != 1 || pr.CheckRuns[0].Conclusion != record.RunFailed {
		t.Errorf("first settlement has %+v, want the failed marked run before the update", pr.CheckRuns)
	}
	next := first
	next.Generation++
	next.CheckRuns = slices.Clone(first.CheckRuns)
	next.CheckRuns[0].Conclusion, next.CheckRuns[0].GitHubConclusion = record.RunSucceeded, "success"
	pr, applied := ApplySettlement(pr, next)
	if !applied || len(pr.CheckRuns) != 1 || pr.CheckRuns[0].ID != 2 || pr.CheckRuns[0].Conclusion != record.RunSucceeded || pr.CheckRuns[0].GitHubConclusion != "success" {
		t.Fatalf("newer settlement = %+v (applied %t), want the succeeded run at the same ID", pr, applied)
	}
	// A delayed settlement can still contribute an independent CI run without replacing the
	// newer report of this run's conclusion.
	first.CheckRuns = append(first.CheckRuns, record.AttemptRun{Name: "ci-ok", ID: 1})
	pr, applied = ApplySettlement(pr, first)
	if !applied || len(pr.CheckRuns) != 2 || !slices.Equal(GreenContexts(pr, nil), []string{verificationCheck, "ci-ok"}) {
		t.Fatalf("older mixed settlement = %+v (applied %t), want the new CI run but the newer marked conclusion", pr, applied)
	}
}

func TestAMarkedFailedRunIsInTheFenceAndInNoCIList(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []record.RunConclusion{record.RunFailed, record.RunCancelled} {
		pr, applied := ApplySettlement(record.PullRequest{HeadSHA: "head", CheckedHead: "head"}, SettlementCandidate{
			Head: "head", CheckRuns: []record.AttemptRun{
				{Name: verificationCheck, ID: 2, InNoGroup: true, Conclusion: conclusion},
				{Name: "ci-ok", ID: 1},
			},
		})
		if !applied || len(pr.Failing) != 0 || len(pr.Cancelled) != 0 {
			t.Fatalf("marked %q changed ordinary CI, got failing %v, cancelled %v (applied %t)", conclusion, pr.Failing, pr.Cancelled, applied)
		}
		if len(pr.CheckRuns) != 2 || pr.CheckRuns[0].Name != verificationCheck || pr.CheckRuns[0].Conclusion != conclusion || !slices.Equal(GreenContexts(pr, nil), []string{"ci-ok"}) {
			t.Fatalf("merge readiness lost the marked %q result: %+v", conclusion, pr.CheckRuns)
		}
	}
}
