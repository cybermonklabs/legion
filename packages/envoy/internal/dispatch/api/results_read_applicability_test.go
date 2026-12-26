package api

import (
	"net/http"
	"testing"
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
	both := []string{ciJobCommit, ciJobHead}
	read := readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "before adding the selector", checkOf(t, read, "whole"), both, both, "no", "")

	if w := uploadVerification(t, rig.handler, rig.issue, whole+"\n"+ciCheckBlock("part", `branches="`+partRef+`"`)); w.Code != http.StatusCreated {
		t.Fatalf("scope part in verification.md: status %d: %s", w.Code, w.Body)
	}
	read = readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "after adding the selector", checkOf(t, read, "whole"), both, both, "no", "")
	partHead := []string{ciJobCommit}
	requireBranchCheck(t, "the explicit selector", checkOf(t, read, "part"), partHead, partHead, "no", "")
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
	writeBranchCheckHead(t, rig, 11823, partRef, ciJobCommit, nil)
	github.deliver(t, ciJobRepository, ciJobCommit,
		completedRun(51, ciCheckRun, "success"), completedRun(52, "lint", "success"))

	read := readResults(t, handler, issue.Key)
	head := []string{ciJobCommit}
	requireBranchCheck(t, "CI-scoped delivery", checkOf(t, read, "build"), head, head, "yes", "")
	requireBranchCheck(t, "CI-scoped delivery", checkOf(t, read, "lint"), head, head, "yes", "")
	requireBranchCheck(t, "CI-scoped delivery", checkOf(t, read, "whole"), head, head, "no", "")
}
