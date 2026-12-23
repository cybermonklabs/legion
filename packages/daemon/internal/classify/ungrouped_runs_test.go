package classify

import (
	"slices"
	"testing"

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
		if got := GreenContexts(pr); !applied || !slices.Equal(got, []string{"ci-ok"}) {
			t.Errorf("green contexts for marked %q = %v (applied %t), want only ci-ok", conclusion, got, applied)
		}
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
	if !applied || len(pr.CheckRuns) != 2 || !slices.Equal(GreenContexts(pr), []string{verificationCheck, "ci-ok"}) {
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
		if len(pr.CheckRuns) != 2 || pr.CheckRuns[0].Name != verificationCheck || pr.CheckRuns[0].Conclusion != conclusion || !slices.Equal(GreenContexts(pr), []string{"ci-ok"}) {
			t.Fatalf("merge readiness lost the marked %q result: %+v", conclusion, pr.CheckRuns)
		}
	}
}
