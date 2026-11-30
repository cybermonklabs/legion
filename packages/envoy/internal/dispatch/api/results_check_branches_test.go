package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	partRef       = "legion/ACME-1-p1"
	wholeIssueRef = "legion/ACME-1"
	finalHead     = "3333333333333333333333333333333333333333"
)

func writeBranchCheckHead(t *testing.T, rig headRuleRig, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	head := delivery.PullRequestHead{
		Repo: ciJobRepository, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main",
		IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", ciJobRepository, number),
	}
	if mergedAt != nil {
		head.State, head.MergedAt = "merged", mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, head); err != nil {
		t.Fatalf("store %s head of PR #%d: %v", branch, number, err)
	}
}

func requireBranchCheck(t *testing.T, phase string, check model.CheckBlock, bases, subjects []string, answer, reason string) {
	t.Helper()
	var compared, tested []string
	for _, basis := range check.ComparedWith {
		compared = append(compared, basis.Commit)
	}
	for _, subject := range check.PassStands.Subjects {
		tested = append(tested, subject.Basis.Commit)
	}
	slices.Sort(compared)
	slices.Sort(tested)
	if !slices.Equal(compared, bases) || !slices.Equal(tested, subjects) || check.ComparedNothing != reason ||
		check.PassStands.Answer != answer || check.PassStands.Reason != reason {
		t.Errorf("%s, check %s: compared %v (%q), subjects %v, pass_stands %q (%q); want compared %v (%q), subjects %v, pass_stands %q (%q)",
			phase, check.BlockID, compared, check.ComparedNothing, tested, check.PassStands.Answer, check.PassStands.Reason, bases, reason, subjects, answer, reason)
	}
}

func TestACheckOfAPartIsComparedWithTheHeadsOfItsBranches(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	rig := newHeadRuleRig(t)
	text := ciCheckBlock("part", `branches="`+partRef+`"`) + "\n" + ciCheckBlock("whole", "")
	if w := uploadVerification(t, rig.handler, rig.issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	recordStored(t, rig.handler, rig.issue, "part", ciJobCommit)
	recordStored(t, rig.handler, rig.issue, "whole", ciJobHead)

	partCommits := []string{ciJobCommit}
	wholeBoth := []string{ciJobCommit, ciJobHead}
	read := readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "both pull requests open", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
	requireBranchCheck(t, "both pull requests open", checkOf(t, read, "whole"), nil, nil, "no", model.ReasonNotYetDue)

	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &partMerged)
	read = readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "part merged", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
	requireBranchCheck(t, "part merged", checkOf(t, read, "whole"), wholeBoth, []string{ciJobHead}, "yes", "")

	wholeMerged := partMerged.Add(time.Hour)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, finalHead, &wholeMerged)
	read = readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "both pull requests merged", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
	whole := checkOf(t, read, "whole")
	requireBranchCheck(t, "both pull requests merged", whole, []string{ciJobCommit, finalHead}, []string{finalHead}, "no", "")
	if len(whole.PassStands.Subjects) == 1 && whole.PassStands.Subjects[0].Reason != model.PassSubjectReasonNoResult {
		t.Errorf("whole's final head reason = %q, want no_result", whole.PassStands.Subjects[0].Reason)
	}
}

func TestCheckBranchesSchemaServesNamesAndRefusesInvalidValues(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	rig := newHeadRuleRig(t)
	writeBranchCheckHead(t, rig, 1, wholeIssueRef, ciJobCommit, nil)
	if w := uploadVerification(t, rig.handler, rig.issue, ciCheckBlock("part", `branches="`+partRef+`   release/part"`)); w.Code != http.StatusCreated {
		t.Fatalf("write valid branches: status %d: %s", w.Code, w.Body)
	}
	part := checkOf(t, readResults(t, rig.handler, rig.issue), "part")
	if !slices.Equal(part.Branches, []string{partRef, "release/part"}) {
		t.Errorf("branches = %q, want [%s release/part]", part.Branches, partRef)
	}
	requireBranchCheck(t, "no matching pull request", part, nil, nil, "no", model.ReasonNoPullRequestOnBranches)

	for _, row := range []struct{ value, message string }{
		{"", "branches must name at least one branch"},
		{"   ", "branches must name at least one branch"},
		{partRef + " release/../broken", `invalid Git branch name "release/../broken"`},
		{"@", `invalid Git branch name "@"`},
	} {
		w := uploadVerification(t, rig.handler, rig.issue, ciCheckBlock("part", `branches="`+row.value+`"`))
		expectRefusal(t, fmt.Sprintf("write branches %q", row.value), w, http.StatusBadRequest, "INVALID_CHECK_BRANCHES", row.message)
	}
}

func TestAnIssueWhoseChecksNameNoBranchComparesEachCheckWithEachOpenHead(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	text := ciCheckBlock("first", "") + "\n" + ciCheckBlock("second", "")
	if w := uploadVerification(t, rig.handler, rig.issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	for _, id := range []string{"first", "second"} {
		for _, commit := range []string{ciJobCommit, ciJobHead} {
			recordStored(t, rig.handler, rig.issue, id, commit)
		}
	}
	read := readResults(t, rig.handler, rig.issue)
	both := []string{ciJobCommit, ciJobHead}
	for _, id := range []string{"first", "second"} {
		check := checkOf(t, read, id)
		requireBranchCheck(t, "no checks name a branch", check, both, both, "yes", "")
		for _, subject := range check.PassStands.Subjects {
			if subject.Answer != "yes" || len(subject.Results) != 1 {
				t.Errorf("check %s subject at %s = %q with %v, want yes with one result", id, subject.Basis.Commit, subject.Answer, subject.Results)
			}
		}
	}
}

func TestACheckCIProvesUsesOnlyItsScopedSubjects(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubServed(t, map[string]bool{ciJobRepository: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "ACME", ciJobRepository, "CI checks a part and the work as a whole")
	rig := headRuleRig{handler: handler, database: database, issue: issue.Key}
	text := ciCheckBlock("part", ciCheckKept+` branches="`+partRef+`"`) + "\n" + ciCheckBlock("whole", ciCheckKept)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	github.set(ciJobRepository, ciJobCommit, completedRun(51, ciCheckRun, "success"))
	github.set(ciJobRepository, ciJobHead, completedRun(52, ciCheckRun, "success"))

	read := readResults(t, handler, issue.Key)
	part, whole := checkOf(t, read, "part"), checkOf(t, read, "whole")
	if part.CI == nil || part.CI.Commit != ciJobCommit || len(part.Results) != 1 || part.PassStands.Answer != "yes" {
		t.Errorf("part's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", part.CI, len(part.Results), part.PassStands.Answer, ciJobCommit)
	}
	if whole.CI != nil || len(whole.Results) != 0 || whole.PassStands.Reason != model.ReasonNotYetDue {
		t.Errorf("whole's CI = %+v, %d results, reason %q; want no CI or result and not_yet_due", whole.CI, len(whole.Results), whole.PassStands.Reason)
	}
	if got := github.requests(ciJobRepository, ciJobHead); got != 0 {
		t.Errorf("GitHub reads at the whole issue's head = %d, want none", got)
	}

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &merged)
	read = readResults(t, handler, issue.Key)
	for id, commit := range map[string]string{"part": ciJobCommit, "whole": ciJobHead} {
		check := checkOf(t, read, id)
		if check.CI == nil || check.CI.Commit != commit || len(check.Results) != 1 || check.PassStands.Answer != "yes" {
			t.Errorf("after the part merged, %s's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", id, check.CI, len(check.Results), check.PassStands.Answer, commit)
		}
	}
}
