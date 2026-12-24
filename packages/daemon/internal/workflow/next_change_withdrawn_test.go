package workflow

import (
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

func queuedStepStands(t *testing.T, rig *waitRig, start record.SuperviseRequest) bool {
	t.Helper()
	token := startClaim(t, waitRoot, start)
	var stands bool
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		_, stands, err = record.NewStore().StandingRun(t.Context(), tx, record.RunScope{Issue: waitRoot, Generation: start.Generation,
			Claim: token, Phase: start.Phase, PlanTask: start.PlanTask, Role: start.Role, Entry: start.Entry})
		return err
	})
	return stands
}

func changeInImplementing(t *testing.T, rig *waitRig) record.SuperviseRequest {
	t.Helper()
	mustTake(t, "the change's plan", rig.fact(ownersPlan(t, waitRoot, changeGeneration, 1, givenTask(t, "Fix the widget.", "implementer", "reviewer"))))
	firstStep(t, rig.pool, rig.engine, waitRoot)
	_, queued, ok := rig.workerStart(waitRoot, changeGeneration)
	if got := rig.issue(waitRoot); got.Phase != phase.Implementing || got.NextChange != changeGeneration || !ok ||
		queued.Role != claim.RoleImplementer || !queuedStepStands(t, rig, queued) {
		t.Fatalf("%s stands in %s with change %d open and the first worker start %+v (%t), want change %d in implementing with the implementer's task queued",
			waitRoot, got.Phase, got.NextChange, queued, ok, changeGeneration)
	}
	var run record.Run
	var found bool
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		run, found, err = record.NewStore().RunOfEntry(t.Context(), tx, waitRoot, queued.Generation, startClaim(t, waitRoot, queued), queued.Role, queued.Entry)
		return err
	})
	if !found || run.Mark != record.RunOpen || run.Ref.Task().String() != queued.PlanTask {
		t.Fatalf("the queued start %+v names run %+v (found %t), want its own task's open run", queued, run, found)
	}
	return queued
}

func (r *waitRig) readOfAnotherMerge() {
	r.t.Helper()
	r.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitLaterMerge)))
}

func TestANextChangeEndsWhenItsLastReasonIsWithdrawn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		defects []string
		ends    bool
		parked  bool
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
			stands := queuedStepStands(t, rig, queued)
			if after := implementerStarts(); !slices.Equal(after, queuedStarts) || stands {
				t.Fatalf("the implementer's starts of change %d after its end = %v (the queued step stands: %t), want only %v, whose step no longer stands",
					changeGeneration, after, stands, queuedStarts)
			}
		})
	}

	for _, entry := range []struct {
		name string
		fact intake.Fact
	}{
		{name: "tick", fact: intake.ControllerTick{}},
		{name: "boot", fact: intake.DaemonBooted{Boot: 1}},
	} {
		for _, tc := range []struct {
			name        string
			otherReason bool
			parked      bool
		}{
			{name: "already withdrawn held change"},
			{name: "held change with another open reason", otherReason: true},
			{name: "already withdrawn parked change", parked: true},
		} {
			t.Run(entry.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, "")
				mergedRoot(t, rig)
				defects := []int64{rig.seedDefect(waitRoot, "The page is blank after a save.")}
				if tc.otherReason {
					defects = append(defects, rig.seedDefect(waitRoot, "The save button stays disabled."))
				}
				rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
				rig.started(waitRoot, changeGeneration, 1)
				queued := changeInImplementing(t, rig)
				if tc.parked {
					open := rig.issue(waitRoot)
					rig.observe(intake.DispatchIssue{Key: waitRoot, Seq: open.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog", Title: open.Title,
						Rank: open.Rank, ResolvedRepo: waitRepo, ClaimKnown: true, PersonActor: "a-person"})
				} else {
					mustTake(t, "stop the change's task", rig.fact(ownersStop(t, rig.issue(waitRoot), "a")))
				}
				rig.withdraw(waitRoot, defects[0], "same as the merged fix")
				rig.ranOut(waitRoot, "close_read")
				readsQueued(t, rig, 0)
				var currentReads int
				if err := rig.pool.QueryRow(t.Context(), "select count(*) from close_reads where issue = $1 and generation = $2",
					waitRoot, changeGeneration).Scan(&currentReads); err != nil {
					t.Fatalf("read the change's stored check reads: %v", err)
				}
				if currentReads != 0 {
					t.Fatalf("the current generation has %d stored check reads before recovery, want none", currentReads)
				}
				before := rig.issue(waitRoot)
				taskBefore := taskOf(t, rig.pool, rig.engine, waitRoot)
				if before.Generation != changeGeneration || before.NextChange != changeGeneration || before.NextChanges != 1 || before.NextChangeFollows != waitRootNumber {
					t.Fatalf("the change before recovery = %+v, want change %d following pull request %d", before, changeGeneration, waitRootNumber)
				}
				var newPullRequests int
				if err := rig.pool.QueryRow(t.Context(), `select count(*) from pull_requests where issue = $1 and (state <> 'merged' or number <> $2)`,
					waitRoot, waitRootNumber).Scan(&newPullRequests); err != nil {
					t.Fatalf("read the change's pull requests: %v", err)
				}
				if newPullRequests != 0 {
					t.Fatalf("the change opened %d pull requests before recovery, want none", newPullRequests)
				}
				if rows := rig.defectRows(waitRoot); len(rows) != len(defects) || !rows[0].withdrawn || rows[0].carriedBy != changeGeneration {
					t.Fatalf("the defects before recovery = %+v, want the first already withdrawn and carried by change %d", rows, changeGeneration)
				}
				held := func(when string) {
					t.Helper()
					got := rig.issue(waitRoot)
					if got.Phase != phase.Held || got.Generation != changeGeneration || got.NextChange != changeGeneration || got.NextChanges != before.NextChanges ||
						got.Hold == nil || got.Hold.From != phase.Implementing || got.Hold.Reason != record.HoldTaskStopped {
						t.Fatalf("%s %s stands in %s at generation %d with change %d and hold %+v, want the same change held for its stopped task",
							waitRoot, when, got.Phase, got.Generation, got.NextChange, got.Hold)
					}
					if task := taskOf(t, rig.pool, rig.engine, waitRoot); task.State != record.TaskStopped || task.StoppedReason != stopsBy ||
						task.Task != taskBefore.Task || task.PlanVersion != taskBefore.PlanVersion || task.Place != taskBefore.Place || task.Counts.Pass != taskBefore.Counts.Pass {
						t.Fatalf("the task %s = %+v, want the same stopped task at its original place and pass", when, task)
					}
				}
				if !tc.parked {
					held("before recovery")
				} else if before.Phase != phase.Done || before.Status != "backlog" {
					t.Fatalf("the change before recovery stands in %s with %s, want done with backlog", before.Phase, before.Status)
				}
				mark := lastOutboxID(t, rig.pool)

				mustTake(t, "recover the already withdrawn change", rig.fact(entry.fact))

				if tc.parked {
					readsQueued(t, rig, 0)
					if writes := rowsSince(t, rig.pool, waitRoot, string(record.OutboxKindDispatchStatus), mark); len(writes) != 0 {
						t.Fatalf("the parked change's recovery queued status writes %+v, want none", writes)
					}
					if got := rig.issue(waitRoot); got.Phase != phase.Done || got.Status != "backlog" || got.Generation != before.Generation ||
						got.NextChange != before.NextChange || got.NextChanges != before.NextChanges {
						t.Fatalf("the parked change after recovery = %+v, want it unchanged at done with backlog", got)
					}
					if task := taskOf(t, rig.pool, rig.engine, waitRoot); task.Task != taskBefore.Task || task.State != taskBefore.State ||
						task.Place != taskBefore.Place || task.Counts.Pass != taskBefore.Counts.Pass || task.StoppedReason != taskBefore.StoppedReason {
						t.Fatalf("the parked change's task after recovery = %+v, want it unchanged from %+v", task, taskBefore)
					}
					for _, request := range supervisesSince(t, rig.pool, waitRoot, mark) {
						if request.Op == "start" {
							t.Fatalf("the parked change's recovery queued a worker start %+v, want none", request)
						}
					}
					return
				}
				held("after recovery, before any read result")
				reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
				if len(reads) != 1 || reads[0].nextAt.After(rig.now) || reads[0].id <= mark {
					t.Fatalf("recovery queued close_read rows %+v, want exactly one new row due now before any read result", reads)
				}
				read := reads[0]
				for _, merge := range []string{waitLaterMerge, waitRootMerge} {
					if merge == waitRootMerge {
						retry := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
						if len(retry) != 1 || retry[0].id <= read.id || !retry[0].nextAt.After(rig.now) {
							t.Fatalf("the stale read queued retries %+v, want one new close_read row on the backoff", retry)
						}
						read = retry[0]
						rig.now = read.nextAt
					}
					row := record.OutboxRow{ID: read.id, Kind: record.OutboxKindCloseRead, Issue: waitRoot, Payload: read.payload}
					payload, err := record.DecodeOutboxPayload(row)
					if err != nil {
						t.Fatalf("decode recovery read %d: %v", row.ID, err)
					}
					if asked, ok := payload.(record.CloseRead); !ok || asked.Generation != changeGeneration {
						t.Fatalf("recovery read %d carries %+v, want a read queued for generation %d", row.ID, payload, changeGeneration)
					}
					mustTake(t, "apply the queued recovery read", rig.runQueuedRead(row.Issue, answerOf(row.Issue, nil, passing("c-after", merge))))
					if merge == waitLaterMerge {
						held("after the stale recovery read")
					}
				}

				got := rig.issue(waitRoot)
				if tc.otherReason {
					held("after the fresh recovery read with another reason open")
					if rows := rig.defectRows(waitRoot); len(rows) != 2 || !rows[0].withdrawn || rows[1].withdrawn || rows[1].merged || rows[1].carriedBy != changeGeneration {
						t.Fatalf("the defects after recovery = %+v, want the second still open and carried by change %d", rows, changeGeneration)
					}
				} else {
					if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != changeGeneration || got.NextChange != 0 ||
						got.NextChanges != before.NextChanges || got.Hold != nil || got.Awaiting != nil || got.ChildrenWait != nil {
						t.Fatalf("the change after its fresh recovery read = %+v, want verifying at generation %d with no open change or hold", got, changeGeneration)
					}
					if task := taskOf(t, rig.pool, rig.engine, waitRoot); task.State != record.TaskDone || task.StoppedReason != "" ||
						task.Task != taskBefore.Task || task.PlanVersion != taskBefore.PlanVersion || task.Place != taskBefore.Place || task.Counts.Pass != taskBefore.Counts.Pass {
						t.Fatalf("the recovered task = %+v, want the original stopped task done without a restart", task)
					}
					if queuedStepStands(t, rig, queued) {
						t.Fatalf("the ended change still holds its queued task %+v", queued)
					}
					for _, request := range superviseRowsOf(t, rig.pool, waitRoot, "start") {
						if request.Generation == changeGeneration && request.Task != "" &&
							queuedStepStands(t, rig, request) {
							t.Fatalf("the ended change still holds executable or deliverable work %+v", request)
						}
					}
				}
				for _, request := range supervisesSince(t, rig.pool, waitRoot, mark) {
					if request.Op == "start" {
						t.Fatalf("recovery queued a worker start %+v, want no restart or task of the ended change", request)
					}
				}
			})
		}
	}
}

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

	rig.now = again
	rig.ranOut(waitRoot, "close_read")
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

	if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Generation != changeGeneration || got.NextChange != 0 {
		t.Fatalf("%s after the backoff's fresh read stands in %s at generation %d with change %d open, want verifying at generation %d with no change open",
			waitRoot, got.Phase, got.Generation, got.NextChange, changeGeneration)
	}
}

func TestAVerificationChangeReadsTheChecksOfAnOpenChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	changeInImplementing(t, rig)
	for i, kind := range []intake.DispatchArtifactKind{intake.DispatchArtifactVersion, intake.DispatchArtifactApproved} {
		rig.ranOut(waitRoot, "close_read")
		rig.fact(intake.DispatchArtifact{Key: waitRoot, ArtifactID: waitDocument, Kind: kind, Version: 2, Actor: askPerson, Mark: record.EventMark{Seq: int64(10 + i)}})
		if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || reads[0].nextAt.After(rig.now) {
			t.Fatalf("the close_read rows after the Verification document's %s = %+v, want one due now, at %s", kind, reads, rig.now)
		}
	}
}

func removalOfCarriedChecks(t *testing.T, approved int) (rig *waitRig, queued record.SuperviseRequest, kept dispatch.CheckBlock,
	draft record.CheckApproval, v78 []dispatch.DocumentBlock) {
	t.Helper()
	rig = newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	block := func(id string) dispatch.DocumentBlock {
		return dispatch.DocumentBlock{ID: id, Type: record.CheckBlockType, Text: "The check " + id + " holds."}
	}
	v77 := []dispatch.DocumentBlock{block("c-gone-1"), block("c-gone-2"), block("c-gone-3"), block("c-kept")}
	v78 = []dispatch.DocumentBlock{block("c-kept")}
	before := record.CheckApproval{Version: approved, Current: v77}
	if approved > 0 {
		before.Approved = v77
	}
	kept = beforeMergeAnswered("c-kept", headOne, dispatch.PassStandsYes, "")
	first := answerOf(waitRoot, nil, beforeMergeAnswered("c-gone-1", headOne, dispatch.PassStandsNo, dispatch.PassStandsReasonFail),
		beforeMergeAnswered("c-gone-2", headOne, dispatch.PassStandsNo, dispatch.PassStandsReasonFail),
		beforeMergeAnswered("c-gone-3", headOne, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult), kept)
	first.Approval = &before
	rig.read(waitRoot, first)
	rig.started(waitRoot, changeGeneration, 1)
	queued = changeInImplementing(t, rig)
	if rows := rig.defectRows(waitRoot); len(rows) != 2 || rows[0].check != "c-gone-1" || rows[1].check != "c-gone-2" ||
		rows[0].carriedBy != changeGeneration || rows[1].carriedBy != changeGeneration {
		t.Fatalf("the reasons of %s before the version = %+v, want the fails of c-gone-1 and c-gone-2 carried by change %d", waitRoot, rows, changeGeneration)
	}
	rig.ranOut(waitRoot, "close_read")
	rig.fact(intake.DispatchArtifact{Key: waitRoot, ArtifactID: waitDocument, Kind: intake.DispatchArtifactVersion, Version: 78, Mark: record.EventMark{Seq: 20}})
	if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || reads[0].nextAt.After(rig.now) {
		t.Fatalf("the close_read rows after the version that removes the carried checks = %+v, want one due now, at %s", reads, rig.now)
	}
	draft = before
	draft.Current = v78
	return rig, queued, kept, draft, v78
}

var removalBaselines = []struct {
	name     string
	approved int
}{{"a_person_approved_the_checks", 77}, {"no_person_approved_a_version", 0}}

func TestAnUnapprovedVersionThatRemovesTheCarriedChecksLeavesTheChangeRunning(t *testing.T) {
	t.Parallel()
	for _, baseline := range removalBaselines {
		t.Run(baseline.name, func(t *testing.T) {
			t.Parallel()
			rig, queued, kept, approval, _ := removalOfCarriedChecks(t, baseline.approved)
			draft := answerOf(waitRoot, nil, kept)
			draft.Approval = &approval
			rig.runQueuedRead(waitRoot, draft)
			if got := rig.issue(waitRoot); got.Phase != phase.Implementing || got.NextChange != changeGeneration {
				t.Fatalf("%s after the read of the version no person approved stands in %s with change %d, want implementing with change %d open",
					waitRoot, got.Phase, got.NextChange, changeGeneration)
			}
			if ended := rig.stored(waitRoot).Ended; ended != nil {
				t.Fatalf("the stored wait's end after the read of the version no person approved = %+v, want none", ended)
			}
			if !queuedStepStands(t, rig, queued) {
				t.Fatalf("the implementer's queued task after the read of the version no person approved is gone, want it standing")
			}
		})
	}
}

func TestAnApprovedVersionThatRemovesTheCarriedChecksEndsTheChange(t *testing.T) {
	t.Parallel()
	for _, baseline := range removalBaselines {
		t.Run(baseline.name, func(t *testing.T) {
			t.Parallel()
			rig, queued, kept, _, v78 := removalOfCarriedChecks(t, baseline.approved)
			rig.ranOut(waitRoot, "close_read")
			rig.fact(intake.DispatchArtifact{Key: waitRoot, ArtifactID: waitDocument, Kind: intake.DispatchArtifactApproved, Version: 78,
				Actor: askPerson, Mark: record.EventMark{Seq: 21}})
			if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || reads[0].nextAt.After(rig.now) {
				t.Fatalf("the close_read rows after a person approved the version that removes the carried checks = %+v, want one due now, at %s", reads, rig.now)
			}
			approved := answerOf(waitRoot, nil, kept)
			approved.Approval = &record.CheckApproval{Version: 78, Approved: v78, Current: v78}
			rig.runQueuedRead(waitRoot, approved)
			if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Generation != changeGeneration || got.NextChange != 0 {
				t.Fatalf("%s after the read of the approved version stands in %s at generation %d with change %d open, want verifying at generation %d with no change open",
					waitRoot, got.Phase, got.Generation, got.NextChange, changeGeneration)
			}
			if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
				t.Fatalf("the stored wait's end = %+v, want change %d ended with no pull request", ended, changeGeneration)
			}
			if queuedStepStands(t, rig, queued) {
				t.Fatalf("the implementer's queued task of the ended change still stands, want it gone")
			}
			rig.seedCheck(waitRoot, changeGeneration, waitRootMerge, record.CheckRecorded)
			rig.now = rig.now.Add(time.Second)
			rig.runQueuedRead(waitRoot, approved)
			if got := rig.issue(waitRoot); got.Phase != phase.Done {
				t.Fatalf("approved removal and production pass left %s in %s with wait %s", waitRoot, got.Phase, got.CloseWait)
			}
			closedOnChecks(t, rig, waitRoot)
		})
	}
}
