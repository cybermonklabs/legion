package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The next change follows the same merge its branch starts from. At equal merged_at, the
// leave takes the last event, but the clear prefers the own pull request (D6). The change must
// still recognize that retained merge when its events arrive again, rather than treating it as
// a new pull request of the change and waiting for work that already merged.
func TestANextChangeFollowsTheSnapshotItsClearKeepsAtEqualMergeTimes(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.fact(linksOf(waitRoot, 2, "retro", deployLink))
	rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+waitRoot))
	rig.mergeRoot()
	linked := deployMerged
	linked.MergedAt = waitMergedAt
	rig.fact(linked)
	if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Merge.Repo != deployLink.Repo || got.Merge.Number != deployLink.Number {
		t.Fatalf("premise: equal-time merges applied own then linked left %+v, want verifying at the linked merge applied last", got)
	}

	rig.read(waitRoot, answerOf(waitRoot, nil, inRepository(failing("c-after", linked.MergeSHA), linked.Repo)))
	rig.started(waitRoot, changeGeneration, 1)
	read := linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "legion/"+waitRoot)
	read.MergedAt, read.Cleared = waitMergedAt, true
	rig.fact(read)
	retained := rig.issue(waitRoot)
	if retained.Merge.Repo != waitRepo || retained.Merge.Number != waitRootNumber {
		t.Fatalf("premise: the clear kept %+v, want the own merge, which breaks the equal-time tie", retained.Merge)
	}

	// As in TestANextChangeFollowsTheMergeByRepositoryAndNumber, events for the retained
	// merge can return after the clear. They are not a new pull request of the change.
	rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitRootNumber, Branch: "legion/" + waitRoot, Base: "main", HeadSHA: headOne})
	rig.mergeRoot()
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", retained.Merge.SHA)))
	if got := rig.issue(waitRoot); got.NextChange != 0 || got.Phase != phase.Verifying {
		t.Fatalf("the change with no new pull request did not end after its retained merge's checks passed: phase=%s change=%d snapshot=%s#%d follow=%s#%d; the clear's retained merge must also be the merge the change follows",
			got.Phase, got.NextChange, got.Merge.Repo, got.Merge.Number, got.NextChangeFollowsRepo, got.NextChangeFollows)
	}
}
