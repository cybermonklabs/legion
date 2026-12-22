package classify

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// keptRunIDs is the run id runs keep for each check name, which is what a fence decides of a name
// apart from the conclusion its run came to.
func keptRunIDs(runs []record.AttemptRun) map[string]int64 {
	kept := make(map[string]int64, len(runs))
	for _, run := range runs {
		kept[run.Name] = run.ID
	}
	return kept
}

// withoutConclusions is runs with the conclusion of each, the word GitHub gave it and the verdict it
// keeps left out, so two fences compare by the runs they keep: which run, of which head, for which
// name.
func withoutConclusions(runs []record.AttemptRun) []record.AttemptRun {
	bare := make([]record.AttemptRun, 0, len(runs))
	for _, run := range runs {
		run.Conclusion, run.GitHubConclusion, run.Verdict = "", "", record.RunVerdict{}
		bare = append(bare, run)
	}
	return bare
}

// A run GitHub concluded skipped decides everything a run that succeeded decides for the fence and
// the merge gate (dispatch://INFRA-4135 R2): every such reader that decides from a run's conclusion
// takes one row, and each row is decided once with its run succeeded and once with it skipped, and
// must come to the same answer. The fence keeps each name's newest run whole whichever of the two
// it concluded, it is a run on the head it was reported on, and a required check whose run skipped
// is green, so a confirmed conflict is answered as for a check that passed, as GitHub's branch
// protection takes a skipped required check as passing. Each row is decided again with the word
// GitHub gives such a run on it (record.AttemptRun's GitHubConclusion: success on the succeeded
// run, skipped on the skipped one), and must come to the same answer once more, since no decision
// reads the word. The value of the run's own conclusion and its word are the only things the runs
// may differ in, so the rows that return runs compare them without either. Where the reader reads
// a run's conclusion at all, a failed run must decide otherwise, which shows the row puts the run
// where the reader looks; the fence and the record a settlement leaves keep a run whatever it
// concluded, and HeadRuns reads only the head each run was reported on. A reader of the
// conclusion added later takes a row here.
//
// The failing and cancelled lists the roles read are no decision, and take a run GitHub concluded
// skipped as saying nothing of its name (TestASkippedRunSaysNothingOfItsNameInTheRolesLists): the
// rows below that apply a settlement leave those lists out, and concludedBy and EffectiveOutcome,
// which make them, have their rows there.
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
	type greenView struct {
		Green []string
		Why   record.ConflictWhy
	}
	for _, tc := range []struct {
		reader string
		// reads is whether the reader reads a run's conclusion at all.
		reads  bool
		decide func(conclusion record.RunConclusion, word string) any
	}{
		// mergeAttemptSets, through ApplySettlement: the fence holds an older failed run of ci, which
		// the settlement's run of ci replaces, and a newer run of lint, which stands over the
		// settlement's older report of lint failing.
		{"fence", false, func(conclusion record.RunConclusion, word string) any {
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
		// SettlementFor and ApplySettlement, the whole record but the lists the roles read: a newer
		// settlement of the checked head reports ci again and names lint cancelled with no run of
		// it, and it names a newer success status of deploy.
		{"ApplySettlement", false, func(conclusion record.RunConclusion, word string) any {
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
		// HeadRuns and ChecksConcludedOnHead: the run under test is the head's only run, beside a run
		// of the head before it.
		{"ChecksConcludedOnHead", false, func(conclusion record.RunConclusion, word string) any {
			pr := record.PullRequest{HeadSHA: head, CheckedHead: head, Failing: []string{},
				CheckRuns: []record.AttemptRun{
					{Name: "ci", ID: 2, Head: head, Conclusion: conclusion, GitHubConclusion: word},
					{Name: "lint", ID: 1, Head: prior, Conclusion: record.RunSucceeded},
				}}
			return headView{Concluded: ChecksConcludedOnHead(pr), HeadRuns: keptRunIDs(HeadRuns(pr))}
		}},
		// GreenContexts, read by ConflictNeedsMerge: the base requires ci, whose head run is the run
		// under test, beside pr-title's run that succeeded and a success status of deploy.
		{"GreenContexts", true, func(conclusion record.RunConclusion, word string) any {
			pr := record.PullRequest{HeadSHA: head, CheckedHead: head, Failing: []string{},
				CheckRuns: []record.AttemptRun{
					{Name: "ci", ID: 2, Head: head, Conclusion: conclusion, GitHubConclusion: word},
					{Name: "pr-title", ID: 3, Head: head, Conclusion: record.RunSucceeded},
				},
				Statuses: []record.CommitStatus{keptStatus("deploy", record.CommitStatusSuccess, 1, head)}}
			green := GreenContexts(pr)
			rules := &record.BaseRules{Required: []string{"ci", "deploy", "pr-title"}}
			reviewing, _ := record.PlaceOn(phase.Order, phase.Reviewing)
			return greenView{Green: green,
				Why: ConflictNeedsMerge(phase.Reviewing, nil, false, phase.Order, reviewing, &pr, nil, rules, green)}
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
			if !tc.reads {
				return
			}
			if failed := tc.decide(record.RunFailed, ""); reflect.DeepEqual(failed, succeeded) {
				t.Fatalf("%s decides %+v for a failed run as for a succeeded one: the row does not reach the conclusion it reads", tc.reader, failed)
			}
		})
	}
}
