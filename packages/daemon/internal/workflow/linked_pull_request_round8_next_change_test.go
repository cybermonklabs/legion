package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestANextChangeReadsEachLinkItsClearDeletedTheRowOf(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.fact(linksOf(waitRoot, 2, "retro", deployLink))
	rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy"))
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
	read := linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "fix/deploy")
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

func TestAChangeEndsWithNoCheckWhileALinkedPullRequestHoldsTheClose(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.fact(linksOf(waitRoot, 2, "testing", deployLink))
	rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy"))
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
