package workflow

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// changeInImplementing stands the rig's open next change in implementing as the daemon moves it:
// the owner gives the change a plan whose first step is the implementer's, and the change's first
// step starts that phase and queues the implementer's task, whose start row it answers.
func changeInImplementing(t *testing.T, rig *waitRig) record.SuperviseRequest {
	t.Helper()
	mustTake(t, "the change's plan", rig.fact(ownersPlan(t, waitRoot, changeGeneration, 1, givenTask(t, "Fix the widget.", "implementer", "reviewer"))))
	firstStep(t, rig.pool, rig.engine, waitRoot)
	_, queued, ok := rig.workerStart(waitRoot, changeGeneration)
	if got := rig.issue(waitRoot); got.Phase != phase.Implementing || got.NextChange != changeGeneration || !ok ||
		queued.Role != claim.RoleImplementer || !got.HoldsStart(queued) {
		t.Fatalf("%s stands in %s with change %d open and the first worker start %+v (%t), want change %d in implementing with the implementer's task queued",
			waitRoot, got.Phase, got.NextChange, queued, ok, changeGeneration)
	}
	return queued
}

// readOfAnotherMerge is a read of the root's checks, queued at the change's generation, that comes
// back one the close cannot count: its after_merge check names another merge than the issue's
// newest (record.CloseWaitOf), so the view is unread.
func (r *waitRig) readOfAnotherMerge() {
	r.t.Helper()
	r.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitLaterMerge)))
}

// A next change of a closed issue whose work merged, which opened no pull request of its own, ends
// once each reason it carries is resolved, also where the withdrawal of its last reported defect
// comes while the change stands in a phase of its own: here implementing, with the implementer's
// task queued. The change ends only at a fresh read of its checks (changeResolved), and the newest
// read is one the close cannot count, so the withdrawal alone ends nothing. It asks for a read of
// the checks now (defectWithdrawal), whose landing judges the change again (closeChecksRead,
// judgeOpenChange) and ends it: the issue stands in verifying at the change's generation, and the
// implementer's queued task is no longer the work of the issue, so no task of the ended change is
// sent. Without that ask the change waits for the read again on the backoff of the read it could
// not count (closeReadAgain), up to an hour out, or for another event that reads its checks. The
// withdrawal of one of two reported defects leaves the change open in its phase, carrying the
// other, whether or not a read lands after it. A change a person parked stays as the park left it
// (R2): the issue is at done, which works no change (worksOpenChange), so neither the withdrawal of
// its last defect nor a new version of the Verification document asks for a read of its checks
// (checksJudged), the withdrawal judges no change but its stored wait names it (waitNamesDefects),
// and a read queued before the park judges nothing when it lands (judgeOpenChange). Without that
// guard the change ends over the park: the issue moves to verifying, a write of testing is queued
// over the person's backlog, and the next passing read fails its fact.
func TestANextChangeEndsWhenItsLastReasonIsWithdrawn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		defects []string
		ends    bool
		// parked parks the issue with a person's backlog while its change is open.
		parked bool
	}{
		{name: "the last reported defect is withdrawn", defects: []string{"The page is blank after a save."}, ends: true},
		{name: "one of two reported defects is withdrawn", defects: []string{"The page is blank after a save.", "The save button stays disabled."}},
		{name: "the last reported defect of a parked change is withdrawn", defects: []string{"The page is blank after a save."}, parked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			mergedRoot(t, rig)
			var defects []int64
			for _, text := range tc.defects {
				defects = append(defects, rig.seedDefect(waitRoot, text))
			}
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			rig.started(waitRoot, changeGeneration, 1)
			queued := changeInImplementing(t, rig)
			if tc.parked {
				parkedChangeStands(t, rig, defects[0])
				return
			}
			implementerStarts := func() []int64 {
				t.Helper()
				var ids []int64
				for _, row := range issueOutboxOf(t, rig.pool, waitRoot, "supervise") {
					start := decodeSupervise(t, row)
					if start.Op == "start" && start.Role == claim.RoleImplementer && start.Generation == changeGeneration && start.CheckLook == 0 {
						ids = append(ids, row.id)
					}
				}
				return ids
			}
			queuedStarts := implementerStarts()
			// The outbox ran the entry's close_read row, whose read the rig applied. A read then comes
			// back while the change is open that the close cannot count, so the change's judge reads
			// again on the backoff (closeReadAgain), a minute out: no read stands due now when the
			// withdrawal comes.
			rig.ranOut(waitRoot, "close_read")
			rig.readOfAnotherMerge()
			if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || !reads[0].nextAt.After(rig.now) {
				t.Fatalf("the close_read rows before the withdrawal = %+v, want the backoff's one due later than now: the fixture holds no read due now", reads)
			}

			rig.withdraw(waitRoot, defects[0], "same as the merged fix")

			if got := rig.issue(waitRoot); got.Phase != phase.Implementing || got.NextChange != changeGeneration {
				t.Fatalf("%s right after the withdrawal stands in %s with change %d open, want change %d still open in implementing: the newest read is one the close cannot count",
					waitRoot, got.Phase, got.NextChange, changeGeneration)
			}
			if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) == 1 && !reads[0].nextAt.After(rig.now) {
				rig.ranOut(waitRoot, "close_read")
				rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			}

			got := rig.issue(waitRoot)
			if !tc.ends {
				if got.Phase != phase.Implementing || got.Generation != changeGeneration || got.NextChange != changeGeneration {
					t.Fatalf("%s after the withdrawal of one of two defects stands in %s at generation %d with change %d open, want change %d still open in implementing",
						waitRoot, got.Phase, got.Generation, got.NextChange, changeGeneration)
				}
				if rows := rig.defectRows(waitRoot); len(rows) != 2 || !rows[0].withdrawn || rows[1].withdrawn || rows[1].merged || rows[1].carriedBy != changeGeneration {
					t.Fatalf("the defects of %s after the withdrawal = %+v, want the first withdrawn and the second open, carried by change %d", waitRoot, rows, changeGeneration)
				}
				return
			}
			if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != changeGeneration || got.NextChange != 0 {
				t.Fatalf("%s after the withdrawal of its last defect stands in %s with status %s at generation %d with change %d open, want verifying with testing at generation %d with no change open",
					waitRoot, got.Phase, got.Status, got.Generation, got.NextChange, changeGeneration)
			}
			// The outbox finishes a start whose phase the issue has left without acting
			// (record.Issue.HoldsStart), and supervise drops a delivery of it the same way
			// (record.PhaseHolds), so the implementer is sent no task of the ended change.
			if after := implementerStarts(); !slices.Equal(after, queuedStarts) || got.HoldsStart(queued) {
				t.Fatalf("the implementer's starts of change %d after its end = %v (the queued one holds: %t), want only %v, which %s in verifying no longer holds",
					changeGeneration, after, got.HoldsStart(queued), queuedStarts, waitRoot)
			}
		})
	}
}

// parkedChangeStands parks the rig's root with a person's backlog while its change stands in
// implementing, then withdraws defect, its last reported defect, has a new version of the
// Verification document come, and lands a read of the checks queued before the park. It fails the
// test unless the park stands through all three: the root at done with the status backlog and the
// change still named open, no read asked by the withdrawal or the version, the withdrawal named in
// the stored wait, the withdrawn defect no longer among its reasons and close-wait.md's row queued
// for it, no status write and no start of a worker queued after the park, and each fact applied
// with no error (the rig's fact).
func parkedChangeStands(t *testing.T, rig *waitRig, defect int64) {
	t.Helper()
	open := rig.issue(waitRoot)
	rig.observe(intake.DispatchIssue{Key: waitRoot, Seq: open.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog", Title: open.Title,
		Rank: open.Rank, ResolvedRepo: waitRepo, ClaimKnown: true, PersonActor: "a-person"})
	parked := func(when string) {
		t.Helper()
		if got := rig.issue(waitRoot); got.Phase != phase.Done || got.Status != "backlog" || got.Generation != changeGeneration || got.NextChange != changeGeneration {
			t.Fatalf("%s %s stands in %s with status %s at generation %d with change %d open, want it parked at done with backlog and change %d as the park left it",
				waitRoot, when, got.Phase, got.Status, got.Generation, got.NextChange, changeGeneration)
		}
	}
	parked("after a-person's backlog")
	mark := lastOutboxID(t, rig.pool)
	rig.ranOut(waitRoot, "close_read")
	rig.ranOut(waitRoot, "close_wait_publish")

	rig.withdraw(waitRoot, defect, "same as the merged fix")
	parked("after the withdrawal of its last defect")
	readsQueued(t, rig, 0)
	stored := rig.stored(waitRoot)
	if !slices.ContainsFunc(stored.Withdrawn, func(w record.WaitWithdrawal) bool { return w.ID == defect }) ||
		slices.ContainsFunc(stored.Defects, func(r record.WaitReason) bool { return r.ID == defect }) {
		t.Fatalf("the stored wait of %s after the withdrawal = %+v, want defect %d among its withdrawals and not among its reasons", waitRoot, stored, defect)
	}
	if publishes := rig.rows(waitRoot, "close_wait_publish"); publishes != 1 {
		t.Fatalf("the close_wait_publish rows of %s after the withdrawal = %d, want one: close-wait.md says the withdrawal", waitRoot, publishes)
	}
	rig.fact(intake.DispatchArtifact{Key: waitRoot, ArtifactID: waitDocument, Kind: intake.DispatchArtifactVersion, Version: 2, Mark: record.EventMark{Seq: 10}})
	parked("after a new version of its Verification document")
	readsQueued(t, rig, 0)
	// A read the outbox queued before the park, here the change's own read, lands fresh and passing.
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	parked("after a passing read of its checks lands")

	if writes := rowsSince(t, rig.pool, waitRoot, string(record.OutboxKindDispatchStatus), mark); len(writes) != 0 {
		t.Fatalf("the status writes of %s queued after the park = %+v, want none: the park stands, and no write of testing goes over the person's backlog", waitRoot, writes)
	}
	for _, request := range supervisesSince(t, rig.pool, waitRoot, mark) {
		if request.Op == "start" {
			t.Fatalf("a worker start of %s queued after the park = %+v, want none: no worker gets a task of a parked change", waitRoot, request)
		}
	}
}

// A read of an open next change's checks that the close cannot count is read again on the backoff
// the close in verifying reads it on (judgeOpenChange, readAgainSince, closeReadAgain), since the
// change ends with no pull request only at a fresh read (changeResolved). Here the change stands in
// implementing, and its one reported defect is withdrawn while the newest read could not be
// counted. The read the withdrawal asks for comes back one the close cannot count again, so a read
// stands due on the backoff, which counts from the first read the close could not count. That read
// lands fresh and passing, and the change ends. Without the read again nothing reads the checks
// after the second read, and a change whose last reason is resolved stays open.
func TestAnOpenChangeReadsItsChecksAgainAfterAReadItCannotCount(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	changeInImplementing(t, rig)
	rig.ranOut(waitRoot, "close_read")
	rig.readOfAnotherMerge()
	firstUnread := rig.now
	rig.withdraw(waitRoot, defect, "same as the merged fix")
	if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || reads[0].nextAt.After(rig.now) {
		t.Fatalf("the close_read rows after the withdrawal = %+v, want one due now, at %s, which the withdrawal asked for", reads, rig.now)
	}

	// The row runs, and the read it brings back is one the close cannot count again.
	rig.ranOut(waitRoot, "close_read")
	rig.readOfAnotherMerge()

	again := closeReadAgain(rig.now, firstUnread)
	if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || !reads[0].nextAt.Equal(again) {
		got := rig.issue(waitRoot)
		t.Fatalf("the close_read rows after the second read the close cannot count = %+v, want one due on the backoff at %s; %s stands in %s with change %d open",
			reads, again, waitRoot, got.Phase, got.NextChange)
	}
	if got := rig.issue(waitRoot); got.Phase != phase.Implementing || got.NextChange != changeGeneration {
		t.Fatalf("%s before the backoff's read stands in %s with change %d open, want change %d still open in implementing", waitRoot, got.Phase, got.NextChange, changeGeneration)
	}

	// The backoff's row runs when it is due, and its read comes back fresh and passing.
	rig.now = again
	rig.ranOut(waitRoot, "close_read")
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

	if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Generation != changeGeneration || got.NextChange != 0 {
		t.Fatalf("%s after the backoff's fresh read stands in %s at generation %d with change %d open, want verifying at generation %d with no change open",
			waitRoot, got.Phase, got.Generation, got.NextChange, changeGeneration)
	}
}

// A new version or an approval of the Verification document the newest read names asks for a read
// of the checks of an issue whose next change is open, as it does in verifying
// (verificationChanged): a version can reword or drop a check whose fail is a reason the change
// carries, and that reason resolves only at a fresh read (changeResolved). Here the change carries
// check c-after's fail and stands in implementing, and after each event a close_read row stands due
// now. Without the read the change waits for another event that reads its checks.
func TestAVerificationChangeReadsTheChecksOfAnOpenChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	changeInImplementing(t, rig)
	for i, kind := range []intake.DispatchArtifactKind{intake.DispatchArtifactVersion, intake.DispatchArtifactApproved} {
		rig.ranOut(waitRoot, "close_read")
		rig.fact(intake.DispatchArtifact{Key: waitRoot, ArtifactID: waitDocument, Kind: kind, Version: 2, Mark: record.EventMark{Seq: int64(10 + i)}})
		if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || reads[0].nextAt.After(rig.now) {
			t.Fatalf("the close_read rows after the Verification document's %s = %+v, want one due now, at %s", kind, reads, rig.now)
		}
	}
}
