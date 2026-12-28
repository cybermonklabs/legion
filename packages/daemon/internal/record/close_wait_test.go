package record

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

const (
	cwRepo        = "acme/widgets"
	cwLinkedRepo  = "acme/infra"
	cwMergeSHA    = "1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
	cwEarlierSHA  = "2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
	cwLandingSHA  = "3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c"
	cwMergeHead   = "4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
	cwOtherHead   = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	cwPartHead    = "8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b"
	cwPartBranch  = "legion/ACME-1-p1"
	cwLaterSHA    = "6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f"
	cwRepairHead  = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a"
	cwArtifact    = "art-verification"
	cwGeneration  = uint64(2)
	cwReleasePost = "c-release-post-is-up"
)

var cwEntered = time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)

func cwMerge() Merge {
	return Merge{Number: 7, Head: cwMergeHead, SHA: cwMergeSHA, Base: "main", Repo: cwRepo, MergedAt: cwEntered}
}

func cwBranch(branch, mergeCommit string) dispatch.CheckBasis {
	return dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: branch, MergeCommit: mergeCommit}
}

func cwLinkedBranch(repo, branch, mergeCommit string) dispatch.CheckBasis {
	basis := cwBranch(branch, mergeCommit)
	basis.Repo = repo
	return basis
}

func cwStands(answer, reason string, results ...string) dispatch.PassStands {
	stands := dispatch.PassStands{Answer: answer, Reason: reason, Results: results}
	if len(results) > 0 {
		stands.Commit = cwMergeSHA
	}
	return stands
}

var (
	cwPass        = cwStands(dispatch.PassStandsYes, "", "r-pass")
	cwNoResult    = cwStands(dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
	cwFail        = cwStands(dispatch.PassStandsNo, dispatch.PassStandsReasonFail, "r-fail", "r-pass")
	cwPassAndFail = cwStands(dispatch.PassStandsUnknown, dispatch.PassStandsReasonPassAndFail, "r-pass", "r-fail")
)

func cwCheck(id, when string, stands dispatch.PassStands, bases ...dispatch.CheckBasis) dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: id, ArtifactID: cwArtifact, When: when, ComparedWith: bases, PassStands: stands}
}

func cwAfterMerge(id string, stands dispatch.PassStands) dispatch.CheckBlock {
	return cwCheck(id, dispatch.CheckAfterMerge, stands, cwBranch("main", cwMergeSHA))
}

func cwBeforeMerge(id string, subjects ...dispatch.PassStandsSubject) dispatch.CheckBlock {
	check := cwCheck(id, dispatch.CheckBeforeMerge, dispatch.PassStands{Answer: dispatch.PassStandsYes, Subjects: subjects})
	for _, subject := range subjects {
		check.ComparedWith = append(check.ComparedWith, subject.Basis)
		if subject.Answer != dispatch.PassStandsYes {
			check.PassStands.Answer = subject.Answer
		}
	}
	return check
}

func cwSubject(head string, number int, merged bool, answer, reason string, results ...string) dispatch.PassStandsSubject {
	return dispatch.PassStandsSubject{
		Basis:  dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: head, PullRequest: &number, Merged: merged},
		Answer: answer, Reason: reason, Results: results,
	}
}

func TestACheckThatNamesNoBranchIsReadAtItsOwnSubjectWhereTheMergeIsOnANamedBranch(t *testing.T) {
	t.Parallel()
	facts := CloseFacts{Repo: cwRepo, Merge: Merge{Number: 8, Head: cwPartHead, Repo: cwRepo}}
	for _, tc := range []struct {
		name                                             string
		merged, listed, foreignBasis, missing, wrongPull bool
	}{
		{name: "merged", merged: true},
		{name: "the excluded merge is visible in the same repository", merged: true, listed: true},
		{name: "open"},
		{name: "merged with the same commit in another repository", merged: true, listed: true, foreignBasis: true},
		{name: "a matching inventory item does not say whether it applies", listed: true, missing: true},
		{name: "another pull request at this commit is applicable", listed: true, wrongPull: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := cwBeforeMerge("c-whole", cwSubject(cwMergeHead, 7, tc.merged || tc.missing || tc.wrongPull, dispatch.PassStandsYes, "", "r-whole"))
			if tc.listed {
				number, repo, applies := 8, cwRepo, dispatch.CheckBasisExcluded
				if tc.foreignBasis {
					repo, applies = cwLinkedRepo, dispatch.CheckBasisApplicable
				}
				if tc.missing {
					applies = ""
				}
				if tc.wrongPull {
					number, applies = 18, dispatch.CheckBasisApplicable
				}
				check.ComparedWith = append(check.ComparedWith, dispatch.CheckBasis{
					Kind: dispatch.CheckBasisPullRequest, Commit: cwPartHead, Repo: repo, Merged: true, PullRequest: &number, Applicability: applies,
				})
			}
			if facts.ReadAtMergeHead(check) != "" {
				t.Error("the close asks for a diagnostic read at a head the check does not apply to")
			}
			state, fresh := facts.checkAtNewestMerge(check, CheckReadAnswer{})
			wantFresh := tc.merged || tc.wrongPull
			if fresh != wantFresh || fresh && state.State != CheckStatePass {
				t.Errorf("close state = %+v, fresh = %t; want pass and fresh = %t", state, fresh, wantFresh)
			}
		})
	}
}

func TestAMergeHeadSupplementMustNameThePullRequestsHeadRepository(t *testing.T) {
	t.Parallel()
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge()}
	check := cwBeforeMerge("c-whole", cwSubject(cwPartHead, 8, true, dispatch.PassStandsYes, "", "r-other"))
	check.ComparedWith = append(check.ComparedWith, dispatch.CheckBasis{
		Kind: dispatch.CheckBasisPullRequest, PullRequest: new(7), Commit: cwMergeHead, Repo: cwRepo,
		HeadRepo: "contributor/widgets", Merged: true, Applicability: dispatch.CheckBasisApplicable,
	})
	if got := facts.ReadAtMergeHead(check); got != "contributor/widgets" {
		t.Fatalf("the recorded commit belongs to the fork, got supplemental repository %q", got)
	}
	for _, repo := range []string{"", cwRepo, "contributor/widgets"} {
		supplement := cwAtHead("c-whole", cwPass)
		supplement.Checks[0].ComparedWith[0].Repo = repo
		result, fresh := facts.checkAtMergeHead(check, supplement)
		if want := repo == "contributor/widgets"; fresh != want || want && result.State != CheckStatePass {
			t.Errorf("check with a supplement from %q = %+v, fresh %t; want fresh %t", repo, result, fresh, want)
		}
	}
}

func TestACloseReadIdentifiesItsMergeSubjectWithoutGuessingFromASharedSHA(t *testing.T) {
	t.Parallel()
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge(),
		Renames: ghrepo.MustRenames(ghrepo.MustRename("acme/old-widgets", cwRepo))}
	exact := cwSubject(cwMergeHead, 7, true, dispatch.PassStandsYes, "", "exact")
	legacyAlias := exact
	legacyAlias.Basis.Repo = "acme/old-widgets"
	weak := cwSubject(cwMergeHead, 7, true, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, "weak")
	weak.Basis.PullRequest = nil
	otherPull := cwSubject(cwMergeHead, 17, true, dispatch.PassStandsYes, "", "other-pull")
	otherRepo := exact
	otherRepo.Basis.Repo = cwLinkedRepo
	unmerged := exact
	unmerged.Basis.Merged = false
	for _, row := range []struct {
		name     string
		subjects []dispatch.PassStandsSubject
		fresh    bool
	}{
		{"an exact legacy subject in a renamed repository", []dispatch.PassStandsSubject{legacyAlias}, true},
		{"unnumbered entry before the exact subject", []dispatch.PassStandsSubject{weak, exact}, true},
		{"unnumbered entry after the exact subject", []dispatch.PassStandsSubject{exact, weak}, true},
		{"unnumbered subject alone", []dispatch.PassStandsSubject{weak}, false},
		{"another pull at the same commit", []dispatch.PassStandsSubject{otherPull}, false},
		{"same pull number and SHA in another repository", []dispatch.PassStandsSubject{otherRepo}, false},
		{"open view of the recorded merge", []dispatch.PassStandsSubject{unmerged}, false},
		{"duplicate numbered subjects", []dispatch.PassStandsSubject{exact, exact}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := cwBeforeMerge("c-whole", row.subjects...)
			got, fresh := facts.checkAtMergeHead(check, nil)
			if fresh != row.fresh || row.fresh && got.State != CheckStatePass {
				t.Fatalf("close result = %+v, fresh = %t, want pass and fresh = %t", got, fresh, row.fresh)
			}
		})
	}
}

func TestAMergeHeadSupplementUsesTheNumberedForkBasisInEitherOrder(t *testing.T) {
	t.Parallel()
	const fork = "contributor/widgets"
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge(),
		Renames: ghrepo.MustRenames(ghrepo.MustRename("acme/old-widgets", cwRepo))}
	exact := dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, PullRequest: new(7),
		Repo: "acme/old-widgets", HeadRepo: fork, Commit: cwMergeHead, Merged: true, Applicability: dispatch.CheckBasisApplicable}
	unnumbered := exact
	unnumbered.PullRequest, unnumbered.HeadRepo = nil, ""
	other := exact
	other.PullRequest, other.HeadRepo = new(17), cwLinkedRepo
	for _, entries := range [][]dispatch.CheckBasis{{unnumbered, other, exact}, {exact, other, unnumbered}} {
		check := cwBeforeMerge("c-whole", cwSubject(cwOtherHead, 8, false, dispatch.PassStandsYes, "", "r-open"))
		check.ComparedWith = append(check.ComparedWith, entries...)
		if got := facts.ReadAtMergeHead(check); got != fork {
			t.Errorf("the numbered merge head must read from the fork, got %q", got)
		}
		for _, repo := range []string{"", cwRepo, cwLinkedRepo, fork} {
			supplement := cwAtHead("c-whole", cwPass)
			supplement.Checks[0].ComparedWith[0].Repo = repo
			got, fresh := facts.checkAtMergeHead(check, supplement)
			if want := repo == fork; fresh != want || want && got.State != CheckStatePass {
				t.Errorf("supplement from %q = %+v, fresh = %t, want fresh = %t", repo, got, fresh, want)
			}
		}
	}
}

func TestAWholeCheckUsesOnlyTheUniqueApplicableSubjectWhenTheMergeIsExcluded(t *testing.T) {
	t.Parallel()
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge()}
	for _, repo := range []string{cwRepo, cwLinkedRepo} {
		own := cwSubject(cwPartHead, 8, true, dispatch.PassStandsYes, "", "r-applicable")
		if repo != cwRepo {
			own.Basis.Repo = repo
		}
		own.Basis.Applicability = dispatch.CheckBasisApplicable
		excluded := dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, PullRequest: new(7),
			Commit: cwMergeHead, Merged: true, Applicability: dispatch.CheckBasisExcluded}
		check := cwBeforeMerge("whole", own)
		check.ComparedWith = append(check.ComparedWith, excluded)
		got, fresh := facts.checkAtMergeHead(check, nil)
		if !fresh || got.State != CheckStatePass {
			t.Errorf("unique explicit applicable subject in %s was not used: %+v, %t", repo, got, fresh)
		}
		check.PassStands.Subjects = append(check.PassStands.Subjects, own)
		if got, fresh := facts.checkAtMergeHead(check, nil); fresh {
			t.Errorf("ambiguous subject list inferred a last merge in %s: %+v", repo, got)
		}
	}
}

func TestAWholeCheckDoesNotInferAnExcludedMergeFromAnOmission(t *testing.T) {
	t.Parallel()
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge()}
	older := cwSubject(cwPartHead, 5, true, dispatch.PassStandsYes, "", "older-pass")
	older.Basis.Applicability = dispatch.CheckBasisApplicable
	check := cwBeforeMerge("whole", older)
	check.ComparedWith = append(check.ComparedWith, dispatch.CheckBasis{
		Kind: dispatch.CheckBasisPullRequest, PullRequest: new(8), Commit: cwOtherHead,
		Merged: true, Applicability: dispatch.CheckBasisExcluded,
	})
	if got, fresh := facts.checkAtMergeHead(check, nil); fresh {
		t.Fatalf("the read did not identify the recorded merge, but supplied close standing %+v", got)
	}
}

func TestAScopedCheckRequestsTheSupplementForItsRecordedMerge(t *testing.T) {
	t.Parallel()
	const fork = "contributor/widgets"
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge()}
	check := cwBeforeMerge("scoped", cwSubject(cwOtherHead, 8, false, dispatch.PassStandsYes, "", "open-pass"))
	check.CIRepo = fork
	check.ComparedWith = append(check.ComparedWith, dispatch.CheckBasis{
		Kind: dispatch.CheckBasisPullRequest, PullRequest: new(7), HeadRepo: fork, Commit: cwMergeHead,
		Merged: true, Applicability: dispatch.CheckBasisApplicable,
	})
	if got := facts.ReadAtMergeHead(check); got != fork {
		t.Fatalf("scoped check asked for merge-head results in %q, want %q", got, fork)
	}
	supplement := cwAtHead("scoped", cwFail)
	supplement.Checks[0].ComparedWith[0].Repo = fork
	got, fresh := facts.checkAtMergeHead(check, supplement)
	if !fresh || got.State != CheckStateFail {
		t.Fatalf("fork supplement at the recorded merge gave %+v, fresh %t; want a fresh failure", got, fresh)
	}
	check.CIRepo = cwRepo
	if got := facts.ReadAtMergeHead(check); got != "" {
		t.Fatalf("a check of a different repository requested the current merge's results in %q", got)
	}
	if got, fresh := facts.checkAtMergeHead(check, supplement); fresh {
		t.Fatalf("a parent-scoped check took standing from the fork: %+v", got)
	}
}

func TestAQualifiedCheckUsesItsLastApplicableMergeEvenAcrossRepositories(t *testing.T) {
	t.Parallel()
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge()}
	for _, row := range []struct {
		name, sha string
		excluded  bool
	}{
		{"the branch check omits the unrelated recorded merge", cwPartHead, false},
		{"the whole check lists the recorded merge as excluded beside the applicable shared SHA", cwMergeHead, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			subject := cwSubject(row.sha, 9, true, dispatch.PassStandsYes, "", "linked-pass")
			subject.Basis.Repo, subject.Basis.Applicability = cwLinkedRepo, dispatch.CheckBasisApplicable
			check := cwBeforeMerge("check", subject)
			if row.excluded {
				check.ComparedWith = append(check.ComparedWith, dispatch.CheckBasis{
					Kind: dispatch.CheckBasisPullRequest, Commit: cwMergeHead, PullRequest: new(7),
					Merged: true, Applicability: dispatch.CheckBasisExcluded,
				})
			} else {
				check.Branches = []string{cwLinkedRepo + ":part"}
			}
			got, fresh := facts.checkAtMergeHead(check, nil)
			if !fresh || got.State != CheckStatePass {
				t.Fatalf("the explicit last applicable subject should decide standing: %+v, %t", got, fresh)
			}
			standing := &check.PassStands.Subjects[0]
			standing.Answer, standing.Reason, standing.Results = dispatch.PassStandsNo, dispatch.PassStandsReasonFail, []string{"linked-fail"}
			got, fresh = facts.checkAtMergeHead(check, nil)
			if !fresh || got.State != CheckStateFail || got.Result != "linked-fail" || got.Commit != row.sha {
				t.Fatalf("the failure must retain the linked subject's result and commit: %+v, %t", got, fresh)
			}
			standing.Basis.Applicability = ""
			if got, fresh := facts.checkAtMergeHead(check, nil); fresh {
				t.Fatalf("the link without applicability must not infer standing: %+v", got)
			}
		})
	}
}

func TestAnUnknownReasonAtTheMergeHeadKeepsTheCloseWaiting(t *testing.T) {
	t.Parallel()
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge()}
	passingAtHead := func(answer, reason string) dispatch.CheckBlock {
		check := cwBeforeMerge("c-before", cwSubject(cwMergeHead, 7, true, dispatch.PassStandsYes, "", "r-head"))
		check.PassStands.Answer, check.PassStands.Reason = answer, reason
		return check
	}
	readFailed, readFailedCounts := facts.checkAtMergeHead(passingAtHead(dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed), nil)
	if readFailed.State != CheckStateUnknown || !readFailedCounts {
		t.Fatalf("a check unknown for %s with a pass at the merge head = %+v, counts %t; want it unknown and counted",
			dispatch.PassStandsReasonReadFailed, readFailed, readFailedCounts)
	}
	fromSubject, fromSubjectCounts := facts.checkAtMergeHead(passingAtHead(dispatch.PassStandsYes, ""), nil)
	if fromSubject.State != CheckStatePass || !fromSubjectCounts {
		t.Fatalf("a passing check with a pass at the merge head = %+v, counts %t; want it passed and counted", fromSubject, fromSubjectCounts)
	}
	asReadFailed := func(reason string) CheckWait {
		wait := readFailed
		wait.Reason = reason
		return wait
	}
	for _, tc := range []struct {
		reason string
		want   CheckWait
	}{
		{reason: "not_recorded", want: asReadFailed("not_recorded")},
		{reason: "comparison_budget_spent", want: asReadFailed("comparison_budget_spent")},
		{reason: "evidence_window_rolled", want: asReadFailed("evidence_window_rolled")},
		{reason: dispatch.PassStandsReasonPassAndFail, want: fromSubject},
		{reason: dispatch.PassStandsReasonNotPlaced, want: fromSubject},
		{reason: dispatch.PassStandsReasonNoDeploy, want: fromSubject},
		{reason: dispatch.PassStandsReasonNoResult, want: fromSubject},
		{reason: dispatch.PassStandsReasonFail, want: fromSubject},
		{reason: dispatch.PassStandsReasonProgramNotNamed, want: fromSubject},
		{reason: dispatch.PassStandsReasonDeployNotMerged, want: fromSubject},
		{reason: dispatch.PassStandsReasonNoResultFromDeploy, want: fromSubject},
		{reason: dispatch.PassStandsReasonNoPullRequestOnBranches, want: fromSubject},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			got, counts := facts.checkAtMergeHead(passingAtHead(dispatch.PassStandsUnknown, tc.reason), nil)
			if got != tc.want || !counts {
				t.Fatalf("checkAtMergeHead for a check unknown for %s with a pass at the merge head = %+v, counts %t; want %+v, counted",
					tc.reason, got, counts, tc.want)
			}
		})
	}
}

func cwPart(id string, subjects ...dispatch.PassStandsSubject) dispatch.CheckBlock {
	check := cwBeforeMerge(id, subjects...)
	check.Branches = []string{cwPartBranch}
	if len(subjects) == 0 {
		check.ComparedNothing = dispatch.PassStandsReasonNoPullRequestOnBranches
		check.PassStands = cwStands(dispatch.PassStandsNo, dispatch.PassStandsReasonNoPullRequestOnBranches)
	}
	return check
}

func cwAtHead(id string, stands dispatch.PassStands) *dispatch.IssueResults {
	results := cwResults(cwCheck(id, dispatch.CheckBeforeMerge, stands,
		dispatch.CheckBasis{Kind: dispatch.CheckBasisNamed, Commit: cwMergeHead}))
	return &results
}

func cwResults(checks ...dispatch.CheckBlock) dispatch.IssueResults {
	return dispatch.IssueResults{Issue: "ACME-1", VerificationArtifactID: cwArtifact, Checks: checks}
}

func cwProduction(generation uint64, mergeSHA string, outcome CheckOutcome) *ProductionCheck {
	opened := cwEntered.Add(2 * time.Minute)
	check := &ProductionCheck{Issue: "ACME-1", Project: "ACME", Tree: "ACME-1", Repo: cwRepo, Number: 7, MergeSHA: mergeSHA,
		OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Role: claim.RoleTester, Looks: 1, Generation: generation}
	if outcome == "" {
		wake := opened.Add(24 * time.Hour)
		check.WakeAt = &wake
		return check
	}
	closed := opened.Add(time.Hour)
	check.ClosedAt, check.Outcome = &closed, outcome
	return check
}

func cwBlock(id string, marks map[string]string) dispatch.DocumentBlock {
	attributes := map[string]string{"serves": "dispatch://ACME-1/spec#b-r-close", "surface": "api", "run": "go test ./...", "when": "after_merge"}
	for name, value := range marks {
		attributes[name] = value
	}
	return dispatch.DocumentBlock{ID: id, Type: "check", Attributes: attributes, Text: "The widget closes when its checks pass.\n"}
}

func cwApproval(approved, current []dispatch.DocumentBlock) *CheckApproval {
	return &CheckApproval{Version: 3, Approved: approved, Current: current}
}

func TestCloseWaitOfEachCase(t *testing.T) {
	t.Parallel()
	read := func(answer CheckReadAnswer) *CheckRead {
		t.Helper()
		encoded, err := json.Marshal(answer)
		if err != nil {
			t.Fatalf("encode the read's answer: %v", err)
		}
		at := cwEntered.Add(time.Minute)
		return &CheckRead{Issue: "ACME-1", Generation: cwGeneration, ReadAt: at, Answer: encoded, RecordedAt: at.Add(time.Second)}
	}
	passing := func(answer CheckReadAnswer) CloseFacts {
		return CloseFacts{Repo: cwRepo, Merge: cwMerge(), Entered: cwEntered, EnteredGeneration: cwGeneration, Read: read(answer), Generation: cwGeneration,
			Production: []ProductionCheck{*cwProduction(cwGeneration, cwMergeSHA, CheckRecorded)}, ProductionOn: true}
	}
	allPass := CheckReadAnswer{Results: cwResults(
		cwAfterMerge("c-after", cwPass),
		cwBeforeMerge("c-before", cwSubject(cwMergeHead, 7, true, dispatch.PassStandsYes, "", "r-head")),
		cwCheck("c-trunk", dispatch.CheckDefaultBranch, cwPass, cwBranch("main", cwMergeSHA)),
	)}
	oneCheck := func(check dispatch.CheckBlock) CheckReadAnswer {
		return CheckReadAnswer{Results: cwResults(check)}
	}
	with := func(facts CloseFacts, change func(*CloseFacts)) CloseFacts {
		change(&facts)
		return facts
	}
	withProduction := func(check *ProductionCheck) func(*CloseFacts) {
		return func(f *CloseFacts) {
			f.Production = nil
			if check != nil {
				f.Production = []ProductionCheck{*check}
			}
		}
	}
	at := func(answer CheckReadAnswer, readAt time.Time) func(*CloseFacts) {
		return func(f *CloseFacts) {
			f.Read = read(answer)
			f.Read.ReadAt = readAt
		}
	}
	approved := func(approvedMarks, currentMarks map[string]string) CloseFacts {
		check := cwAfterMerge("c-after", cwPass)
		check.Subject, check.Program = currentMarks["subject"], currentMarks["program"]
		return passing(CheckReadAnswer{Results: cwResults(check),
			Approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-after", approvedMarks)}, []dispatch.DocumentBlock{cwBlock("c-after", currentMarks)})})
	}
	planted := func(facts CloseFacts, key string, value any) CloseFacts {
		var raw map[string]any
		if err := json.Unmarshal(facts.Read.Answer, &raw); err != nil {
			t.Fatalf("decode the read's answer: %v", err)
		}
		raw[key] = value
		encoded, err := json.Marshal(raw)
		if err != nil {
			t.Fatalf("encode the read's answer: %v", err)
		}
		facts.Read.Answer = encoded
		return facts
	}
	summarized := func(answer CheckReadAnswer) CloseFacts {
		return planted(passing(answer), "log", []map[string]string{{"kind": "handoff", "role": "architect", "summary": "done"}})
	}
	withdrawn, merged := cwEntered.Add(10*time.Minute), cwEntered.Add(20*time.Minute)
	linkedMerge := cwMerge()
	linkedMerge.Repo = cwLinkedRepo
	stackedMerge := cwMerge()
	stackedMerge.Base = "release"
	live := cwAfterMerge("c-live", cwStands(dispatch.PassStandsUnknown, dispatch.PassStandsReasonProgramNotNamed))
	live.Subject = dispatch.CheckSubjectProduction
	number := 7
	primaryBasis := dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: cwMergeHead, Merged: true,
		PullRequest: &number, Applicability: dispatch.CheckBasisApplicable}
	missingPrimary := cwBeforeMerge("c-before", cwSubject(cwOtherHead, 9, false, dispatch.PassStandsYes, "", "r-other"))
	missingPrimary.ComparedWith = append(missingPrimary.ComparedWith, primaryBasis)
	ancestry := func(repo, base, recordedMerge, basisMerge string) map[string]any {
		return map[string]any{"repo": repo, "base": base, "recorded_merge": recordedMerge, "basis_merge": basisMerge}
	}
	proved := func(answer CheckReadAnswer, proofs ...map[string]any) CloseFacts {
		return planted(passing(answer), "merge_ancestry", proofs)
	}
	bound := ancestry(cwRepo, "main", cwMergeSHA, cwLaterSHA)
	afterLater := func(id string, stands dispatch.PassStands) dispatch.CheckBlock {
		return cwCheck(id, dispatch.CheckAfterMerge, stands, cwBranch("main", cwLaterSHA))
	}
	atPrimaryHead := cwResults(cwCheck("c-before", dispatch.CheckBeforeMerge, cwNoResult,
		dispatch.CheckBasis{Kind: dispatch.CheckBasisNamed, Commit: cwMergeHead, Repo: cwRepo}))
	repairCheck := cwBeforeMerge("c-before", cwSubject(cwRepairHead, 12, true, dispatch.PassStandsYes, "", "r-repair"))
	repairCheck.ComparedWith = append(repairCheck.ComparedWith, primaryBasis)
	repaired := CheckReadAnswer{Results: cwResults(repairCheck),
		AtMergeHead: &atPrimaryHead}
	unconfirmed := func(check dispatch.CheckBlock) dispatch.CheckBlock {
		check.PassStands.Answer, check.PassStands.Reason = dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed
		return check
	}
	notKnown := func(id string) CloseWait {
		return CloseWait{Checks: []CheckWait{{Check: id, State: CheckStateUnknown, Answer: dispatch.PassStandsUnknown,
			Reason: dispatch.PassStandsReasonReadFailed}}}
	}

	for _, tc := range []struct {
		name  string
		facts CloseFacts
		want  CloseWait
	}{
		{name: "row 1: every check passes and production is recorded for the newest merge", facts: passing(allPass)},
		{name: "row 2: an after_merge check with no result waits",
			facts: passing(oneCheck(cwAfterMerge("c-after", cwNoResult))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateNoResult, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoResult}}}},
		{name: "row 3: a failed check waits as a fail with its deciding result",
			facts: passing(oneCheck(cwAfterMerge("c-after", cwFail))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "r-fail", Commit: cwMergeSHA}}}},
		{name: "row 4: a pass and a fail at one commit waits as unknown",
			facts: passing(oneCheck(cwAfterMerge("c-after", cwPassAndFail))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateUnknown, Answer: dispatch.PassStandsUnknown,
				Reason: dispatch.PassStandsReasonPassAndFail}}}},
		{name: "row 5: no read", facts: with(passing(allPass), func(f *CloseFacts) { f.Read = nil }), want: CloseWait{Unread: true}},
		{name: "row 5: a read that failed",
			facts: with(passing(allPass), func(f *CloseFacts) { f.Read.Answer, f.Read.Failure = nil, "502 BAD_GATEWAY" }),
			want:  CloseWait{Unread: true}},
		{name: "row 6: a read made before the newest entry into verifying",
			facts: with(passing(allPass), at(allPass, cwEntered.Add(-time.Minute))), want: CloseWait{Unread: true}},
		{name: "row 7: a read whose check names another merge commit",
			facts: passing(oneCheck(cwCheck("c-after", dispatch.CheckAfterMerge, cwPass, cwBranch("main", cwEarlierSHA)))),
			want:  CloseWait{Unread: true}},
		{name: "row 8: the production check open after a pending report",
			facts: with(passing(allPass), withProduction(cwProduction(cwGeneration, cwMergeSHA, ""))),
			want:  CloseWait{Production: ProductionOpen}},
		{name: "row 8: the production check closed not_run",
			facts: with(passing(allPass), withProduction(cwProduction(cwGeneration, cwMergeSHA, CheckNotRun))),
			want:  CloseWait{Production: ProductionNotRun}},
		{name: "row 8: the production check closed defect",
			facts: with(passing(allPass), withProduction(cwProduction(cwGeneration, cwMergeSHA, CheckDefect))),
			want:  CloseWait{Production: ProductionDefect}},
		{name: "row 8: the production check recorded for an earlier merge commit is not a pass for the newest merge",
			facts: with(passing(allPass), withProduction(cwProduction(cwGeneration, cwEarlierSHA, CheckRecorded))),
			want:  CloseWait{Production: ProductionOpening}},
		{name: "row 8: the earlier merge's check still holds after the newest merge passes",
			facts: with(passing(allPass), func(f *CloseFacts) {
				f.Production = append([]ProductionCheck{*cwProduction(cwGeneration, cwEarlierSHA, "")}, f.Production...)
			}),
			want: CloseWait{Production: ProductionOpen}},
		{name: "row 9: no production check run and no Verification document",
			facts: with(passing(CheckReadAnswer{Results: dispatch.IssueResults{Issue: "ACME-1"}}), func(f *CloseFacts) {
				f.Production, f.ProductionOn = nil, false
			})},
		{name: "row 10: a Verification document with no check and production recorded",
			facts: passing(CheckReadAnswer{Results: cwResults()})},
		{name: "row 11: a Verification document with no check and production open",
			facts: with(passing(CheckReadAnswer{Results: cwResults()}), withProduction(cwProduction(cwGeneration, cwMergeSHA, ""))),
			want:  CloseWait{Production: ProductionOpen}},
		{name: "row 12: a check removed since the approved version",
			facts: passing(CheckReadAnswer{Results: cwResults(cwAfterMerge("c-after", cwPass)),
				Approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-after", nil), cwBlock("c-removed", nil)}, []dispatch.DocumentBlock{cwBlock("c-after", nil)})}),
			want: CloseWait{Unapproved: true}},
		{name: "row 13: an issue beneath in verifying",
			facts: with(passing(allPass), func(f *CloseFacts) { f.Beneath = []string{"ACME-2"} }),
			want:  CloseWait{Beneath: []string{"ACME-2"}}},
		{name: "row 14: a filed child in backlog that the record does not hold",
			facts: with(passing(CheckReadAnswer{Results: allPass.Results, Children: []dispatch.IssueChild{{Key: "ACME-3", Status: "backlog"}}}),
				func(f *CloseFacts) { f.OpenChildren = []string{"ACME-3"} }),
			want: CloseWait{OpenChildren: []string{"ACME-3"}}},
		{name: "row 15: one open defect",
			facts: with(passing(allPass), func(f *CloseFacts) {
				f.Defects = []Defect{{ID: 41, Issue: "ACME-1", Generation: cwGeneration, Kind: DefectKindDefect, Text: "the widget drops its last row",
					Role: claim.RoleImplementer, Head: cwMergeHead, ReportedAt: cwEntered}}
			}),
			want: CloseWait{Defects: []string{"41"}}},
		{name: "row 15: a withdrawn defect alone",
			facts: with(passing(allPass), func(f *CloseFacts) {
				f.Defects = []Defect{{ID: 42, Issue: "ACME-1", Generation: cwGeneration, Kind: DefectKindDefect, Text: "same as 41",
					ReportedAt: cwEntered, WithdrawnAt: &withdrawn, WithdrawReason: "same as 41"}}
			})},
		{name: "row 15: a defect a merged change carried, alone",
			facts: with(passing(allPass), func(f *CloseFacts) {
				f.Defects = []Defect{{ID: 43, Issue: "ACME-1", Generation: 1, Kind: DefectKindDefect, Text: "the widget drops its last row",
					ReportedAt: cwEntered, CarriedBy: cwGeneration, MergedAt: &merged}}
			})},
		{name: "row 16: an open next change alone",
			facts: with(passing(allPass), func(f *CloseFacts) { f.OpenChange, f.Production, f.ProductionOn = true, nil, false }),
			want:  CloseWait{OpenChange: true}},
		{name: "row 17: TestAnAfterMergeCheckOfAReleasePostHoldsTheClose",
			facts: passing(oneCheck(cwAfterMerge(cwReleasePost, cwNoResult))),
			want: CloseWait{Checks: []CheckWait{{Check: cwReleasePost, State: CheckStateNoResult, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoResult}}}},
		{name: "row 17: the release post's check removed without approval",
			facts: passing(CheckReadAnswer{Results: cwResults(),
				Approval: cwApproval([]dispatch.DocumentBlock{cwBlock(cwReleasePost, nil)}, nil)}),
			want: CloseWait{Unapproved: true}},
		{name: "row 18: row 1's facts beside an architect's summary done", facts: summarized(allPass)},
		{name: "row 18: row 2's facts beside an architect's summary done",
			facts: summarized(oneCheck(cwAfterMerge("c-after", cwNoResult))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateNoResult, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoResult}}}},
		{name: "row 19: a check reason of an open next change whose check now passes",
			facts: with(passing(oneCheck(cwAfterMerge("c-after", cwPass))), func(f *CloseFacts) {
				f.Generation, f.OpenChange, f.Production, f.ProductionOn = 3, true, nil, false
				f.EnteredGeneration, f.Read.Generation = 3, 3
				f.Defects = []Defect{{ID: 44, Issue: "ACME-1", Generation: cwGeneration, Kind: DefectKindCheck, Text: "c-after fails",
					Check: "c-after", Result: "r-fail", ReportedAt: cwEntered, CarriedBy: 3}}
			}),
			want: CloseWait{OpenChange: true}},
		{name: "row 20: an after_merge check whose only merge is linked, read with the linked entry",
			facts: with(passing(oneCheck(cwCheck("c-after", dispatch.CheckAfterMerge, cwPass, cwLinkedBranch(cwLinkedRepo, "main", cwMergeSHA)))),
				func(f *CloseFacts) { f.Merge = linkedMerge })},
		{name: "row 20: the same read with an entry of the issue's own repository and no merge commit",
			facts: with(passing(oneCheck(cwCheck("c-after", dispatch.CheckAfterMerge, cwPass,
				cwBranch("main", ""), cwLinkedBranch(cwLinkedRepo, "main", cwMergeSHA)))),
				func(f *CloseFacts) { f.Merge = linkedMerge })},
		{name: "row 20: the linked entry with no merge commit, which Dispatch could not order",
			facts: with(passing(oneCheck(cwCheck("c-after", dispatch.CheckAfterMerge, cwPass, cwLinkedBranch(cwLinkedRepo, "main", "")))),
				func(f *CloseFacts) { f.Merge = linkedMerge }),
			want: CloseWait{Unread: true}},
		{name: "row 21: a default_branch check of an issue merged into another branch, the default-branch entry naming a merge commit",
			facts: with(passing(oneCheck(cwCheck("c-trunk", dispatch.CheckDefaultBranch, cwPass, cwBranch("main", cwLandingSHA)))),
				func(f *CloseFacts) { f.Merge = stackedMerge })},
		{name: "row 21: the default-branch entry naming none",
			facts: with(passing(oneCheck(cwCheck("c-trunk", dispatch.CheckDefaultBranch, cwNoResult, cwBranch("main", "")))),
				func(f *CloseFacts) { f.Merge = stackedMerge }),
			want: CloseWait{Checks: []CheckWait{{Check: "c-trunk", State: CheckStateNoResult, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoResult}}}},
		{name: "row 22: a before_merge check whose subject is the newest merge's final head",
			facts: passing(oneCheck(cwBeforeMerge("c-before",
				cwSubject(cwMergeHead, 7, true, dispatch.PassStandsYes, "", "r-head"))))},
		{name: "row 22: that subject where the record names the head in capitals",
			facts: with(passing(oneCheck(cwBeforeMerge("c-before",
				cwSubject(cwMergeHead, 7, true, dispatch.PassStandsYes, "", "r-head")))),
				func(f *CloseFacts) { f.Merge.Head = strings.ToUpper(cwMergeHead) })},
		{name: "row 22: a read whose only subject is another head, with no read at the merge's head",
			facts: passing(oneCheck(cwBeforeMerge("c-before",
				cwSubject(cwOtherHead, 9, false, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)))),
			want: CloseWait{Unread: true}},
		{name: "row 23: a Verification document with no approved version",
			facts: passing(CheckReadAnswer{Results: cwResults(cwAfterMerge("c-after", cwPass)),
				Approval: &CheckApproval{Current: []dispatch.DocumentBlock{cwBlock("c-after", nil)}}})},
		{name: "row 24: a live check that reads unknown for program_not_named waits with no result yet",
			facts: passing(oneCheck(live)),
			want: CloseWait{Checks: []CheckWait{{Check: "c-live", State: CheckStateNoResult, Answer: dispatch.PassStandsUnknown,
				Reason: dispatch.PassStandsReasonProgramNotNamed}}}},
		{name: "row 25: a check block that only gained subject production",
			facts: approved(nil, map[string]string{"subject": dispatch.CheckSubjectProduction})},
		{name: "row 26: a check block that gained subject production and program dispatch",
			facts: approved(nil, map[string]string{"subject": dispatch.CheckSubjectProduction, "program": "dispatch"})},
		{name: "row 27: a check block whose program changed",
			facts: approved(map[string]string{"subject": dispatch.CheckSubjectProduction, "program": "dispatch"},
				map[string]string{"subject": dispatch.CheckSubjectProduction, "program": "legion"}),
			want: CloseWait{Unapproved: true}},
		{name: "row 28: the approved check keeps subject production and only gains program dispatch",
			facts: approved(map[string]string{"subject": dispatch.CheckSubjectProduction},
				map[string]string{"subject": dispatch.CheckSubjectProduction, "program": "dispatch"})},
		{name: "row 29: a check block whose subject changed from production to code",
			facts: approved(map[string]string{"subject": dispatch.CheckSubjectProduction}, map[string]string{"subject": dispatch.CheckSubjectCode}),
			want:  CloseWait{Unapproved: true}},
		{name: "row 30: a check block whose subject was removed",
			facts: approved(map[string]string{"subject": dispatch.CheckSubjectProduction}, nil),
			want:  CloseWait{Unapproved: true}},
		{name: "row 31: production recorded at the newest merge, of an earlier generation",
			facts: with(passing(allPass), withProduction(cwProduction(cwGeneration-1, cwMergeSHA, CheckRecorded))),
			want:  CloseWait{Production: ProductionOpening}},
		{name: "row 32: an open next change and a check of an earlier generation closed defect",
			facts: with(passing(allPass), func(f *CloseFacts) {
				f.Generation, f.OpenChange, f.Production = 3, true, []ProductionCheck{*cwProduction(cwGeneration, cwMergeSHA, CheckDefect)}
				f.EnteredGeneration, f.Read.Generation = 3, 3
			}),
			want: CloseWait{Production: ProductionAwaitingChange, OpenChange: true}},
		{name: "row 33: a check of generation 0 recorded at the newest merge, on an issue of generation 2",
			facts: with(passing(allPass), withProduction(cwProduction(0, cwMergeSHA, CheckRecorded))),
			want:  CloseWait{Production: ProductionOpening}},
		{name: "row 34: one open request for new work, listed apart from the defects",
			facts: with(passing(allPass), func(f *CloseFacts) {
				f.Defects = []Defect{{ID: 44, Issue: "ACME-1", Generation: cwGeneration, Kind: DefectKind("request"),
					Text: "Reopened after an early close: the export drops its header", Role: "person", ReportedAt: cwEntered}}
			}),
			want: CloseWait{Requests: []string{"44"}}},
		{name: "a part's check whose part merged at its own final head with a pass, the newest merge another pull request's",
			facts: passing(oneCheck(cwPart("c-part", cwSubject(cwPartHead, 8, true, dispatch.PassStandsYes, "", "r-part"))))},
		{name: "that check beside a read at the newest merge's head that finds no result of it there",
			facts: passing(CheckReadAnswer{Results: cwResults(cwPart("c-part", cwSubject(cwPartHead, 8, true, dispatch.PassStandsYes, "", "r-part"))),
				AtMergeHead: cwAtHead("c-part", cwNoResult)})},
		{name: "a part's check whose part merged at its own final head with a fail, the newest merge another pull request's",
			facts: passing(oneCheck(cwPart("c-part", cwSubject(cwPartHead, 8, true, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, "r-part-fail")))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-part", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "r-part-fail", Commit: cwPartHead}}}},
		{name: "a part's check whose part merged with no result at its own final head",
			facts: passing(oneCheck(cwPart("c-part", cwSubject(cwPartHead, 8, true, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-part", State: CheckStateNoResult, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoResult}}}},
		{name: "a part's check whose part merged at a head whose check runs Dispatch could not read",
			facts: passing(oneCheck(cwPart("c-part", cwSubject(cwPartHead, 8, true, dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed)))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-part", State: CheckStateUnknown, Answer: dispatch.PassStandsUnknown,
				Reason: dispatch.PassStandsReasonReadFailed}}}},
		{name: "a part's check whose part merged with a pass at its head, in a read that could not confirm the pass",
			facts: passing(oneCheck(unconfirmed(cwPart("c-part", cwSubject(cwPartHead, 8, true, dispatch.PassStandsYes, "", "r-part"))))),
			want:  notKnown("c-part")},
		{name: "a before_merge check with a pass at the newest merge's head, in a read that could not confirm the pass",
			facts: passing(oneCheck(unconfirmed(cwBeforeMerge("c-before", cwSubject(cwMergeHead, 7, true, dispatch.PassStandsYes, "", "r-head"))))),
			want:  notKnown("c-before")},
		{name: "a before_merge check whose read at the newest merge's head passes, in a live read that could not confirm a pass",
			facts: passing(CheckReadAnswer{Results: cwResults(unconfirmed(cwBeforeMerge("c-before", cwSubject(cwOtherHead, 9, true, dispatch.PassStandsYes, "", "r-other")))),
				AtMergeHead: cwAtHead("c-before", dispatch.PassStands{Answer: dispatch.PassStandsYes, Results: []string{"r-head"}, Commit: cwMergeHead})}),
			want: notKnown("c-before")},
		{name: "a part's check whose part is still open, beside a read at the newest merge's head that passes",
			facts: passing(CheckReadAnswer{Results: cwResults(cwPart("c-part", cwSubject(cwPartHead, 8, false, dispatch.PassStandsYes, "", "r-part"))),
				AtMergeHead: cwAtHead("c-part", dispatch.PassStands{Answer: dispatch.PassStandsYes, Results: []string{"r-head"}, Commit: cwMergeHead})}),
			want: CloseWait{Unread: true}},
		{name: "a part's open passing head shares the newest merged head while another open head fails",
			facts: passing(oneCheck(cwPart("c-part",
				cwSubject(cwMergeHead, 8, false, dispatch.PassStandsYes, "", "r-part"),
				cwSubject(cwPartHead, 9, false, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, "r-other-fail")))),
			want: CloseWait{Unread: true}},
		{name: "a part's merged matching head cannot decide it while another scoped subject is open",
			facts: passing(oneCheck(cwPart("c-part",
				cwSubject(cwMergeHead, 8, true, dispatch.PassStandsYes, "", "r-part"),
				cwSubject(cwPartHead, 9, false, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, "r-other-fail")))),
			want: CloseWait{Unread: true}},
		{name: "a part's check selects its matching merged subject rather than the first",
			facts: passing(oneCheck(cwPart("c-part",
				cwSubject(cwPartHead, 8, true, dispatch.PassStandsYes, "", "r-part"),
				cwSubject(cwMergeHead, 7, true, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, "r-head-fail")))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-part", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "r-head-fail", Commit: cwMergeHead}}}},
		{name: "a check that names branches no pull request is on",
			facts: passing(oneCheck(cwPart("c-part"))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-part", State: CheckStateUnknown, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoPullRequestOnBranches}}}},
		{name: "an unnamed check without applicable pull requests keeps its ordinary-read answer",
			facts: passing(oneCheck(cwCheck("c-whole", dispatch.CheckBeforeMerge,
				cwStands(dispatch.PassStandsNo, dispatch.PassStandsReasonNoPullRequestOnBranches)))),
			want: CloseWait{Checks: []CheckWait{{Check: "c-whole", State: CheckStateUnknown, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoPullRequestOnBranches}}}},
		{name: "a check that applies at the merge head has no subject or diagnostic read there",
			facts: passing(oneCheck(missingPrimary)), want: CloseWait{Unread: true}},
		{name: "C01_exact_merge_without_proof", facts: passing(oneCheck(cwAfterMerge("c-after", cwPass)))},
		{name: "C02_repository_and_sha_case_preserved",
			facts: passing(CheckReadAnswer{Results: cwResults(
				cwCheck("c-after", dispatch.CheckAfterMerge, cwFail, cwLinkedBranch(strings.ToUpper(cwRepo), "main", strings.ToUpper(cwMergeSHA))),
				cwCheck("c-branch", dispatch.CheckAfterMerge, cwPass, cwBranch("Main", cwMergeSHA)),
			)}),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "r-fail", Commit: cwMergeSHA}}, Unread: true}},
		{name: "C03_omitted_basis_repository_fallback",
			facts: proved(CheckReadAnswer{Results: cwResults(
				cwCheck("c-after", dispatch.CheckAfterMerge, cwFail, cwLinkedBranch(cwLinkedRepo, "main", cwEarlierSHA), cwBranch("main", cwMergeSHA)),
				cwCheck("c-hidden", dispatch.CheckAfterMerge, cwPass, cwBranch("main", cwEarlierSHA), cwLinkedBranch(cwRepo, "main", cwLaterSHA)),
			)}, bound),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "r-fail", Commit: cwMergeSHA}}, Unread: true}},
		{name: "C05_proved_later_basis_counts", facts: proved(oneCheck(afterLater("c-after", cwPass)), bound)},
		{name: "C13_old_answer_without_proof", facts: passing(oneCheck(afterLater("c-after", cwPass))), want: CloseWait{Unread: true}},
		{name: "C14_unbound_proof",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), map[string]any{"status": "ahead", "contains": true}, ancestry("", "", "", "")),
			want:  CloseWait{Unread: true}},
		{name: "C15_proof_repository_mismatch",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwLinkedRepo, "main", cwMergeSHA, cwLaterSHA)),
			want:  CloseWait{Unread: true}},
		{name: "C16_proof_base_mismatch",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "release", cwMergeSHA, cwLaterSHA), ancestry(cwRepo, "Main", cwMergeSHA, cwLaterSHA)),
			want:  CloseWait{Unread: true}},
		{name: "C17_proof_recorded_merge_mismatch",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "main", cwEarlierSHA, cwLaterSHA)),
			want:  CloseWait{Unread: true}},
		{name: "C18_proof_basis_merge_mismatch",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "main", cwMergeSHA, cwLandingSHA), ancestry(cwRepo, "main", cwLaterSHA, cwMergeSHA)),
			want:  CloseWait{Unread: true}},
		{name: "C19_recorded_repository_absent",
			facts: with(proved(oneCheck(afterLater("c-after", cwPass)), ancestry("", "main", cwMergeSHA, cwLaterSHA), bound),
				func(f *CloseFacts) { f.Merge.Repo = "" }),
			want: CloseWait{Unread: true}},
		{name: "C20_recorded_base_absent",
			facts: with(proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "", cwMergeSHA, cwLaterSHA), bound),
				func(f *CloseFacts) { f.Merge.Base = "" }),
			want: CloseWait{Unread: true}},
		{name: "C21_recorded_merge_absent",
			facts: with(proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "main", "", cwLaterSHA), bound),
				func(f *CloseFacts) { f.Merge.SHA, f.ProductionOn = "", false }),
			want: CloseWait{Unread: true}},
		{name: "C22_basis_merge_absent",
			facts: proved(oneCheck(cwCheck("c-after", dispatch.CheckAfterMerge, cwPass, cwBranch("main", ""), cwBranch("main", cwMergeSHA))),
				ancestry(cwRepo, "main", cwMergeSHA, "")),
			want: CloseWait{Unread: true}},
		{name: "C24_repair_head_does_not_replace_primary_head", facts: proved(repaired, bound),
			want: CloseWait{Checks: []CheckWait{{Check: "c-before", State: CheckStateNoResult, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoResult}}}},
		{name: "C25_default_branch_not_authorized_by_ancestry",
			facts: proved(oneCheck(cwCheck("c-trunk", dispatch.CheckDefaultBranch, cwPass, cwBranch("main", cwLaterSHA))), bound),
			want:  CloseWait{Unread: true}},
		{name: "C26_dispatch_unknown_is_not_unknown_ancestry",
			facts: passing(CheckReadAnswer{Results: cwResults(
				cwAfterMerge("c-after", cwStands(dispatch.PassStandsUnknown, dispatch.PassStandsReasonNotPlaced)),
				afterLater("c-later", cwPass),
			)}),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateUnknown, Answer: dispatch.PassStandsUnknown,
				Reason: dispatch.PassStandsReasonNotPlaced}}, Unread: true}},
		{name: "proved later basis preserves repository and SHA case folding",
			facts: proved(oneCheck(cwCheck("c-after", dispatch.CheckAfterMerge, cwPass,
				cwLinkedBranch(strings.ToUpper(cwRepo), "main", strings.ToUpper(cwLaterSHA)))),
				ancestry(strings.ToUpper(cwRepo), "main", strings.ToUpper(cwMergeSHA), cwLaterSHA))},
		{name: "proved later basis retains Dispatch unknown",
			facts: proved(oneCheck(afterLater("c-after", cwStands(dispatch.PassStandsUnknown, dispatch.PassStandsReasonNotPlaced))), bound),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateUnknown, Answer: dispatch.PassStandsUnknown,
				Reason: dispatch.PassStandsReasonNotPlaced}}}},
		{name: "proved later basis beside a merged part uses the part's head",
			facts: proved(CheckReadAnswer{Results: cwResults(afterLater("c-after", cwPass),
				cwPart("c-part", cwSubject(cwPartHead, 8, true, dispatch.PassStandsYes, "", "r-part"))),
				AtMergeHead: cwAtHead("c-part", cwNoResult)}, bound)},
		{name: "proved later basis preserves the recorded head's failure among merged scoped subjects",
			facts: proved(CheckReadAnswer{Results: cwResults(afterLater("c-after", cwPass),
				cwPart("c-part",
					cwSubject(cwPartHead, 8, true, dispatch.PassStandsYes, "", "r-part"),
					cwSubject(cwMergeHead, 7, true, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, "r-head-fail"))),
				AtMergeHead: cwAtHead("c-part", dispatch.PassStands{Answer: dispatch.PassStandsYes, Results: []string{"r-diagnostic"}, Commit: cwMergeHead})}, bound),
			want: CloseWait{Checks: []CheckWait{{Check: "c-part", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "r-head-fail", Commit: cwMergeHead}}}},
		{name: "proved later basis cannot count a part with an open scoped subject",
			facts: proved(CheckReadAnswer{Results: cwResults(afterLater("c-after", cwPass),
				cwPart("c-part", cwSubject(cwMergeHead, 8, true, dispatch.PassStandsYes, "", "r-part"),
					cwSubject(cwPartHead, 9, false, dispatch.PassStandsYes, "", "r-open"))),
				AtMergeHead: cwAtHead("c-part", cwPass)}, bound),
			want: CloseWait{Unread: true}},
		{name: "proved later basis leaves the unmatched branch reason",
			facts: proved(CheckReadAnswer{Results: cwResults(afterLater("c-after", cwPass), cwPart("c-part")),
				AtMergeHead: cwAtHead("c-part", cwPass)}, bound),
			want: CloseWait{Checks: []CheckWait{{Check: "c-part", State: CheckStateUnknown, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoPullRequestOnBranches}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CloseWaitOf(tc.facts)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CloseWaitOf =\n%+v\nwant\n%+v", got, tc.want)
			}
			if done := reflect.DeepEqual(tc.want, CloseWait{}); got.Done() != done {
				t.Fatalf("Done() = %t for %+v, want %t", got.Done(), got, done)
			}
		})
	}
}

func TestUnapprovedChecksNamesEachRemovedOrRewordedCheck(t *testing.T) {
	t.Parallel()
	reworded := cwBlock("c-reworded", nil)
	reworded.Text = "The widget closes when its checks pass and its post is up.\n"
	marked := map[string]string{"subject": dispatch.CheckSubjectProduction, "program": "dispatch"}
	for _, tc := range []struct {
		name     string
		approval *CheckApproval
		want     []string
	}{
		{name: "no check changed",
			approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-kept", nil), cwBlock("c-marked", marked)},
				[]dispatch.DocumentBlock{cwBlock("c-kept", nil), cwBlock("c-marked", marked), cwBlock("c-added", nil)})},
		{name: "one check removed",
			approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-kept", nil), cwBlock("c-removed", nil)},
				[]dispatch.DocumentBlock{cwBlock("c-kept", nil)}),
			want: []string{"c-removed"}},
		{name: "one check reworded",
			approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-reworded", nil), cwBlock("c-kept", nil)},
				[]dispatch.DocumentBlock{reworded, cwBlock("c-kept", nil)}),
			want: []string{"c-reworded"}},
		{name: "one check that only gained subject and program, where the approved block held neither",
			approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-live", nil)}, []dispatch.DocumentBlock{cwBlock("c-live", marked)})},
		{name: "one check that only gained subject production and an empty program, where the approved block held neither",
			approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-live", nil)},
				[]dispatch.DocumentBlock{cwBlock("c-live", map[string]string{"subject": dispatch.CheckSubjectProduction, "program": ""})})},
		{name: "one check that only gained an empty program, where the approved block held neither",
			approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-live", nil)}, []dispatch.DocumentBlock{cwBlock("c-live", map[string]string{"program": ""})})},
		{name: "the approved check keeps subject production and only gains program dispatch",
			approval: cwApproval(
				[]dispatch.DocumentBlock{cwBlock("c-live", map[string]string{"subject": dispatch.CheckSubjectProduction})},
				[]dispatch.DocumentBlock{cwBlock("c-live", marked)})},
		{name: "one check changes subject from code to production and gains program dispatch",
			approval: cwApproval(
				[]dispatch.DocumentBlock{cwBlock("c-live", map[string]string{"subject": dispatch.CheckSubjectCode})},
				[]dispatch.DocumentBlock{cwBlock("c-live", marked)}),
			want: []string{"c-live"}},
		{name: "the approved check keeps program dispatch alone and changes nothing else",
			approval: cwApproval(
				[]dispatch.DocumentBlock{cwBlock("c-live", map[string]string{"program": "dispatch"})},
				[]dispatch.DocumentBlock{cwBlock("c-live", map[string]string{"program": "dispatch"})})},
		{name: "a removed check and a reworded one, in the approved version's order",
			approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-removed", nil), cwBlock("c-live", nil), cwBlock("c-reworded", nil)},
				[]dispatch.DocumentBlock{reworded, cwBlock("c-live", marked)}),
			want: []string{"c-removed", "c-reworded"}},
		{name: "no approved version",
			approval: &CheckApproval{Current: []dispatch.DocumentBlock{reworded}}},
		{name: "no Verification document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UnapprovedChecks(tc.approval); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("UnapprovedChecks = %q, want %q", got, tc.want)
			}
		})
	}
}

var cwFixtures = filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-results")

func TestCloseCheckOfReadsOnlyDispatchsState(t *testing.T) {
	t.Parallel()
	resultsOf := func(t *testing.T, fixture string) (dispatch.IssueResults, []byte) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(cwFixtures, fixture+".json"))
		if err != nil {
			t.Fatalf("read Dispatch's captured answer: %v", err)
		}
		var results dispatch.IssueResults
		if err := json.Unmarshal(raw, &results); err != nil {
			t.Fatalf("decode %s as the client does: %v", fixture, err)
		}
		return results, raw
	}
	read := func(t *testing.T, fixture string) (dispatch.CheckBlock, []byte) {
		t.Helper()
		results, raw := resultsOf(t, fixture)
		if len(results.Checks) != 1 {
			t.Fatalf("%s holds %d checks, want 1", fixture, len(results.Checks))
		}
		return results.Checks[0], raw
	}
	const (
		deciding  = "00000000-0000-4000-8000-000000000002"
		atMerge   = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		laterMain = "2222222222222222222222222222222222222222"
		firstHead = "1111111111111111111111111111111111111111"
	)
	for _, tc := range []struct {
		fixture   string
		answer    string
		state     CheckState
		result    string
		commit    string
		olderPass bool
	}{
		{fixture: "code-pass", answer: dispatch.PassStandsYes, state: CheckStatePass},
		{fixture: "code-fail", answer: dispatch.PassStandsNo, state: CheckStateFail, result: deciding, commit: atMerge},
		{fixture: "code-pass-then-newer-fail", answer: dispatch.PassStandsNo, state: CheckStateFail, result: deciding, commit: laterMain,
			olderPass: true},
		{fixture: "code-pass-and-fail", answer: dispatch.PassStandsUnknown, state: CheckStateUnknown},
		{fixture: "code-no-result", answer: dispatch.PassStandsNo, state: CheckStateNoResult},
		{fixture: "code-no-merge", answer: dispatch.PassStandsNo, state: CheckStateNoResult},
		{fixture: "live-program-not-named", answer: dispatch.PassStandsUnknown, state: CheckStateNoResult},
		{fixture: "live-no-deploy", answer: dispatch.PassStandsUnknown, state: CheckStateNoResult},
		{fixture: "live-deploy-not-merged", answer: dispatch.PassStandsUnknown, state: CheckStateNoResult},
		{fixture: "live-no-result-from-deploy", answer: dispatch.PassStandsUnknown, state: CheckStateNoResult},
		{fixture: "before-merge-at-first-head", answer: dispatch.PassStandsYes, state: CheckStatePass},
		{fixture: "before-merge-fail-at-first-head", answer: dispatch.PassStandsNo, state: CheckStateFail, result: deciding, commit: firstHead},
		{fixture: "before-merge-no-result-at-first-head", answer: dispatch.PassStandsNo, state: CheckStateNoResult},
		{fixture: "before-merge-part-merged-first", answer: dispatch.PassStandsYes, state: CheckStatePass},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			check, raw := read(t, tc.fixture)
			if check.PassStands.Answer != tc.answer {
				t.Fatalf("Dispatch answered %q in %s, want %q", check.PassStands.Answer, tc.fixture, tc.answer)
			}
			want := CheckWait{Check: check.BlockID, State: tc.state, Answer: tc.answer, Reason: check.PassStands.Reason, Result: tc.result,
				Commit: tc.commit}
			if got := CloseCheckOf(check); got != want {
				t.Fatalf("CloseCheckOf(%s) = %+v, want %+v", tc.fixture, got, want)
			}
			if !tc.olderPass {
				return
			}
			var stored struct {
				Checks []struct {
					Results []struct {
						ID        string    `json:"id"`
						Verdict   string    `json:"verdict"`
						CreatedAt time.Time `json:"created_at"`
					} `json:"results"`
				} `json:"checks"`
			}
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatalf("decode the results %s holds: %v", tc.fixture, err)
			}
			var decided, pass *time.Time
			for _, result := range stored.Checks[0].Results {
				switch {
				case result.ID == tc.result:
					decided = &result.CreatedAt
				case result.Verdict == "pass" && (pass == nil || result.CreatedAt.Before(*pass)):
					pass = &result.CreatedAt
				}
			}
			if decided == nil || pass == nil || !pass.Before(*decided) {
				t.Fatalf("%s holds no pass recorded before its deciding result %s: %+v", tc.fixture, tc.result, stored.Checks[0].Results)
			}
		})
	}
	t.Run("an answer with no reason, which the release before gives", func(t *testing.T) {
		check, _ := read(t, "code-fail")
		check.PassStands.Reason, check.PassStands.Results, check.PassStands.Commit = "", nil, ""
		want := CheckWait{Check: check.BlockID, State: CheckStateUnknown, Answer: dispatch.PassStandsNo}
		if got := CloseCheckOf(check); got != want {
			t.Fatalf("CloseCheckOf of an answer with no reason = %+v, want %+v", got, want)
		}
	})
	const (
		linkedMerge = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		elsewhere   = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		issueHead   = "3333333333333333333333333333333333333333"
	)
	noResult := func(check string) CheckWait {
		return CheckWait{Check: check, State: CheckStateNoResult, Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}
	}
	firstMerge := Merge{Number: 101, Head: firstHead, SHA: cwMergeSHA, Base: "main", Repo: cwRepo}
	for _, tc := range []struct {
		name     string
		fixture  string
		atHead   string
		merge    Merge
		ancestry []MergeAncestry
		want     CloseWait
	}{
		{name: "an issue whose only merge is linked: its after_merge check passes and its default_branch check has no result",
			fixture: "code-linked-merge-only", merge: Merge{Number: 9, SHA: linkedMerge, Base: "main", Repo: "acme/tools"},
			want: CloseWait{Checks: []CheckWait{noResult("k5")}}},
		{name: "an issue merged into a branch that landed on the default branch",
			fixture: "default-branch-merged-elsewhere-landed", merge: Merge{Number: 7, SHA: elsewhere, Base: "legion/ACME-0", Repo: cwRepo},
			ancestry: []MergeAncestry{{Repo: cwRepo, Base: "legion/ACME-0", RecordedMerge: elsewhere,
				BasisMerge: "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"}},
			want: CloseWait{Checks: []CheckWait{noResult("k5")}}},
		{name: "an issue merged into a branch that has not landed on the default branch",
			fixture: "default-branch-merged-elsewhere-not-landed", merge: Merge{Number: 7, SHA: elsewhere, Base: "legion/ACME-0", Repo: cwRepo},
			want: CloseWait{Unread: true, Checks: []CheckWait{noResult("k6")}}},
		{name: "a before_merge check whose merged head no subject names, with a second pull request open",
			fixture: "before-merge-second-pull-request-open", merge: firstMerge, want: CloseWait{Unread: true}},
		{name: "that check beside the read at the merged head",
			fixture: "before-merge-second-pull-request-open", atHead: "before-merge-at-first-head", merge: firstMerge},
		{name: "a before_merge check whose merged head holds a fail, read at that head",
			fixture: "before-merge-fail-second-pull-request-open", atHead: "before-merge-fail-at-first-head", merge: firstMerge,
			want: CloseWait{Checks: []CheckWait{{Check: "k1", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: deciding, Commit: firstHead}}}},
		{name: "that fail with no read at the merged head",
			fixture: "before-merge-fail-second-pull-request-open", merge: firstMerge, want: CloseWait{Unread: true}},
		{name: "a before_merge check with no result at its merged head, read at that head",
			fixture: "before-merge-no-result-second-pull-request-open", atHead: "before-merge-no-result-at-first-head", merge: firstMerge,
			want: CloseWait{Checks: []CheckWait{noResult("k1")}}},
		{name: "a part's check whose part merged before the issue's own pull request, the newest merge",
			fixture: "before-merge-part-merged-first", merge: Merge{Number: 2, Head: issueHead, SHA: cwMergeSHA, Base: "main", Repo: "example-org/example-repo"}},
	} {
		t.Run("the close reads: "+tc.name, func(t *testing.T) {
			answer := CheckReadAnswer{MergeAncestry: tc.ancestry}
			answer.Results, _ = resultsOf(t, tc.fixture)
			if tc.atHead != "" {
				atHead, _ := resultsOf(t, tc.atHead)
				answer.AtMergeHead = &atHead
				// An older results payload cannot authorize the supplement, even if
				// the supplemental answer identifies the correct repository.
				older := answer
				older.Results, _ = resultsOf(t, tc.fixture)
				var removed bool
				for i := range older.Results.Checks {
					for j := range older.Results.Checks[i].ComparedWith {
						basis := &older.Results.Checks[i].ComparedWith[j]
						if basis.Merged && basis.Commit == firstHead && basis.PullRequest != nil && *basis.PullRequest == 101 {
							removed = basis.Applicability == dispatch.CheckBasisApplicable
							basis.Applicability = ""
						}
					}
				}
				if !removed {
					t.Fatal("the current fixture must identify the primary merge as applicable")
				}
				old, err := json.Marshal(older)
				if err != nil {
					t.Fatal(err)
				}
				at := cwEntered.Add(time.Minute)
				facts := CloseFacts{Repo: cwRepo, Merge: tc.merge, Entered: cwEntered,
					Read: &CheckRead{Issue: "ACME-1", ReadAt: at, Answer: old, RecordedAt: at}}
				if got := CloseWaitOf(facts); !got.Unread || got.Done() {
					t.Fatalf("an old results payload cannot authorize the supplement: %+v", got)
				}
			}
			encoded, err := json.Marshal(answer)
			if err != nil {
				t.Fatalf("encode the read's answer: %v", err)
			}
			at := cwEntered.Add(time.Minute)
			facts := CloseFacts{Repo: cwRepo, Merge: tc.merge, Entered: cwEntered,
				Read: &CheckRead{Issue: "ACME-1", ReadAt: at, Answer: encoded, RecordedAt: at}}
			if got := CloseWaitOf(facts); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CloseWaitOf(%s) =\n%+v\nwant\n%+v", tc.fixture, got, tc.want)
			}
		})
	}
}

func TestCloseWaitsForAncestryOfAnAfterMergeLanding(t *testing.T) {
	t.Parallel()
	merge := cwMerge()
	merge.Base = "slice/one"
	proof := MergeAncestry{Repo: cwRepo, Base: merge.Base, RecordedMerge: merge.SHA, BasisMerge: cwLaterSHA}
	for _, tc := range []struct {
		name  string
		bases []dispatch.CheckBasis
		proof []MergeAncestry
		done  bool
	}{
		{name: "the branch has not landed"},
		{name: "the landing is not proved", bases: []dispatch.CheckBasis{cwBranch("main", cwLaterSHA)}},
		{name: "a different repository cannot close the issue",
			bases: []dispatch.CheckBasis{cwLinkedBranch(cwLinkedRepo, "main", cwLaterSHA)}, proof: []MergeAncestry{proof}},
		{name: "the landing contains the recorded merge", bases: []dispatch.CheckBasis{cwBranch("main", cwLaterSHA)},
			proof: []MergeAncestry{proof}, done: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer, err := json.Marshal(CheckReadAnswer{
				Results:       cwResults(cwCheck("c-after", dispatch.CheckAfterMerge, cwPass, tc.bases...)),
				MergeAncestry: tc.proof,
			})
			if err != nil {
				t.Fatal(err)
			}
			at := cwEntered.Add(time.Minute)
			facts := CloseFacts{Repo: cwRepo, Merge: merge, Entered: cwEntered,
				Read: &CheckRead{Issue: "ACME-1", ReadAt: at, Answer: answer, RecordedAt: at}}
			if got := CloseWaitOf(facts); got.Done() != tc.done || got.Unread == tc.done {
				t.Fatalf("CloseWaitOf = %+v, want done=%t", got, tc.done)
			}
		})
	}
}

func TestRepositoryApplicabilityUsesRecordedRepositoryMerges(t *testing.T) {
	t.Parallel()
	source := Merge{Number: 9, Repo: cwLinkedRepo, Head: cwOtherHead, SHA: cwEarlierSHA, Base: "source-release", MergedAt: cwEntered.Add(-time.Hour)}
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge(), Merges: []Merge{source},
		Renames: ghrepo.MustRenames(ghrepo.MustRename("acme/old-infra", cwLinkedRepo))}
	check := cwCheck("source", dispatch.CheckAfterMerge, cwPass,
		cwBranch("main", cwMergeSHA), cwLinkedBranch(cwLinkedRepo, "source-release", cwEarlierSHA))
	check.CIRepo = " Acme/Old-Infra.git "
	if basis, counts := facts.AfterMergeBasis(check, nil); !counts || basis.Repo != cwLinkedRepo || basis.MergeCommit != cwEarlierSHA {
		t.Fatalf("the earlier source merge did not select its own branch under its canonical name: %+v, %t", basis, counts)
	}
	check.ComparedWith[1].MergeCommit = cwLaterSHA
	wrong := []MergeAncestry{{Repo: cwRepo, Base: "main", RecordedMerge: cwMergeSHA, BasisMerge: cwLaterSHA}}
	if _, counts := facts.AfterMergeBasis(check, wrong); counts {
		t.Fatal("primary ancestry authorized a different repository's merge")
	}
	right := []MergeAncestry{{Repo: cwLinkedRepo, Base: source.Base, RecordedMerge: source.SHA, BasisMerge: cwLaterSHA}}
	if _, counts := facts.AfterMergeBasis(check, right); !counts {
		t.Fatal("the source's own bound ancestry did not count")
	}
	check.When = dispatch.CheckDefaultBranch
	if _, fresh := facts.checkAtNewestMerge(check, CheckReadAnswer{}); fresh {
		t.Fatal("a source base with a different merge counted as the recorded merge")
	}
	check.ComparedWith[1].Branch = "main"
	if _, fresh := facts.checkAtNewestMerge(check, CheckReadAnswer{}); !fresh {
		t.Fatal("a source default-branch landing was not counted")
	}
	before := cwBeforeMerge("source", cwSubject(cwOtherHead, 9, true, dispatch.PassStandsYes, "", "source-pass"))
	before.CIRepo = check.CIRepo
	before.PassStands.Subjects[0].Basis.Repo = cwLinkedRepo
	if got, fresh := facts.checkAtMergeHead(before, nil); !fresh || got.State != CheckStatePass {
		t.Fatalf("source head proof = %+v, %t", got, fresh)
	}
	before.PassStands.Subjects[0].Basis.Repo = cwRepo
	if _, fresh := facts.checkAtMergeHead(before, nil); fresh {
		t.Fatal("a wrong-repository same-SHA subject counted at close")
	}
	for _, scope := range []string{"acme", "acme/..", "acme/missing"} {
		before.CIRepo, check.CIRepo = scope, scope
		if _, fresh := facts.checkAtMergeHead(before, nil); fresh {
			t.Errorf("scope %q borrowed a primary head", scope)
		}
		if _, fresh := facts.checkAtNewestMerge(check, CheckReadAnswer{}); fresh {
			t.Errorf("scope %q borrowed a primary branch", scope)
		}
	}
	check.CIRepo = cwLinkedRepo
	facts.Merges = nil
	if _, fresh := facts.checkAtNewestMerge(check, CheckReadAnswer{}); fresh {
		t.Fatal("a missing recorded source merge counted")
	}
}
