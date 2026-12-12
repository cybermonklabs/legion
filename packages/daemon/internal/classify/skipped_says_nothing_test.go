package classify

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// skippedHead is the head every settlement below is of, the pull request's head.
const skippedHead = "h1"

// skippedRun is a run of name that GitHub concluded skipped, as a settlement reports it: the
// settlement's skipped group names it (record.RunSkipped) and GitHub's word for it is skipped.
func skippedRun(name string, id int64) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"}
}

// wordedRun is a run of name with GitHub's word for it and no conclusion, as a settlement reports a
// run whose conclusion its lists give (stampedRuns).
func wordedRun(name string, id int64, word string) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, GitHubConclusion: word}
}

// settled is the pull request each settlement leaves, applied in turn as the daemon applies them as
// they arrive (ApplyCheckSettlement), each numbered one generation above the one before it, to a
// pull request whose head is skippedHead and that has settled nothing yet.
func settled(t *testing.T, settlements ...SettlementCandidate) []record.PullRequest {
	t.Helper()
	pr := record.PullRequest{HeadSHA: skippedHead, Failing: []string{}, Cancelled: []string{}}
	left := make([]record.PullRequest, 0, len(settlements))
	for i, settlement := range settlements {
		settlement.Head, settlement.Generation, settlement.Snapshot = skippedHead, int64(i+1), "snapshot-"+string(rune('a'+i))
		applied, changed := ApplyCheckSettlement(pr, settlement)
		if !changed {
			t.Fatalf("settlement %d (%+v) did not apply to %+v", i+1, settlement, pr)
		}
		pr = applied
		left = append(left, pr)
	}
	return left
}

// listsOf is the failing and cancelled names pr reports, each sorted, an empty list for none.
func listsOf(pr record.PullRequest) CiOutcome {
	sorted := func(names []string) []string {
		out := append([]string{}, names...)
		slices.Sort(out)
		return out
	}
	return CiOutcome{Failing: sorted(pr.Failing), Cancelled: sorted(pr.Cancelled)}
}

// mergeGateReads requires that what the merge gate reads of daemon-go is its skipped run, whatever
// the lists the roles read say: the fence keeps that run as the name's newest, still skipped, and
// GreenContexts takes daemon-go green on the head, as GitHub's branch protection takes a skipped
// required check (dispatch://INFRA-4135 R2).
func mergeGateReads(t *testing.T, pr record.PullRequest, skippedID int64) {
	t.Helper()
	i := slices.IndexFunc(pr.CheckRuns, func(run record.AttemptRun) bool { return run.Name == "daemon-go" })
	if i < 0 || pr.CheckRuns[i].ID != skippedID || pr.CheckRuns[i].Conclusion != record.RunSkipped {
		t.Fatalf("the fence holds %+v; want daemon-go's skipped run %d as its newest run", pr.CheckRuns, skippedID)
	}
	if green := GreenContexts(pr); !slices.Contains(green, "daemon-go") {
		t.Fatalf("GreenContexts = %q; want daemon-go green, its newest run skipped", green)
	}
}

// With graph-only CI a pull_request run skips a job that a dispatched run of the same head runs,
// and GitHub can give the skipped run the higher check-run id. The skipped run ran nothing, so the
// failure the dispatched run reported stands in the failing list the roles read (and a cancellation
// in the cancelled list), whichever settlement reported which run and in whichever order they
// arrived: the failed run's settlement first; the skipped run's first, the failed run in a later
// settlement that is newer for another check; or one settlement that carries the failed run as the
// one the listener's record kept beside the skipped run (Concluded). The merge gate reads the
// fence's newest run, the skipped one, as it did before (mergeGateReads).
//
// Negative control: before ranNothing, concludedBy took the fence's skipped run as deciding its
// name, and EffectiveOutcome took the skipped run as reporting it, so each row left daemon-go
// neither failing nor cancelled.
func TestAFailureStandsUnderANewerSkippedRunOfItsName(t *testing.T) {
	lint := wordedRun("lint", 11, "success")
	for _, tc := range []struct {
		name        string
		settlements []SettlementCandidate
		want        CiOutcome
	}{
		{"the dispatched run's failure settled first", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 10, "failure"), lint}, Failing: []string{"daemon-go"}},
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20), lint}},
		}, CiOutcome{Failing: []string{"daemon-go"}, Cancelled: []string{}}},
		{"the skipped run settled first and the failure after it", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20), lint}},
			{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 10, "failure"), wordedRun("lint", 12, "success")}, Failing: []string{"daemon-go"}},
		}, CiOutcome{Failing: []string{"daemon-go"}, Cancelled: []string{}}},
		{"the listener kept the failure beside the skipped run", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20), lint},
				Concluded: []record.AttemptRun{{Name: "daemon-go", ID: 10, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}},
		}, CiOutcome{Failing: []string{"daemon-go"}, Cancelled: []string{}}},
		{"a cancellation settled first", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 10, "cancelled"), lint}, Cancelled: []string{"daemon-go"}},
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20), lint}},
		}, CiOutcome{Failing: []string{}, Cancelled: []string{"daemon-go"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prs := settled(t, tc.settlements...)
			pr := prs[len(prs)-1]
			if got := listsOf(pr); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the roles read %+v; want %+v: a skipped run ran nothing, and the older run's verdict stands", got, tc.want)
			}
			mergeGateReads(t, pr, 20)
		})
	}
}

// A run of the check that concluded after the failure decides it again, whether the daemon saw it
// settle or only the listener's record kept it: a re-run of the dispatched job that passed clears
// the failure, and so does a neutral run, a conclusion its job chose; a skipped run newer still
// leaves the check passed. A failure a re-run repeated stands.
//
// Negative control: before ranNothing the first row's second settlement already left daemon-go
// passed, so the check that it is still failing before the re-run fails.
func TestARunThatConcludedAfterTheFailureDecidesItAgain(t *testing.T) {
	lint := wordedRun("lint", 11, "success")
	failed := SettlementCandidate{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 10, "failure"), lint}, Failing: []string{"daemon-go"}}
	skippedOver := SettlementCandidate{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20), lint}}
	none := CiOutcome{Failing: []string{}, Cancelled: []string{}}
	failing := CiOutcome{Failing: []string{"daemon-go"}, Cancelled: []string{}}
	for _, tc := range []struct {
		name        string
		settlements []SettlementCandidate
		want        []CiOutcome
	}{
		{"a re-run passed, then a newer run skipped", []SettlementCandidate{failed, skippedOver,
			{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 30, "success"), lint}},
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 40), lint}},
		}, []CiOutcome{failing, failing, none, none}},
		{"the listener kept a re-run that passed beside the skipped run", []SettlementCandidate{failed,
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20), lint},
				Concluded: []record.AttemptRun{{Name: "daemon-go", ID: 15, Conclusion: record.RunSucceeded, GitHubConclusion: "success"}}},
		}, []CiOutcome{failing, none}},
		{"a neutral run after the failure", []SettlementCandidate{failed,
			{CheckRuns: []record.AttemptRun{{Name: "daemon-go", ID: 20, Conclusion: record.RunSkipped, GitHubConclusion: "neutral"}, lint}},
		}, []CiOutcome{failing, none}},
		{"a re-run failed again", []SettlementCandidate{failed, skippedOver,
			{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 30, "failure"), lint}, Failing: []string{"daemon-go"}},
		}, []CiOutcome{failing, failing, failing}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i, pr := range settled(t, tc.settlements...) {
				if got := listsOf(pr); !reflect.DeepEqual(got, tc.want[i]) {
					t.Fatalf("after settlement %d the roles read %+v; want %+v", i+1, got, tc.want[i])
				}
			}
		})
	}
}

// A check whose only runs GitHub skipped, or whose earlier run passed, is in neither list: a
// skipped run keeps what the settlements gave the check, and they gave it nothing red. A concluded
// run the settlement names for a check whose run in it did not skip changes nothing either, since
// the listener sends one only beside a skipped run above it.
//
// This test is a guard of the fix rather than of the defect: it passes before ranNothing too,
// where a skipped run decided as a succeeded one. Negative control: a ranNothing that kept every
// skipped name in the failing list, or an EffectiveOutcome that took every concluded run whatever
// the run beside it, fails it.
func TestACheckWithOnlySkippedRunsIsNeitherFailingNorCancelled(t *testing.T) {
	none := CiOutcome{Failing: []string{}, Cancelled: []string{}}
	for _, tc := range []struct {
		name        string
		settlements []SettlementCandidate
	}{
		{"only skipped runs", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20), wordedRun("lint", 11, "success")}},
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 30), wordedRun("lint", 11, "success")}},
		}},
		{"a pass, then a skipped run", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 10, "success")}},
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20)}},
		}},
		{"a concluded failure beside a run that did not skip", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 20, "success")},
				Concluded: []record.AttemptRun{{Name: "daemon-go", ID: 10, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}},
		}},
		{"a concluded failure above the skipped run", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20)},
				Concluded: []record.AttemptRun{{Name: "daemon-go", ID: 25, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i, pr := range settled(t, tc.settlements...) {
				if got := listsOf(pr); !reflect.DeepEqual(got, none) {
					t.Fatalf("after settlement %d the roles read %+v; want none failing or cancelled", i+1, got)
				}
			}
		})
	}
}

// For the lists the roles read, a run GitHub concluded skipped says nothing of its name, exactly as
// a fence row with no conclusion and a settlement that reports no run of the name say nothing; a
// neutral run, and a skipped run whose word the settlement did not carry, decide as a succeeded run
// does, as before. Each row is decided with the run saying nothing (silent), and must come to the
// same answer for a run whose word is skipped, and to the answer a succeeded run gives for the
// other two; and the silent answer must differ from the succeeded one, which shows the row puts
// the run where the reader looks. The merge gate's readers keep taking every skipped run as a
// succeeded one (TestASkippedRunDecidesAsASucceededOne).
//
// Negative control: before ranNothing a skipped run decided as a succeeded one here too, so the
// skipped row of each reader failed.
func TestASkippedRunSaysNothingOfItsNameInTheRolesLists(t *testing.T) {
	type decide func(conclusion record.RunConclusion, word string) CiOutcome
	for _, tc := range []struct {
		reader string
		decide decide
		silent func() CiOutcome
	}{
		// The lists name ci failing and lint cancelled, and the fence's newest run of each is the
		// run under test.
		{"concludedBy", func(conclusion record.RunConclusion, word string) CiOutcome {
			return concludedBy([]record.AttemptRun{
				{Name: "ci", ID: 2, Head: skippedHead, Conclusion: conclusion, GitHubConclusion: word},
				{Name: "lint", ID: 3, Head: skippedHead, Conclusion: conclusion, GitHubConclusion: word},
			}, CiOutcome{Failing: []string{"ci"}, Cancelled: []string{"lint"}})
		}, func() CiOutcome {
			return concludedBy([]record.AttemptRun{{Name: "ci", ID: 2, Head: skippedHead}, {Name: "lint", ID: 3, Head: skippedHead}},
				CiOutcome{Failing: []string{"ci"}, Cancelled: []string{"lint"}})
		}},
		// The pull request keeps ci failing and e2e cancelled, and the settlement reports a new run
		// of ci and nothing of e2e.
		{"EffectiveOutcome", func(conclusion record.RunConclusion, word string) CiOutcome {
			return EffectiveOutcome(record.PullRequest{Failing: []string{"ci"}, Cancelled: []string{"e2e"}},
				SettlementCandidate{Head: skippedHead, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2, Conclusion: conclusion, GitHubConclusion: word}}})
		}, func() CiOutcome {
			return EffectiveOutcome(record.PullRequest{Failing: []string{"ci"}, Cancelled: []string{"e2e"}},
				SettlementCandidate{Head: skippedHead, CheckRuns: []record.AttemptRun{}})
		}},
	} {
		t.Run(tc.reader, func(t *testing.T) {
			silent, succeeded := tc.silent(), tc.decide(record.RunSucceeded, "success")
			if reflect.DeepEqual(silent, succeeded) {
				t.Fatalf("%s decides %+v for a silent run as for a succeeded one: the row does not reach the conclusion it reads", tc.reader, silent)
			}
			if got := tc.decide(record.RunSkipped, "skipped"); !reflect.DeepEqual(got, silent) {
				t.Fatalf("%s decides %+v for a run GitHub skipped, want %+v, as for a run that says nothing", tc.reader, got, silent)
			}
			for _, word := range []string{"neutral", ""} {
				if got := tc.decide(record.RunSkipped, word); !reflect.DeepEqual(got, succeeded) {
					t.Fatalf("%s decides %+v for a skipped-group run with the word %q, want %+v, as for a succeeded one", tc.reader, got, word, succeeded)
				}
			}
		})
	}
}
