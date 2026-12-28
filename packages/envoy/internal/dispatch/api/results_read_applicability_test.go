package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWholeIssueResultKeepsItsHeadAfterAnotherCheckNamesTheBranch(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	whole := ciCheckBlock("whole", "")
	if w := uploadVerification(t, rig.handler, rig.issue, whole+"\n"+ciCheckBlock("part", "")); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	recordStored(t, rig.handler, rig.issue, "whole", ciJobHead)
	both := []string{ciJobCommit, ciJobHead}
	read := readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "before adding the selector", checkOf(t, read, "whole"), both, both, "no", "")

	if w := uploadVerification(t, rig.handler, rig.issue, whole+"\n"+ciCheckBlock("part", `branches="`+partRef+`"`)); w.Code != http.StatusCreated {
		t.Fatalf("scope part in verification.md: status %d: %s", w.Code, w.Body)
	}
	read = readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "after adding the selector", checkOf(t, read, "whole"), both, []string{ciJobHead}, "yes", "")
	partHead := []string{ciJobCommit}
	requireBranchCheck(t, "the explicit selector", checkOf(t, read, "part"), partHead, partHead, "no", "")

	if w := uploadVerification(t, rig.handler, rig.issue, whole+"\n"+ciCheckBlock("part", `branches="`+wholeIssueRef+`"`)); w.Code != http.StatusCreated {
		t.Fatalf("move the explicit selector: status %d: %s", w.Code, w.Body)
	}
	read = readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "newly applicable branch needs its own result", checkOf(t, read, "whole"), both, partHead, "no", "")
	requireBranchCheck(t, "moved explicit selector", checkOf(t, read, "part"), []string{ciJobHead}, []string{ciJobHead}, "no", "")
}

func TestWholeIssueResultIncludesTheBranchOfItsOwnCIChecks(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{ciJobRepository: true}, github)
	issue := issueInRepository(t, handler, "ACME", ciJobRepository, "A delivery has its own CI checks")
	rig := headRuleRig{handler: handler, database: database, issue: issue.Key}
	branch := ` branches="` + partRef + `"`
	text := ciCheckBlock("build", ciCheckKept+branch) + "\n" +
		ciCheckBlock("lint", `negative_control="Break lint." ci_check="lint"`+branch) + "\n" +
		ciCheckBlock("whole", "")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)
	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 11823, partRef, ciJobCommit, &merged)
	github.deliver(t, ciJobRepository, ciJobCommit,
		completedRun(51, ciCheckRun, "success"), completedRun(52, "lint", "success"))

	read := readResultsWithApplicability(t, handler, issue.Key)
	head := []string{ciJobCommit}
	requireBranchCheck(t, "CI-scoped delivery", checkOf(t, read, "build"), head, head, "yes", "")
	requireBranchCheck(t, "CI-scoped delivery", checkOf(t, read, "lint"), head, head, "yes", "")
	requireBranchCheck(t, "scoped delivery is visible without being a whole-issue subject", checkOf(t, read, "whole"), head, nil, "no", model.ReasonNoPullRequestOnBranches)
}
