package classify

import (
	"fmt"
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
	if green := GreenContexts(pr, nil); !slices.Contains(green, "daemon-go") {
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

// A run that did not skip decides its check only where it is newer than the run that decided it
// before: the verdict of a check whose newest run GitHub skipped is its newest run that did not
// skip (record.AttemptRun.Verdict), and an older run reported after it says nothing new. Three
// roads bring such an older run after a failure the skipped run stands over: a settlement that is
// newer for another check (a mixed view, which the daemon applies) and reports an older run of the
// check that passed; a listener's concluded run older than the failure, where the listener's
// record lost the failure (a listener of the release before writes the record without
// `concluded`) and took the older run as its concluded run when it arrived late; and the same
// after a settlement whose concluded run was the failure. Each leaves the check failing. With no
// skipped run in the way, the fence's own newest run decides, as it always did.
//
// Negative control: at e772cc04 the fence's skipped run decided nothing and the older run was
// taken as the settlement's report of the check, so the first three rows left daemon-go passed
// after their last settlement.
func TestAnOlderRunThanTheVerdictOfACheckDecidesNothing(t *testing.T) {
	failing := CiOutcome{Failing: []string{"daemon-go"}, Cancelled: []string{}}
	for _, tc := range []struct {
		name        string
		settlements []SettlementCandidate
	}{
		{"an older pass in a settlement newer for another check", []SettlementCandidate{failedAt200, skippedAt300, olderPassAt100}},
		{"a concluded run older than the failure", []SettlementCandidate{failedAt200,
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 300), wordedRun("lint", 11, "success")},
				Concluded: []record.AttemptRun{{Name: "daemon-go", ID: 100, Conclusion: record.RunSucceeded, GitHubConclusion: "success"}}},
		}},
		{"a concluded pass older than a concluded failure", []SettlementCandidate{
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 300), wordedRun("lint", 11, "success")},
				Concluded: []record.AttemptRun{{Name: "daemon-go", ID: 200, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}},
			{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 300), wordedRun("lint", 11, "success")},
				Concluded: []record.AttemptRun{{Name: "daemon-go", ID: 100, Conclusion: record.RunSucceeded, GitHubConclusion: "success"}}},
		}},
		{"an older pass with no skipped run in the way", []SettlementCandidate{failedAt200, olderPassAt100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i, pr := range settled(t, tc.settlements...) {
				if got := listsOf(pr); !reflect.DeepEqual(got, failing) {
					t.Fatalf("after settlement %d the roles read %+v; want %+v: no run newer than the failure passed", i+1, got, failing)
				}
			}
		})
	}
}

// failedAt200, skippedAt300 and olderPassAt100 are the settlements of a failure of daemon-go at
// run 200, a newer run of it at 300 that GitHub skipped, and an older run of it at 100 that passed,
// reported beside a newer run of lint, so that its settlement is newer for lint and is applied.
var (
	failedAt200 = SettlementCandidate{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 200, "failure"), wordedRun("lint", 11, "success")},
		Failing: []string{"daemon-go"}}
	skippedAt300   = SettlementCandidate{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 300), wordedRun("lint", 11, "success")}}
	olderPassAt100 = SettlementCandidate{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 100, "success"), wordedRun("lint", 400, "success")}}
)

// The verdict of a check whose newest run GitHub skipped is part of the fence, so it goes where
// the fence goes: into the fence the pull request remembers of a settled head, which a reopen
// puts back for the head's next settlement (SettlementFor), and into a head run, whose replay
// applies every settlement again from its anchor (ApplyCheckSettlement). Each step goes through
// stored, this package's stand-in for the store's round trip, which keeps check runs as they are;
// the verdict's own storage is held by record's TestAVerdictReadsBackWhereverTheFenceIsKept and
// workflow's TestTheStoredRecordKeepsAFailureAnOlderPassReportsAfter. Either way the older pass
// that a settlement newer for another check reports after the failure and its skipped run leaves
// the check failing.
//
// Negative control: at e772cc04 both rows left daemon-go passed after the older pass.
func TestTheVerdictOfACheckGoesWhereTheFenceGoes(t *testing.T) {
	failing := CiOutcome{Failing: []string{"daemon-go"}, Cancelled: []string{}}
	apply := func(t *testing.T, pr record.PullRequest, generation int64, settlement SettlementCandidate) record.PullRequest {
		t.Helper()
		settlement.Head, settlement.Generation, settlement.Snapshot = skippedHead, generation, fmt.Sprintf("snapshot-%d", generation)
		applied, _ := ApplyCheckSettlement(pr, settlement)
		return stored(t, applied)
	}
	t.Run("the fence a reopen puts back", func(t *testing.T) {
		pr := record.PullRequest{HeadSHA: skippedHead, Failing: []string{}, Cancelled: []string{}}
		pr = apply(t, pr, 1, failedAt200)
		pr = apply(t, pr, 2, skippedAt300)
		pr = stored(t, Reopen(pr, skippedHead))
		if pr.CheckedHead != "" || len(pr.CheckRuns) != 0 {
			t.Fatalf("the reopen left the fence %+v at %q, want it reset", pr.CheckRuns, pr.CheckedHead)
		}
		pr = apply(t, pr, 3, olderPassAt100)
		if got := listsOf(pr); pr.CheckedHead != skippedHead || !reflect.DeepEqual(got, failing) {
			t.Fatalf("after the older pass the roles read %+v at %q; want %+v at %s", got, pr.CheckedHead, failing, skippedHead)
		}
	})
	t.Run("a head run's replay", func(t *testing.T) {
		pr := record.PullRequest{HeadSHA: "h0", CheckedHead: "h0", Failing: []string{}, Cancelled: []string{}, Generation: 1,
			CheckRuns: []record.AttemptRun{{Name: "build", ID: 1, Head: "h0", Conclusion: record.RunSucceeded}}}
		pr = stored(t, AdvancePullRequestHead(pr, Arrival{}, skippedHead))
		for generation, settlement := range []SettlementCandidate{failedAt200, skippedAt300, olderPassAt100} {
			if pr = apply(t, pr, int64(generation+1), settlement); pr.Run == nil {
				t.Fatalf("settlement %d closed the head run, want it open, its push not arrived", generation+1)
			}
		}
		if got := listsOf(pr); pr.CheckedHead != skippedHead || !reflect.DeepEqual(got, failing) {
			t.Fatalf("after the older pass the replay reads %+v at %q; want %+v at %s", got, pr.CheckedHead, failing, skippedHead)
		}
	})
}

// A settlement applied while a head run is open is a step of that run, and every later fact
// replays the run's steps from its anchor (ApplyCheckSettlement, candidateOf), so the step keeps
// the settlement's concluded runs (record.Settlement.Concluded) as it keeps its lists. Here h3
// arrives before its push, which opens a head run; a settlement of h3 reports daemon-go skipped at
// 20 beside the failure at 10 the listener's record kept; the record goes through the store's
// round trip after each fact; and the push then closes the run. The roles read daemon-go failing
// while the run is open and after it closes, and the merge gate reads its skipped run.
//
// Negative control: with Concluded left out of the step ApplyCheckSettlement records, or out of
// candidateOf, the replay reads no concluded run, and daemon-go is in neither list.
func TestAHeadRunReplaysTheConcludedRun(t *testing.T) {
	failing := CiOutcome{Failing: []string{"daemon-go"}, Cancelled: []string{}}
	red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{}, Cancelled: []string{},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	pr := stored(t, AdvancePullRequestHead(red, Arrival{}, "h3"))
	if pr.Run == nil {
		t.Fatal("h3 arrived before its push and opened no head run")
	}
	pr, _ = ApplyCheckSettlement(pr, SettlementCandidate{Head: "h3", Generation: 2, Snapshot: "h3-2",
		CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 20), wordedRun("lint", 21, "success")},
		Concluded: []record.AttemptRun{{Name: "daemon-go", ID: 10, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}})
	pr = stored(t, pr)
	if got := listsOf(pr); pr.Run == nil || !reflect.DeepEqual(got, failing) {
		t.Fatalf("with the head run open (%t) the roles read %+v; want %+v", pr.Run != nil, got, failing)
	}
	pr = stored(t, ApplyPush(pr, record.ClassifiedPush{SHA: "h3", Before: "h2"}))
	if got := listsOf(pr); pr.Run != nil || pr.CheckedHead != "h3" || !reflect.DeepEqual(got, failing) {
		t.Fatalf("after the push the head run is open %t, at %q, and the roles read %+v; want it closed at h3 and %+v",
			pr.Run != nil, pr.CheckedHead, got, failing)
	}
	mergeGateReads(t, pr, 20)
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
