//go:build testhooks

package api

import (
	"net/http"
	"testing"
	"time"
)

// TestTheResultsReadOfAPartMergedFirst holds the fixture before-merge-part-merged-first to this
// Dispatch's own answer, as TestTheResultsReadOfEachCodeState holds its fixtures, and
// -update-results-fixtures writes it instead, as it writes theirs. It is an issue whose part, #1
// on partRef, which its one check names, merged at ciJobCommit with a pass there, and whose own
// pull request, #2 on wholeIssueRef, merged after it at finalHead. The check is compared with the
// part's final head alone, and its pass stands there, since a check that names branches is compared
// only with the heads of pull requests on them: the head of the issue's newest merge, #2's, is no
// subject of it.
func TestTheResultsReadOfAPartMergedFirst(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	rig := newHeadRuleRig(t)
	restore := useTheNextReleasesManifest(t)
	if w := uploadVerification(t, rig.handler, rig.issue, ciCheckBlock("part", `branches="`+partRef+`"`)); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	restore()
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	recordStored(t, rig.handler, rig.issue, "part", ciJobCommit)
	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &partMerged)
	wholeMerged := partMerged.Add(time.Hour)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, finalHead, &wholeMerged)
	holdResultsFixture(t, "before-merge-part-merged-first", wantResultsAnswer(t, rig.handler, rig.issue, "", "part", "yes", ""))
}
