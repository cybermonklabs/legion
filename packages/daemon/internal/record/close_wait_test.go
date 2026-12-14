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

// The commits the close's facts name: the issue's newest merge (cwMergeSHA, the merge commit of
// pull request 7, whose final reviewed head is cwMergeHead), an earlier merge of the same issue,
// the merge commit of the pull request that landed an integration branch on main, the head of
// another pull request of the issue that is still open, the head of a part, pull request 8 on
// cwPartBranch, and a later merge on main whose history holds the newest merge (cwLaterSHA, the
// merge commit of an independent repair whose final head is cwRepairHead).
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

// cwEntered is the issue's newest entry into verifying: a read counts only after it.
var cwEntered = time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)

// cwMerge is the issue's newest merge: its pull request 7 merged into main of its own repository.
func cwMerge() Merge {
	return Merge{Number: 7, Head: cwMergeHead, SHA: cwMergeSHA, Base: "main", Repo: cwRepo, MergedAt: cwEntered}
}

// cwBranch is a branch basis of the issue's own repository, as Dispatch names one: with the merge
// commit it holds of the issue's work there, "" for none.
func cwBranch(branch, mergeCommit string) dispatch.CheckBasis {
	return dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: branch, MergeCommit: mergeCommit}
}

// cwLinkedBranch is a branch basis of a repository the issue links a pull request in.
func cwLinkedBranch(repo, branch, mergeCommit string) dispatch.CheckBasis {
	basis := cwBranch(branch, mergeCommit)
	basis.Repo = repo
	return basis
}

// cwStands is Dispatch's answer for a check: a fail and a pass and fail name their deciding
// results newest first, and every answer that names results names their commit.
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

// cwCheck is one check of the issue's Verification document as the results read answers it.
func cwCheck(id, when string, stands dispatch.PassStands, bases ...dispatch.CheckBasis) dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: id, ArtifactID: cwArtifact, When: when, ComparedWith: bases, PassStands: stands}
}

// cwAfterMerge is an after_merge check compared with main at the newest merge.
func cwAfterMerge(id string, stands dispatch.PassStands) dispatch.CheckBlock {
	return cwCheck(id, dispatch.CheckAfterMerge, stands, cwBranch("main", cwMergeSHA))
}

// cwBeforeMerge is a before_merge check with one subject for each head it names, each with the
// answer the check has there.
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

// cwSubject is a before_merge check's state at the head of pull request number.
func cwSubject(head string, number int, merged bool, answer, reason string, results ...string) dispatch.PassStandsSubject {
	return dispatch.PassStandsSubject{
		Basis:  dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: head, PullRequest: &number, Merged: merged},
		Answer: answer, Reason: reason, Results: results,
	}
}

// cwPart is a before_merge check of a part, which names the branch cwPartBranch, with one subject
// for each head of a pull request on it, as cwBeforeMerge builds them. With no subject, it is
// Dispatch's answer where no pull request is on that branch: no, for no_pull_request_on_branches.
func cwPart(id string, subjects ...dispatch.PassStandsSubject) dispatch.CheckBlock {
	check := cwBeforeMerge(id, subjects...)
	check.Branches = []string{cwPartBranch}
	if len(subjects) == 0 {
		check.ComparedNothing = dispatch.PassStandsReasonNoPullRequestOnBranches
		check.PassStands = cwStands(dispatch.PassStandsNo, dispatch.PassStandsReasonNoPullRequestOnBranches)
	}
	return check
}

// cwAtHead is the results read at the newest merge's final head (?at=), holding check as
// Dispatch answers it there: compared with that head alone, with the answer stands.
func cwAtHead(id string, stands dispatch.PassStands) *dispatch.IssueResults {
	results := cwResults(cwCheck(id, dispatch.CheckBeforeMerge, stands,
		dispatch.CheckBasis{Kind: dispatch.CheckBasisNamed, Commit: cwMergeHead}))
	return &results
}

// cwResults is the results read of the issue's Verification document, holding checks.
func cwResults(checks ...dispatch.CheckBlock) dispatch.IssueResults {
	return dispatch.IssueResults{Issue: "ACME-1", VerificationArtifactID: cwArtifact, Checks: checks}
}

// cwProduction is the issue's production check of generation, opened for the merge mergeSHA, open
// after a pending report where outcome is "", and closed with outcome otherwise.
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

// cwBlock is one check block of a version of the Verification document, as Dispatch reads its
// blocks from that version's text: its attributes are the four every check here writes, beside
// marks, the attributes subject and program the version gives it.
func cwBlock(id string, marks map[string]string) dispatch.DocumentBlock {
	attributes := map[string]string{"serves": "dispatch://ACME-1/spec#b-r-close", "surface": "api", "run": "go test ./...", "when": "after_merge"}
	for name, value := range marks {
		attributes[name] = value
	}
	return dispatch.DocumentBlock{ID: id, Type: "check", Attributes: attributes, Text: "The widget closes when its checks pass.\n"}
}

// cwApproval is the Verification document approved at version 3 holding approved, whose latest
// version holds current.
func cwApproval(approved, current []dispatch.DocumentBlock) *CheckApproval {
	return &CheckApproval{Version: 3, Approved: approved, Current: current, GrammarRead: true}
}

// TestCloseWaitOfEachCase holds the one predicate of an issue's close to each case the plan
// names: a row is the facts the workflow reads in one transaction, and the wait they give. A read
// counts only after the issue's newest entry into verifying, and each check only where the read
// holds the newest merge for its class. Every row's answer is in Dispatch's shape, as the
// client's types decode it, and stored as the close read keeps it. The close is done exactly where
// the wait lists nothing.
func TestCloseWaitOfEachCase(t *testing.T) {
	read := func(answer CheckReadAnswer) *CheckRead {
		t.Helper()
		encoded, err := json.Marshal(answer)
		if err != nil {
			t.Fatalf("encode the read's answer: %v", err)
		}
		at := cwEntered.Add(time.Minute)
		return &CheckRead{Issue: "ACME-1", Generation: cwGeneration, ReadAt: at, Answer: encoded, RecordedAt: at.Add(time.Second)}
	}
	// passing is facts on which the issue closes: a read after its entry into verifying of checks
	// that each pass at its newest merge, and its production check of its generation recorded
	// for that merge.
	passing := func(answer CheckReadAnswer) CloseFacts {
		return CloseFacts{Repo: cwRepo, Merge: cwMerge(), Entered: cwEntered, Read: read(answer), Generation: cwGeneration,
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
	// approved reads the current document's check c-after with the marks current, the approved
	// version holding it with the marks approved.
	approved := func(approvedMarks, currentMarks map[string]string) CloseFacts {
		check := cwAfterMerge("c-after", cwPass)
		check.Subject, check.Program = currentMarks["subject"], currentMarks["program"]
		return passing(CheckReadAnswer{Results: cwResults(check),
			Approval: cwApproval([]dispatch.DocumentBlock{cwBlock("c-after", approvedMarks)}, []dispatch.DocumentBlock{cwBlock("c-after", currentMarks)})})
	}
	// planted is facts whose stored answer also holds value under key. It writes the key into the
	// answer's raw JSON, as the stored read keeps it, so a row needs no Go field for the key.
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
	// summarized is answer beside an architect's handoff summary "done" in the issue's log, which
	// the stored read carries as one more key no reader of the close takes.
	summarized := func(answer CheckReadAnswer) CloseFacts {
		return planted(passing(answer), "log", []map[string]string{{"kind": "handoff", "role": "architect", "summary": "done"}})
	}
	withdrawn, merged := cwEntered.Add(10*time.Minute), cwEntered.Add(20*time.Minute)
	linkedMerge := cwMerge()
	linkedMerge.Repo = cwLinkedRepo
	stackedMerge := cwMerge()
	stackedMerge.Base = "release"
	// live is an after_merge check of production that names no program, where Dispatch holds the
	// current deploy of more than one program in the issue's repository.
	live := cwAfterMerge("c-live", cwStands(dispatch.PassStandsUnknown, dispatch.PassStandsReasonProgramNotNamed))
	live.Subject = dispatch.CheckSubjectProduction
	deferred := cwCheck("c-whole", dispatch.CheckBeforeMerge, cwStands(dispatch.PassStandsNo, dispatch.PassStandsReasonNotYetDue))
	deferred.ComparedNothing = dispatch.PassStandsReasonNotYetDue
	// Another check's repository scope can be due while c-whole's scope still has an open part.
	// Its diagnostic read answers both checks at one commit, where Dispatch ignores deferral.
	atHeadWithDeferred := cwAtHead("c-before", cwPass)
	atHeadWithDeferred.Checks = append(atHeadWithDeferred.Checks, cwAtHead("c-whole", cwPass).Checks...)
	// ancestry is one proof that the close read stores under the answer's key merge_ancestry: a
	// directed comparison in repo found that basisMerge, a merge on the base branch base, holds
	// recordedMerge in its history.
	ancestry := func(repo, base, recordedMerge, basisMerge string) map[string]any {
		return map[string]any{"repo": repo, "base": base, "recorded_merge": recordedMerge, "basis_merge": basisMerge}
	}
	// proved is answer as passing reads it, with proofs under merge_ancestry. A row writes each
	// proof as raw JSON, so it names no field of the answer's type.
	proved := func(answer CheckReadAnswer, proofs ...map[string]any) CloseFacts {
		return planted(passing(answer), "merge_ancestry", proofs)
	}
	// bound is the proof that the later merge holds the newest merge, bound to the newest merge's
	// repository and base branch, its commit and the later merge commit.
	bound := ancestry(cwRepo, "main", cwMergeSHA, cwLaterSHA)
	// afterLater is an after_merge check compared with main at the later merge.
	afterLater := func(id string, stands dispatch.PassStands) dispatch.CheckBlock {
		return cwCheck(id, dispatch.CheckAfterMerge, stands, cwBranch("main", cwLaterSHA))
	}
	// repaired is a read whose before_merge check has one subject: the final head of the
	// independent repair, where the check passes. Its read at the newest merge's own final head
	// (atPrimaryHead) holds no result for the check.
	atPrimaryHead := cwResults(cwCheck("c-before", dispatch.CheckBeforeMerge, cwNoResult, dispatch.CheckBasis{Kind: dispatch.CheckBasisNamed, Commit: cwMergeHead}))
	repaired := CheckReadAnswer{Results: cwResults(cwBeforeMerge("c-before", cwSubject(cwRepairHead, 12, true, dispatch.PassStandsYes, "", "r-repair"))),
		AtMergeHead: &atPrimaryHead}
	// unconfirmed is check as Dispatch answers it where its read could not learn which pull
	// requests carry a result's commit: the pass is not known for read_failed, whatever each
	// subject's own state, since the pull request the read missed may be a head of the check.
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
			}),
			want: CloseWait{Production: ProductionAwaitingChange, OpenChange: true}},
		{name: "row 33: a check of generation 0 recorded at the newest merge, on an issue of generation 2",
			facts: with(passing(allPass), withProduction(cwProduction(0, cwMergeSHA, CheckRecorded))),
			want:  CloseWait{Production: ProductionOpening}},
		// The kind is written as its text, so the row needs no name of the record's to compile.
		{name: "row 34: one open request for new work, listed apart from the defects",
			facts: with(passing(allPass), func(f *CloseFacts) {
				f.Defects = []Defect{{ID: 44, Issue: "ACME-1", Generation: cwGeneration, Kind: DefectKind("request"),
					Text: "Reopened after an early close: the export drops its header", Role: "person", ReportedAt: cwEntered}}
			}),
			want: CloseWait{Requests: []string{"44"}}},
		// A part's check names its branch, so Dispatch compares it only with the heads of pull
		// requests on that branch: the head of the newest merge, of another pull request, is no
		// subject of it, and a read at that head, which ignores branches, does not decide it. Once
		// its part has merged it reads as its state at the part's final head, as Dispatch gives that
		// subject: a fail there is a fail with its deciding result and that head, and an unknown
		// keeps the subject's reason, which Dispatch's answer for the check leaves out.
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
		{name: "a check that names no branch, whose one subject merged at another head with a pass, with no read at the merge's head",
			facts: passing(oneCheck(cwBeforeMerge("c-before", cwSubject(cwOtherHead, 9, true, dispatch.PassStandsYes, "", "r-other")))),
			want:  CloseWait{Unread: true}},
		{name: "a whole-issue check that is not yet due keeps its wait reason without a diagnostic read",
			facts: passing(oneCheck(deferred)),
			want: CloseWait{Checks: []CheckWait{{Check: "c-whole", State: CheckStateUnknown, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNotYetDue}}}},
		{name: "another check's passing diagnostic read cannot decide a whole-issue check that is not yet due",
			facts: passing(CheckReadAnswer{Results: cwResults(deferred,
				cwBeforeMerge("c-before", cwSubject(cwOtherHead, 9, false, dispatch.PassStandsYes, "", "r-other"))),
				AtMergeHead: atHeadWithDeferred}),
			want: CloseWait{Checks: []CheckWait{{Check: "c-whole", State: CheckStateUnknown, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNotYetDue}}}},
		// Each row from C01 on holds the close to a basis that can name a later merge on the newest
		// merge's base branch. An after_merge check counts at such a basis only where the stored
		// answer holds a proof under merge_ancestry that binds the newest merge's repository, base
		// branch and commit to the basis's merge commit. A basis at the newest merge needs no proof,
		// and a check of another class takes none.
		//
		// C01: the basis names the newest merge, and the read holds no proof. The check counts.
		{name: "C01_exact_merge_without_proof", facts: passing(oneCheck(cwAfterMerge("c-after", cwPass)))},
		// C02: the basis of c-after names the repository and the merge commit in capitals, and it
		// counts. The basis of c-branch names the base branch Main, which is not main, so no basis of
		// that check is on the merge's base branch.
		{name: "C02_repository_and_sha_case_preserved",
			facts: passing(CheckReadAnswer{Results: cwResults(
				cwCheck("c-after", dispatch.CheckAfterMerge, cwFail, cwLinkedBranch(strings.ToUpper(cwRepo), "main", strings.ToUpper(cwMergeSHA))),
				cwCheck("c-branch", dispatch.CheckAfterMerge, cwPass, cwBranch("Main", cwMergeSHA)),
			)}),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "r-fail", Commit: cwMergeSHA}}, Unread: true}},
		// C03: a basis that names no repository is of the issue's own, which is the merge's. The
		// close reads the first basis of that repository on main. The basis of c-after counts at the
		// newest merge, after a basis of another repository. The basis of c-hidden names an earlier
		// merge with no proof, so that check does not count, although a later basis of the issue's
		// repository holds the bound proof.
		{name: "C03_omitted_basis_repository_fallback",
			facts: proved(CheckReadAnswer{Results: cwResults(
				cwCheck("c-after", dispatch.CheckAfterMerge, cwFail, cwLinkedBranch(cwLinkedRepo, "main", cwEarlierSHA), cwBranch("main", cwMergeSHA)),
				cwCheck("c-hidden", dispatch.CheckAfterMerge, cwPass, cwBranch("main", cwEarlierSHA), cwLinkedBranch(cwRepo, "main", cwLaterSHA)),
			)}, bound),
			want: CloseWait{Checks: []CheckWait{{Check: "c-after", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "r-fail", Commit: cwMergeSHA}}, Unread: true}},
		// C05: the basis names the later merge, and the bound proof says that it holds the newest
		// merge. The check counts with Dispatch's pass. The production check of the newest merge
		// still meets the production term, so the close waits for nothing.
		{name: "C05_proved_later_basis_counts", facts: proved(oneCheck(afterLater("c-after", cwPass)), bound)},
		// C13: a read stored with no proof, whose basis names the later merge. The check does not
		// count.
		{name: "C13_old_answer_without_proof", facts: passing(oneCheck(afterLater("c-after", cwPass))), want: CloseWait{Unread: true}},
		// C14: two entries that bind nothing. One says ahead and contains with none of the four
		// fields, and one has each of the four fields empty.
		{name: "C14_unbound_proof",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), map[string]any{"status": "ahead", "contains": true}, ancestry("", "", "", "")),
			want:  CloseWait{Unread: true}},
		// C15: a proof of another repository than the newest merge's.
		{name: "C15_proof_repository_mismatch",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwLinkedRepo, "main", cwMergeSHA, cwLaterSHA)),
			want:  CloseWait{Unread: true}},
		// C16: a proof of another base branch, and a proof of the base branch Main. A branch is the
		// same branch only where its name is the same.
		{name: "C16_proof_base_mismatch",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "release", cwMergeSHA, cwLaterSHA), ancestry(cwRepo, "Main", cwMergeSHA, cwLaterSHA)),
			want:  CloseWait{Unread: true}},
		// C17: a proof made for an earlier merge of the issue, not for its newest merge.
		{name: "C17_proof_recorded_merge_mismatch",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "main", cwEarlierSHA, cwLaterSHA)),
			want:  CloseWait{Unread: true}},
		// C18: a proof of another basis merge, and the bound pair in reverse, which says that the
		// newest merge holds the later merge.
		{name: "C18_proof_basis_merge_mismatch",
			facts: proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "main", cwMergeSHA, cwLandingSHA), ancestry(cwRepo, "main", cwLaterSHA, cwMergeSHA)),
			want:  CloseWait{Unread: true}},
		// C19: the record knows no repository of the newest merge, so no basis is of it. A proof of
		// no repository and the bound proof do not change that.
		{name: "C19_recorded_repository_absent",
			facts: with(proved(oneCheck(afterLater("c-after", cwPass)), ancestry("", "main", cwMergeSHA, cwLaterSHA), bound),
				func(f *CloseFacts) { f.Merge.Repo = "" }),
			want: CloseWait{Unread: true}},
		// C20: the record knows no base branch of the newest merge. A proof of no base branch and the
		// bound proof do not change that.
		{name: "C20_recorded_base_absent",
			facts: with(proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "", cwMergeSHA, cwLaterSHA), bound),
				func(f *CloseFacts) { f.Merge.Base = "" }),
			want: CloseWait{Unread: true}},
		// C21: the record knows no commit of the newest merge. A proof of no recorded merge and the
		// bound proof do not change that. Production checking is off, so the wait shows the read
		// alone: no production check is of a merge whose commit is unknown.
		{name: "C21_recorded_merge_absent",
			facts: with(proved(oneCheck(afterLater("c-after", cwPass)), ancestry(cwRepo, "main", "", cwLaterSHA), bound),
				func(f *CloseFacts) { f.Merge.SHA, f.ProductionOn = "", false }),
			want: CloseWait{Unread: true}},
		// C22: the first basis on main names no merge commit, so the check is not fresh yet. A later
		// basis at the newest merge does not count in its place, and a proof whose basis merge is
		// also empty does not either.
		{name: "C22_basis_merge_absent",
			facts: proved(oneCheck(cwCheck("c-after", dispatch.CheckAfterMerge, cwPass, cwBranch("main", ""), cwBranch("main", cwMergeSHA))),
				ancestry(cwRepo, "main", cwMergeSHA, "")),
			want: CloseWait{Unread: true}},
		// C24: the passing subject is the final head of the independent repair, not the newest
		// merge's own final head. The close takes the read at the newest merge's head, where the
		// check has no result. The bound proof of the repair's merge does not change a before_merge
		// check.
		{name: "C24_repair_head_does_not_replace_primary_head", facts: proved(repaired, bound),
			want: CloseWait{Checks: []CheckWait{{Check: "c-before", State: CheckStateNoResult, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoResult}}}},
		// C25: a default_branch check whose basis on main names the later merge. The bound proof is
		// for after_merge checks alone, so the check does not count.
		{name: "C25_default_branch_not_authorized_by_ancestry",
			facts: proved(oneCheck(cwCheck("c-trunk", dispatch.CheckDefaultBranch, cwPass, cwBranch("main", cwLaterSHA))), bound),
			want:  CloseWait{Unread: true}},
		// C26: the basis of c-after names the newest merge, and Dispatch could not place the check's
		// newest result. The close lists Dispatch's unknown state for it. The basis of c-later names
		// the later merge with no proof. The close lists no state for that check, and the read is
		// unread.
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
		{name: "proved later basis does not override ordinary-read deferral",
			facts: proved(CheckReadAnswer{Results: cwResults(afterLater("c-after", cwPass), deferred),
				AtMergeHead: cwAtHead("c-whole", cwPass)}, bound),
			want: CloseWait{Checks: []CheckWait{{Check: "c-whole", State: CheckStateUnknown, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNotYetDue}}}},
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

// TestUnapprovedChecksNamesEachRemovedOrRewordedCheck holds the approved-set test to the ids it
// names, which the stored wait lists: each check block of the approved version that the current
// version removed or reworded, in the approved version's order. A block that only gained subject
// and/or program where the approved block lacked that mark is the approved check and is not named.
// Its text, other attributes and each mark held at approval must stay unchanged. No approval names
// a check added after it. With no approved version, nothing is named.
func TestUnapprovedChecksNamesEachRemovedOrRewordedCheck(t *testing.T) {
	reworded := cwBlock("c-reworded", nil)
	reworded.Text = "The widget closes when its checks pass and its post is up.\n"
	marked := map[string]string{"subject": dispatch.CheckSubjectProduction, "program": "dispatch"}
	dollars := func(math bool, marks map[string]string) dispatch.DocumentBlock {
		block := cwBlock("c-dollars", marks)
		block.Text, block.Math = "$x$", math
		return block
	}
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
		{name: "equal dollar bytes changed from text to math",
			approval: cwApproval([]dispatch.DocumentBlock{dollars(false, nil)}, []dispatch.DocumentBlock{dollars(true, nil)}),
			want:     []string{"c-dollars"}},
		{name: "equal dollar bytes changed from math to text",
			approval: cwApproval([]dispatch.DocumentBlock{dollars(true, nil)}, []dispatch.DocumentBlock{dollars(false, nil)}),
			want:     []string{"c-dollars"}},
		{name: "a grammar change still needs approval when subject and program were added",
			approval: cwApproval([]dispatch.DocumentBlock{dollars(false, nil)}, []dispatch.DocumentBlock{dollars(true, marked)}),
			want:     []string{"c-dollars"}},
		{name: "same effective math grammar",
			approval: cwApproval([]dispatch.DocumentBlock{dollars(true, nil)}, []dispatch.DocumentBlock{dollars(true, nil)})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UnapprovedChecks(tc.approval); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("UnapprovedChecks = %q, want %q", got, tc.want)
			}
		})
	}
}

// A close-read answer keeps block grammar through JSON. Missing provenance in old JSON does not
// turn dollar text into base text or label it changed: the close waits for a refreshed read.
func TestApprovalGrammarSurvivesJSONAndLegacyDollarSnapshotsAreRefreshed(t *testing.T) {
	block := cwBlock("c-dollar", nil)
	block.Text, block.Math = "$x$", true
	for _, row := range []struct {
		name     string
		json     string
		approval *CheckApproval
		unread   bool
	}{
		{"new snapshot", "", cwApproval([]dispatch.DocumentBlock{block}, []dispatch.DocumentBlock{block}), false},
		{"legacy dollar text", `{"version":3,"approved":[{"ID":"c-dollar","Type":"check","Text":"$x$"}],"current":[{"ID":"c-dollar","Type":"check","Text":"$x$"}]}`, nil, true},
		{"legacy dollar-free text", `{"version":3,"approved":[{"ID":"c","Type":"check","Text":"Build it."}],"current":[{"ID":"c","Type":"check","Text":"Build it."}]}`, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			approval := row.approval
			if row.json != "" {
				approval = new(CheckApproval)
				if err := json.Unmarshal([]byte(row.json), approval); err != nil {
					t.Fatal(err)
				}
			}
			answer := CheckReadAnswer{Results: cwResults(cwAfterMerge("c-dollar", cwPass)), Approval: approval}
			encoded, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			var decoded CheckReadAnswer
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decoded.Approval, approval) {
				t.Fatalf("approval after JSON = %+v, want %+v", decoded.Approval, approval)
			}
			if row.approval != nil && (!decoded.Approval.Current[0].Math || !decoded.Approval.GrammarRead) {
				t.Fatalf("JSON erased the math reading: %s", encoded)
			}
			wait := CloseWaitOf(CloseFacts{Repo: cwRepo, Merge: cwMerge(), Entered: cwEntered,
				Read: &CheckRead{ReadAt: cwEntered.Add(time.Minute), Answer: encoded}})
			if wait.Unread != row.unread || wait.Unapproved {
				t.Fatalf("close wait = %+v, want unread=%t and no automatic changed-check label", wait, row.unread)
			}
		})
	}
}

// cwFixtures is the directory of Dispatch's answers of the results read, each captured from a real
// Dispatch of the branch by TestTheResultsReadOfEachCodeState, TestTheResultsReadOfEachLiveState or
// TestTheResultsReadOfAPartMergedFirst (packages/envoy/internal/dispatch/api).
var cwFixtures = filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-results")

// TestCloseCheckOfReadsOnlyDispatchsState holds the one mapping of a check's state to each answer
// Dispatch gives, read from Dispatch's own captured answers through the client's types. Each
// fixture holds one check, and the close's state of it is the one D4 names. The state keeps
// Dispatch's answer and reason as Dispatch gave them, and a fail names its deciding result and its
// commit. A pass followed by a newer fail is Dispatch's fail, whatever older pass the check's
// results hold. An answer with no reason, which a Dispatch of the release before gives, is unknown.
// The captured answers of the freshness cases are read by the predicate as Dispatch gave them: a
// merge only in a linked repository, an issue merged into a branch that did or did not land on the
// default branch, a before_merge check whose merged head no subject names, beside Dispatch's read
// at that head of a pass, a fail and no result there, and a part's check, which names its branch,
// whose part merged before the issue's own pull request, read by Dispatch's answer at the part's
// final head. The fail there is a fail with its deciding result and that head, the one state that
// starts the next change.
func TestCloseCheckOfReadsOnlyDispatchsState(t *testing.T) {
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
		fixture string
		answer  string
		state   CheckState
		result  string
		commit  string
		// olderPass says that the check's own results hold a pass recorded before the deciding
		// result, which Dispatch's answer, not the list of results, decides.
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
		// issueHead is the final head of the issue's own pull request, which merged after its part.
		issueHead = "3333333333333333333333333333333333333333"
	)
	noResult := func(check string) CheckWait {
		return CheckWait{Check: check, State: CheckStateNoResult, Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}
	}
	firstMerge := Merge{Number: 101, Head: firstHead, SHA: cwMergeSHA, Base: "main", Repo: cwRepo}
	for _, tc := range []struct {
		name    string
		fixture string
		// atHead is the fixture of the read at the merge's final head, "" for none.
		atHead string
		merge  Merge
		want   CloseWait
	}{
		{name: "an issue whose only merge is linked: its after_merge check passes and its default_branch check has no result",
			fixture: "code-linked-merge-only", merge: Merge{Number: 9, SHA: linkedMerge, Base: "main", Repo: "acme/tools"},
			want: CloseWait{Checks: []CheckWait{noResult("k5")}}},
		{name: "an issue merged into a branch that landed on the default branch",
			fixture: "default-branch-merged-elsewhere-landed", merge: Merge{Number: 7, SHA: elsewhere, Base: "legion/ACME-0", Repo: cwRepo},
			want: CloseWait{Checks: []CheckWait{noResult("k5")}}},
		{name: "an issue merged into a branch that has not landed on the default branch",
			fixture: "default-branch-merged-elsewhere-not-landed", merge: Merge{Number: 7, SHA: elsewhere, Base: "legion/ACME-0", Repo: cwRepo},
			want: CloseWait{Checks: []CheckWait{noResult("k5"), noResult("k6")}}},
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
			var answer CheckReadAnswer
			answer.Results, _ = resultsOf(t, tc.fixture)
			if tc.atHead != "" {
				atHead, _ := resultsOf(t, tc.atHead)
				answer.AtMergeHead = &atHead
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

// Repository identity uses the deployment's rename pairs and gh's existing normalization.
// Missing or malformed scope cannot borrow the primary's head, merge or ancestry.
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
	// A later containing basis must carry ancestry of the selected source merge, not primary.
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
	// A different default branch uses Dispatch's containing-landing rule.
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

func TestRepositoryScopedBranchChecksKeepTheirOwnSubjects(t *testing.T) {
	t.Parallel()
	source := Merge{Number: 9, Repo: cwLinkedRepo, Head: cwOtherHead, SHA: cwEarlierSHA, Base: "source-release", MergedAt: cwEntered.Add(-time.Hour)}
	for _, tc := range []struct {
		name, repo, head, answer, reason string
		merged                           bool
		want                             CloseWait
	}{
		{name: "an open matching part at the source merge head", repo: cwLinkedRepo, head: cwOtherHead,
			answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "the final matching merge before another source branch merged", repo: cwLinkedRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes},
		{name: "a failed final matching merge keeps its deciding result", repo: cwLinkedRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsNo, reason: dispatch.PassStandsReasonFail,
			want: CloseWait{Checks: []CheckWait{{Check: "source-part", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "part-result", Commit: cwPartHead}}}},
		{name: "a foreign subject at the identical source SHA", repo: cwRepo, head: cwOtherHead,
			merged: true, answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "a foreign subject at another SHA", repo: cwRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "a final matching subject under its old repository name", repo: "acme/old-infra", head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := cwSubject(tc.head, 8, tc.merged, tc.answer, tc.reason, "part-result")
			subject.Basis.Repo = tc.repo
			check := cwPart("source-part", subject)
			check.CIRepo = " Acme/Old-Infra.git "
			encoded, err := json.Marshal(CheckReadAnswer{
				Results: cwResults(check), AtMergeHead: cwAtHead("source-part", cwPass),
			})
			if err != nil {
				t.Fatal(err)
			}
			facts := CloseFacts{Repo: cwRepo, Merge: cwMerge(), Merges: []Merge{source}, Entered: cwEntered,
				Renames: ghrepo.MustRenames(ghrepo.MustRename("acme/old-infra", cwLinkedRepo)),
				Read:    &CheckRead{ReadAt: cwEntered.Add(time.Minute), Answer: encoded}}
			if got := CloseWaitOf(facts); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CloseWaitOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}
