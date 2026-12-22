package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A next change clears the merged and closed pull requests of the generation before it, linked
// ones included (record.Store.ClearChangeGeneration), as a new generation's clear does, so it reads
// each link again as that clear does (rereadLinks): the read the clear queues records nothing of a
// pull request that merged or closed before it and marks the link, which then holds nothing of the
// change's close (dispatch://INFRA-5910 D3 and D4; decision
// dispatch://INFRA-5910/comment/0cf9c8da-31ab-45e9-bebe-ae6472b85c84: what a clear deletes does not
// come back). LEGION-208 links acme/deploy#6990, which GitHub merges, and then its own #42 merges:
// it enters verifying. A check fails, so its next change starts, and that start deletes the merged
// rows of #42 and #6990. The read of #6990's link that the start queues finds it merged: nothing is
// recorded, and the change's own #44 merging enters verifying again, held by nothing.
//
// The fault it catches: a next change that clears the linked merged row and queues no read of its
// link, under which the link counts as a read still owed (setHolds) that nothing ever makes, and
// the change's merge leaves the issue in merging until a restart's boot reads the link and records
// the deleted merge again.
func TestANextChangeReadsEachLinkItsClearDeletedTheRowOf(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.fact(linksOf(waitRoot, 2, "retro", deployLink))
	rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+waitRoot))
	linked := deployMerged
	linked.MergedAt = waitMergedAt.Add(-30 * time.Minute)
	rig.fact(linked)
	rig.mergeRoot()
	if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Merge.Number != waitRootNumber {
		t.Fatalf("premise: after the merges of %s and #42 %s stands in %s at the merge of #%d, want verifying at #42's, made last", linkedPR, waitRoot, got.Phase, got.Merge.Number)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	if pr := storedPullRequest(t, rig.pool, deployLink.Repo, deployLink.Number); pr != nil {
		t.Fatalf("premise: after the next change's start %s is %+v, want its row deleted with the generation before", linkedPR, pr)
	}

	var cleared *record.PullRequestLinkRead
	for _, row := range issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindPullRequestLinkRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindPullRequestLinkRead, Issue: waitRoot, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the link read row %d of %s: %v", row.id, waitRoot, err)
		}
		if read := payload.(record.PullRequestLinkRead); read.Cleared && strings.EqualFold(read.Repo, deployLink.Repo) && read.Number == deployLink.Number {
			cleared = &read
		}
	}
	if cleared == nil {
		t.Fatalf("after the next change of %s deleted the merged row of %s no read of its link is queued as a clear's read, want one (rereadLinks): with neither a row nor a read, the link holds the change's close and nothing reads it", waitRoot, linkedPR)
	}
	read := linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "legion/"+waitRoot)
	read.MergedAt, read.Cleared = linked.MergedAt, true
	rig.fact(read)
	if pr := storedPullRequest(t, rig.pool, deployLink.Repo, deployLink.Number); pr != nil {
		t.Fatalf("after the clear's read of %s the record holds %+v, want nothing: its merge is the generation before's", linkedPR, pr)
	}

	rig.changeMerges(waitRoot, 44, waitLaterMerge, headTwo)
	if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Merge.Number != 44 {
		t.Fatalf("after the merge of the change's #44 %s stands in %s at the merge of #%d, want verifying at #44's: %s merged in the generation before and holds nothing", waitRoot, got.Phase, got.Merge.Number, linkedPR)
	}
}

// A change that ends with no pull request opens no production check while a pull request of the
// issue's set holds its close, as the read in verifying opens none then (openCheckAtRead,
// dispatch://INFRA-5910 D4 and D6): the merge of that pull request can change the merge the check
// is of. LEGION-208, whose project checks production, enters verifying at its own #42's merge, and
// a person links acme/deploy#6990, open, which holds its close. A check fails, so its next change
// starts, and a read of the change's generation finds every check passing with no pull request of
// the change: the change ends, and no production check opens while #6990 is open.
//
// The fault it catches: an end of a change that opens the check of the merge it follows whatever
// holds the close (endChange), under which the check of #42 runs while #6990, open, may still
// merge and replace it.
func TestAChangeEndsWithNoCheckWhileALinkedPullRequestHoldsTheClose(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.fact(linksOf(waitRoot, 2, "testing", deployLink))
	rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+waitRoot))
	if pr := storedPullRequest(t, rig.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestOpen || !pr.Linked {
		t.Fatalf("premise: %s is %+v, want it open and linked by %s", linkedPR, pr, waitRoot)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if got := rig.issue(waitRoot); got.NextChange != 0 {
		t.Fatalf("premise: after a passing read of change %d with no pull request %s stands in %s with change %d open, want the change ended", changeGeneration, waitRoot, got.Phase, got.NextChange)
	}
	if check := productionCheck(t, rig.pool, waitRoot); check != nil && check.Open() {
		t.Fatalf("after the change of %s ended with %s open and holding its close, its production check = %+v, want none open: %s's merge can still change the merge the check is of",
			waitRoot, linkedPR, check, linkedPR)
	}
}
