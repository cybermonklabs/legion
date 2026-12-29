package classify

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func keptRunIDs(runs []record.AttemptRun) map[string]int64 {
	kept := make(map[string]int64, len(runs))
	for _, run := range runs {
		kept[run.Name] = run.ID
	}
	return kept
}

func withoutConclusions(runs []record.AttemptRun) []record.AttemptRun {
	bare := make([]record.AttemptRun, 0, len(runs))
	for _, run := range runs {
		run.Conclusion, run.GitHubConclusion, run.Verdict = "", "", record.RunVerdict{}
		bare = append(bare, run)
	}
	return bare
}

func TestASkippedRunDecidesAsASucceededOne(t *testing.T) {
	const head, prior = "h2", "h1"
	type fenceView struct {
		Applied     bool
		CheckedHead string
		Generation  int64
		Kept        map[string]int64
	}
	type appliedView struct {
		Stands, Applied bool
		PR              record.PullRequest
	}
	type headView struct {
		Concluded bool
		HeadRuns  map[string]int64
	}
	for _, tc := range []struct {
		reader string
		decide func(conclusion record.RunConclusion, word string) any
	}{
		{"fence", func(conclusion record.RunConclusion, word string) any {
			pr := record.PullRequest{HeadSHA: head, CheckedHead: head, Generation: 1, Snapshot: "h2-1",
				Failing: []string{"ci"}, Cancelled: []string{},
				CheckRuns: []record.AttemptRun{
					{Name: "ci", ID: 1, Head: head, Conclusion: record.RunFailed},
					{Name: "lint", ID: 7, Head: head, Conclusion: conclusion, GitHubConclusion: word},
				}}
			got, applied := ApplySettlement(pr, SettlementCandidate{Head: head, Generation: 2, Snapshot: "h2-2",
				CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2, Conclusion: conclusion, GitHubConclusion: word}, {Name: "lint", ID: 6}},
				Failing:   []string{"lint"}})
			return fenceView{Applied: applied, CheckedHead: got.CheckedHead, Generation: got.Generation, Kept: keptRunIDs(got.CheckRuns)}
		}},
		{"ApplySettlement", func(conclusion record.RunConclusion, word string) any {
			pr := record.PullRequest{HeadSHA: head, CheckedHead: head, Generation: 1, Snapshot: "h2-1",
				Failing: []string{}, Cancelled: []string{},
				CheckRuns: []record.AttemptRun{
					{Name: "ci", ID: 2, Head: head, Conclusion: conclusion, GitHubConclusion: word},
					{Name: "lint", ID: 3, Head: head, Conclusion: conclusion, GitHubConclusion: word},
				},
				Statuses: []record.CommitStatus{keptStatus("deploy", record.CommitStatusSuccess, 1, head)}}
			candidate := SettlementCandidate{Head: head, Generation: 2, Snapshot: "h2-2",
				CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2, Conclusion: conclusion, GitHubConclusion: word}}, Cancelled: []string{"lint"},
				Statuses: []record.CommitStatus{statusOf("deploy", record.CommitStatusSuccess, 2)}}
			stood, stands := SettlementFor(pr, candidate)
			got, applied := ApplySettlement(stood, candidate)
			got.CheckRuns = withoutConclusions(got.CheckRuns)
			got.Failing, got.Cancelled = nil, nil
			return appliedView{Stands: stands, Applied: applied, PR: got}
		}},
		{"ChecksConcludedOnHead", func(conclusion record.RunConclusion, word string) any {
			pr := record.PullRequest{HeadSHA: head, CheckedHead: head, Failing: []string{},
				CheckRuns: []record.AttemptRun{
					{Name: "ci", ID: 2, Head: head, Conclusion: conclusion, GitHubConclusion: word},
					{Name: "lint", ID: 1, Head: prior, Conclusion: record.RunSucceeded},
				}}
			return headView{Concluded: ChecksConcludedOnHead(pr), HeadRuns: keptRunIDs(HeadRuns(pr))}
		}},
	} {
		t.Run(tc.reader, func(t *testing.T) {
			succeeded := tc.decide(record.RunSucceeded, "")
			for _, run := range []struct {
				conclusion record.RunConclusion
				word       string
			}{{record.RunSkipped, ""}, {record.RunSucceeded, "success"}, {record.RunSkipped, "skipped"}} {
				if got := tc.decide(run.conclusion, run.word); !reflect.DeepEqual(got, succeeded) {
					t.Fatalf("%s decides %+v for a %s run with the word %q and %+v for a succeeded one with none, want the same",
						tc.reader, got, run.conclusion, run.word, succeeded)
				}
			}
		})
	}
}
