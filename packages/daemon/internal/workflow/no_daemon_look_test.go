package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// noLookAfterTheMerge fails the test where the child's merge opened a production check or queued a
// look, a wake or a bound, then closes the child and fails it where anything holds that close.
func noLookAfterTheMerge(t *testing.T, rig checkRig, why string) {
	t.Helper()
	if check := productionCheck(t, rig.pool, waitChild); check != nil {
		t.Fatalf("the merge of %s opened production check %+v, want none: %s", waitChild, check, why)
	}
	if starts := lookStarts(t, rig.pool, waitChild); len(starts) != 0 {
		t.Fatalf("the merge of %s queued look starts %+v, want none: %s", waitChild, starts, why)
	}
	if wakes := checkWakeRows(t, rig.pool, waitChild); len(wakes) != 0 {
		t.Fatalf("the merge of %s queued check wakes %+v, want none: %s", waitChild, wakes, why)
	}
	if bounds := outboxKindCount(t, rig.pool, waitChild, record.OutboxKindCheckBound); bounds != 0 {
		t.Fatalf("the merge of %s queued %d check_bound rows, want none: %s", waitChild, bounds, why)
	}
	rig.closeChild()
	if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
		t.Fatalf("the suspensions of %s after its done close = %+v, want the one its leave queues: nothing holds the close", waitChild, got)
	}
}

// SAMI-1: the daemon starts no production look, so no look's task asks the tester to run again a
// check that stands passed. A merge opens no check, also where the issue's Verification lists an
// unpassed after_merge check beside a default_branch check that stands passed.
func TestAMergeStartsNoLookWhoseTaskRerunsAPassedCheck(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, lookBootRoot())
	putLookBootCheckRead(t, rig.pool, record.Issue{Key: waitChild, Generation: 7}, "", []dispatch.CheckBlock{
		ownCheck("c-after", dispatch.CheckAfterMerge, ownCheckUnpassed),
		ownCheck("c-branch", dispatch.CheckDefaultBranch, ownCheckPassed),
	})
	takeMergeOf(t, rig, waitChild, 43, "merge-43")
	noLookAfterTheMerge(t, rig, "the daemon runs no production look")
}

// SAMI-1: a read of the issue's checks that an earlier generation stored decides nothing at a later
// merge, and the daemon reads none: the merge opens no check.
func TestAReadOfAnEarlierGenerationOpensNoCheckAtALaterMerge(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	seedOwnCheck(t, rig.pool, waitChild, 6)
	seedMergingChild(t, rig.pool, lookBootRoot())
	if child := storedIssue(t, rig.pool, waitChild); child.Generation != 7 {
		t.Fatalf("premise: %s stands at generation %d, want 7 over a read of generation 6", waitChild, child.Generation)
	}
	takeMergeOf(t, rig, waitChild, 43, "merge-43")
	noLookAfterTheMerge(t, rig, "a read of generation 6 lists an unpassed after_merge check, and the merge is of generation 7")
}

// legacyLookID is the look id a release before SAMI-1 gave the look it started.
const legacyLookID = "LEGACYLOOKIDOFLOOKONEABCDE"

// SAMI-1: the resume of a parked issue starts no look of a check a release before SAMI-1 opened, even
// where that look is open and no checker runs it. The resume closes the check as not run.
func TestAResumeStartsNoLookOfACheckAnEarlierReleaseOpened(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	dropCheckRead(t, rig.pool, waitChild)
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	takeMergeIssue(t, rig.pool, rig.engine, waitChild, waitRepo, waitChildNumber, waitChildMerge, headTwo)
	rig.stands(waitChild, phase.Verifying, "in_progress")
	if check := productionCheck(t, rig.pool, waitChild); check != nil {
		t.Fatalf("premise: the merge of %s with no read of its checks opened %+v, want no check", waitChild, check)
	}
	// The issue's Verification lists an unpassed after_merge check, so a release that gated looks on
	// it would start one.
	seedOwnCheck(t, rig.pool, waitChild, waitGeneration)
	opened := rig.now
	putProductionCheck(t, rig.pool, record.ProductionCheck{Issue: waitChild, Project: "LEGION", Tree: waitRoot, Repo: waitRepo,
		Number: waitChildNumber, MergeSHA: waitChildMerge, Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(earlierReleaseBound),
		Generation: waitGeneration, OpenedGeneration: waitGeneration, Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: wakeMerge, LastWakeDetail: waitChildMerge, LastWakeAt: &opened,
		LookID: legacyLookID, LookIDLook: 1, LookIDOpenedAt: opened})

	rig.controllerMoves("backlog", 2)
	rig.stands(waitChild, phase.Verifying, "backlog")
	rig.ranOut(waitChild, "supervise")
	rig.controllerMoves("todo", 3)
	for _, row := range checkWakeRows(t, rig.pool, waitChild) {
		if row.nextAt.After(rig.now) {
			rig.now = row.nextAt
		}
		rig.fact(intake.CheckWakeOf(waitChild, decodeWake(t, row)))
	}
	if starts := rig.lookStarts(waitChild); len(starts) != 0 {
		t.Fatalf("look starts of %s after its resume and the wakes it named = %+v, want none: the daemon resumes no production look", waitChild, starts)
	}
	if check := productionCheck(t, rig.pool, waitChild); check == nil || check.Open() || check.Outcome != record.CheckNotRun {
		t.Fatalf("the check of %s after its resume = %+v, want it closed as not run", waitChild, check)
	}
}

// SAMI-1: a result that Dispatch records while the issue is parked reopens no check that the boot
// closed as not run.
func TestAResultWhileParkedReopensNoCheckTheBootClosed(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	root, child := lookBootRoot(), verifyingLookBootChild()
	child.Status, child.DispatchStatus = "backlog", "backlog"
	check := lookBootCheck()
	check.Generation = child.Generation
	check.BoundAt = check.OpenedAt.Add(earlierReleaseBound)
	rig.clock.now = lookBootWoken.Add(time.Hour)
	seedAt(t, rig.pool, root, root.Phase)
	seedAt(t, rig.pool, child, child.Phase)
	putProductionCheck(t, rig.pool, check)
	if parked := storedIssue(t, rig.pool, child.Key); !record.VerificationParked(parked) {
		t.Fatalf("premise: %s stands at %s/%s, want it parked in verification", child.Key, parked.Phase, parked.Status)
	}

	if result := rig.apply("boot", intake.DaemonBooted{Boot: 1}); result.Refusal != nil {
		t.Fatalf("the boot = %+v, want it applied", result.Refusal)
	}
	if closed := productionCheck(t, rig.pool, child.Key); closed == nil || closed.Open() || closed.Outcome != record.CheckNotRun {
		t.Fatalf("premise: the check after the boot = %+v, want it closed as not run", closed)
	}
	rig.clock.now = rig.clock.now.Add(time.Minute)
	rig.apply("result-while-parked", intake.DispatchResultChanged{Key: child.Key, Seq: 5, ResultID: "result-parked", Check: "c-after",
		Verdict: "pass", Commit: check.MergeSHA})
	if after := productionCheck(t, rig.pool, child.Key); after == nil || after.Open() || after.Outcome != record.CheckNotRun {
		t.Fatalf("the check after a result while %s is parked = %+v, want it still closed as not run: a result reopens no check", child.Key, after)
	}
}
