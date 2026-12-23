package classify

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const skippedHead = "h1"

func skippedRun(name string, id int64) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"}
}

func wordedRun(name string, id int64, word string) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, GitHubConclusion: word}
}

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

func listsOf(pr record.PullRequest) CiOutcome {
	sorted := func(names []string) []string {
		out := append([]string{}, names...)
		slices.Sort(out)
		return out
	}
	return CiOutcome{Failing: sorted(pr.Failing), Cancelled: sorted(pr.Cancelled)}
}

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

var (
	failedAt200 = SettlementCandidate{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 200, "failure"), wordedRun("lint", 11, "success")},
		Failing: []string{"daemon-go"}}
	skippedAt300   = SettlementCandidate{CheckRuns: []record.AttemptRun{skippedRun("daemon-go", 300), wordedRun("lint", 11, "success")}}
	olderPassAt100 = SettlementCandidate{CheckRuns: []record.AttemptRun{wordedRun("daemon-go", 100, "success"), wordedRun("lint", 400, "success")}}
)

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

func TestASkippedRunSaysNothingOfItsNameInTheRolesLists(t *testing.T) {
	type decide func(conclusion record.RunConclusion, word string) CiOutcome
	for _, tc := range []struct {
		reader string
		decide decide
		silent func() CiOutcome
	}{
		{"concludedBy", func(conclusion record.RunConclusion, word string) CiOutcome {
			return concludedBy([]record.AttemptRun{
				{Name: "ci", ID: 2, Head: skippedHead, Conclusion: conclusion, GitHubConclusion: word},
				{Name: "lint", ID: 3, Head: skippedHead, Conclusion: conclusion, GitHubConclusion: word},
			}, CiOutcome{Failing: []string{"ci"}, Cancelled: []string{"lint"}})
		}, func() CiOutcome {
			return concludedBy([]record.AttemptRun{{Name: "ci", ID: 2, Head: skippedHead}, {Name: "lint", ID: 3, Head: skippedHead}},
				CiOutcome{Failing: []string{"ci"}, Cancelled: []string{"lint"}})
		}},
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
