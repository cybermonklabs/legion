package workflow

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stackedChildRig is a waitRig whose child, in merging, merged its own pull request #43 into its
// root's branch legion/LEGION-208, whose #42 stands open into main: the merge is the child's own
// (ownMergeTakes), so it stands the child in verifying, where its close waits for a carrier
// (record.PullRequestHoldUncarried).
func stackedChildRig(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	base := "legion/" + waitRoot
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: "legion/" + waitChild, Base: base, HeadSHA: headTwo, Failing: []string{}})
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headTwo, Base: base,
		MergedAt: waitMergedAt})
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.holdsUncarried("at the child's merge", true)
	return rig
}

// A child's own merge into its parent's branch is its task's own merge, and its row records so
// (record.PullRequest.MergedAsOwn), so a pull request of the child's branch that opens after it
// takes its place in nothing (record's pickOwnRow), as for a merge to the child's base.
//
// The fault it catches is the flag kept for merges to the base alone, under which the child's
// merge row loses its place to a later pull request of its branch, and with it the carrier wait.
func TestAChildsTakenStackedMergeIsItsTasksOwnRow(t *testing.T) {
	t.Parallel()
	rig := stackedChildRig(t)
	if pr := storedPullRequest(t, rig.pool, waitRepo, waitChildNumber); pr == nil || !pr.MergedIntoIssueBase || !pr.MergedAsOwn {
		t.Fatalf("#%d after its merge into %s's branch = %+v, want it merged into another issue's branch and recorded as its task's own merge",
			waitChildNumber, waitRoot, pr)
	}
}

// holdsUncarried fails the test unless the child's stored wait holds #43 as uncarried exactly
// where want says so.
func (r *waitRig) holdsUncarried(when string, want bool) {
	r.t.Helper()
	stored := r.stored(waitChild)
	got := slices.ContainsFunc(stored.PullRequests, func(held record.WaitPullRequest) bool {
		return held.Number == waitChildNumber && held.Hold == record.PullRequestHoldUncarried
	})
	if got != want {
		r.t.Fatalf("%s %s's stored wait holds %+v, want #%d uncarried: %t", when, waitChild, stored.PullRequests, waitChildNumber, want)
	}
}

// onRootsBranch is block, an after_merge check of check's shape, compared with the root's branch,
// the base the child's own merge went into, in place of main.
func onRootsBranch(block dispatch.CheckBlock) dispatch.CheckBlock {
	block.ComparedWith = slices.Clone(block.ComparedWith)
	block.ComparedWith[0].Branch = "legion/" + waitRoot
	return block
}

// A child's own merge into its parent's branch keeps its close waiting for a carrier when a later
// merge of its set, a linked pull request's merge into main, becomes its merge snapshot
// (judgeVerifyingSet, keepMergeOfRun): the wait reads the child's own merge row
// (stackedCarryOf), not the snapshot, so a read whose checks pass leaves it in verifying.
//
// The fault it catches is a carrier wait keyed on the merge snapshot, under which the later merge
// drops the wait and the child closes while its own merge is only on its parent's branch.
func TestAStackedChildsCarrierWaitOutlivesALaterMergeOfItsSet(t *testing.T) {
	t.Parallel()
	rig := stackedChildRig(t)
	const linked = 50
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: linked,
		Branch: "fix/fifty", Base: "main", HeadSHA: headOne, Failing: []string{}})
	rig.fact(intake.DispatchIssue{Key: waitChild, Parent: waitRoot, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: "testing",
		Title: waitChild, Rank: "V", Links: []intake.PullRequestLink{{Repo: waitRepo, Number: linked}}, LinksKnown: true})
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: linked, MergeSHA: waitLaterMerge, HeadSHA: headOne, Base: "main",
		MergedAt: waitMergedAt.Add(time.Hour)})
	if got := rig.issue(waitChild).Merge; got.Number != linked || got.SHA != waitLaterMerge {
		t.Fatalf("premise: %s's merge snapshot after its linked #%d merged = %+v, want #%d at %s", waitChild, linked, got, linked, waitLaterMerge)
	}
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitLaterMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.holdsUncarried("after a read whose checks pass", true)
}

// A carrier that a read proved stays the child's carrier after its row goes: the read that proves
// #42 carries #43's merge on lets the hold go and keeps the proof on the stored wait
// (record.StoredWait.Carried); the root's next change then clears its merged rows, #42 among them
// (ClearGeneration), and the next read, which proves nothing since no row is left to compare, closes
// the child on its passing checks. The child's after_merge check compares with the base its own
// merge went into, its root's branch (record's mergeBranchBasis).
//
// The fault it catches is a proof computed again on every read from the live rows, under which the
// clear takes the carrier back and the child waits uncarried for ever.
func TestAStackedChildsProvenCarrierOutlivesTheCarriersRow(t *testing.T) {
	t.Parallel()
	rig := stackedChildRig(t)
	rig.mergeRoot()
	proved := answerOf(waitChild, nil, onRootsBranch(noResult("c-child", waitChildMerge)))
	proved.Carried = rig.proofOfRootCarrier()
	rig.read(waitChild, proved)
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.holdsUncarried("after the read that proves #42 carries it on", false)

	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return rig.engine.ClearGeneration(t.Context(), tx, rig.issue(waitRoot), rig.now)
	})
	if pr := storedPullRequest(t, rig.pool, waitRepo, waitRootNumber); pr != nil {
		t.Fatalf("premise: #%d after the root's clear = %+v, want no row", waitRootNumber, pr)
	}
	rig.read(waitChild, answerOf(waitChild, nil, onRootsBranch(passing("c-child", waitChildMerge))))
	closedOnChecks(t, rig, waitChild)
	// The stored wait's JSON is read whole, so the check reads the record as close-wait.md's writer
	// stored it.
	var stored struct {
		Carried *struct {
			Number int    `json:"number"`
			SHA    string `json:"merge"`
			Holds  string `json:"holds"`
		} `json:"carried"`
	}
	if err := json.Unmarshal(rig.issue(waitChild).CloseWait, &stored); err != nil {
		t.Fatalf("decode %s's stored wait: %v", waitChild, err)
	}
	if kept := stored.Carried; kept == nil || kept.Number != waitRootNumber || kept.SHA != waitRootMerge || kept.Holds != waitChildMerge {
		t.Fatalf("%s's kept carrier = %+v, want #%d at %s holding %s", waitChild, kept, waitRootNumber, waitRootMerge, waitChildMerge)
	}
}

// A next change without a pull request does not replace the child's stacked merge. It must still
// wait for a merge that contains its work, even when starting the next change clears its old row.
// With the prior read finished, failing to wake the child on the carrier merge leaves no read due.
func TestAStackedChildKeepsWaitingAfterItsOwnNextChange(t *testing.T) {
	t.Parallel()
	rig := stackedChildRig(t)
	rig.engine.cfg.ProductionCheckRole = claim.RoleTester
	defect := rig.seedDefect(waitChild, "The page was blank after a save.")
	answer := answerOf(waitChild, nil, onRootsBranch(passing("c-child", waitChildMerge)))
	rig.read(waitChild, answer)
	rig.started(waitChild, changeGeneration, 1)
	if pr := storedPullRequest(t, rig.pool, waitRepo, waitChildNumber); pr != nil {
		t.Fatalf("premise: #%d after the child's change starts = %+v, want its row cleared", waitChildNumber, pr)
	}

	rig.withdraw(waitChild, defect, "The test fixture was empty.")
	rig.readAt(waitChild, changeGeneration, answer)
	if ended := rig.stored(waitChild).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
		t.Fatalf("the stored wait's end = %+v, want change %d ended without a pull request", ended, changeGeneration)
	}
	if check := productionCheck(t, rig.pool, waitChild); check != nil {
		t.Errorf("production check after the next change = %+v, want none until a merge carries #%d", check, waitChildNumber)
	}
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.holdsUncarried("after its next change ended without a pull request", true)
	rig.readAt(waitChild, changeGeneration, answer)
	rig.stands(waitChild, phase.Verifying, "testing")

	rig.ranOut(waitChild, "close_read")
	rig.mergeRoot()
	if reads := issueOutboxOf(t, rig.pool, waitChild, "close_read"); len(reads) != 1 || !reads[0].nextAt.Equal(rig.now) {
		t.Fatalf("after the carrier merges, %s's reads = %+v, want one due now at %s", waitChild, reads, rig.now)
	}
	answer.Carried = rig.proofOfRootCarrier()
	rig.readAt(waitChild, changeGeneration, answer)
	rig.holdsUncarried("after the read proves the carrier of the cleared merge", false)
	if check := productionCheck(t, rig.pool, waitChild); check == nil || !check.Open() || check.Number != waitRootNumber || check.MergeSHA != waitRootMerge {
		t.Errorf("production check after the proof = %+v, want it open on #%d at %s", check, waitRootNumber, waitRootMerge)
	}
}

func (r *waitRig) proofOfRootCarrier() *record.WaitCarried {
	return &record.WaitCarried{WaitMerge: record.WaitMerge{Repo: waitRepo, Number: waitRootNumber, SHA: waitRootMerge,
		Head: headOne, Base: "main", MergedAt: r.now}, Holds: waitChildMerge}
}

// A later own merge to the base supersedes the stacked merge, even if its row is then cleared.
// The control in Job daemon-go-6ljcc reads only stacked takes: once the newer row clears,
// it restores #43's hold instead of honoring the newer own take.
func TestANewerOwnMergeDoesNotReviveAnEarlierStackedWait(t *testing.T) {
	t.Parallel()
	rig := stackedChildRig(t)
	rig.seedDefect(waitChild, "The page was blank after a save.")
	rig.read(waitChild, answerOf(waitChild, nil, onRootsBranch(passing("c-child", waitChildMerge))))
	rig.started(waitChild, changeGeneration, 1)
	const direct = 50
	rig.changeMerges(waitChild, direct, waitLaterMerge, headTwo)
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.holdsUncarried("after the next change merged to main", false)

	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().ClearChangeGeneration(t.Context(), tx, waitChild, changeGeneration)
	})
	if pr := storedPullRequest(t, rig.pool, waitRepo, direct); pr != nil {
		t.Fatalf("premise: the latest merge row still exists after clear: %+v", pr)
	}
	rig.readAt(waitChild, changeGeneration, answerOf(waitChild, nil, passing("c-child", waitLaterMerge)))
	rig.holdsUncarried("after the newer own merge's row was cleared", false)
	closedOnChecks(t, rig, waitChild)
}
