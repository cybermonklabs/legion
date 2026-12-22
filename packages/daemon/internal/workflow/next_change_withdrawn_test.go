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

// queuedStepStands reads the same run and task fence used by the outbox and supervisor.
func queuedStepStands(t *testing.T, rig *waitRig, start record.SuperviseRequest) bool {
	t.Helper()
	token := startClaim(t, waitRoot, start)
	var stands bool
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		stands, err = record.NewStore().StepStands(t.Context(), tx, waitRoot, start.Generation, token, start.Phase)
		return err
	})
	return stands
}

// changeInImplementing stands the rig's open next change in implementing as the daemon moves it:
// the owner gives the change a plan whose first step is the implementer's, and the change's first
// step starts that phase and queues the implementer's task, whose start row it answers.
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
// task queued. The change ends only at a fresh read of its checks (changeUnresolved), and the newest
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
// Tick and boot recovery also cover a held/task-stopped change whose last reason was already
// withdrawn, with no queued or countable read. Only a read recovery queues can answer. A stale
// answer reaches the existing backoff before a fresh one ends the change and marks its stopped
// task done. Another open reason preserves the hold. Parked changes stay parked through both entries.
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
			// Both the outbox and supervisor use the stored run's step fence.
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
				// Recovery begins after the withdrawal committed, with no read left to run.
				// The stored read belongs to the preceding generation, not this change.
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
					// A successful stale answer finishes that row, and the change's judge queues the
					// retry on its backoff.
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
					// Old rows may remain, but neither the outbox nor delivery may start them.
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

func TestANextChangeWithTwoOpenTaskPullRequestsStaysOpenAfterItsLastReasonIsWithdrawn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		pulls  bool
		at     phase.Phase
		change uint64
	}{
		{name: "no pull requests", at: phase.Verifying},
		{name: "two open pull requests", pulls: true, at: phase.Implementing, change: changeGeneration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			mergedRoot(t, rig)
			defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
			passingRead := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
			rig.read(waitRoot, passingRead)
			rig.started(waitRoot, changeGeneration, 1)

			seedTasks(t, rig.pool, waitRoot, changeGeneration,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"},
					merges: true, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"},
					merges: true, state: record.TaskRunning, place: stepPlace(1)})
			if tc.pulls {
				for i, task := range []string{"a", "b"} {
					branch := claim.IssueBranch(waitRoot) + "." + task
					seedTaskBranch(t, rig.pool, waitRoot, task, branch)
					seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo,
						Number: 101 + i, Branch: branch, Base: "main", HeadSHA: headOne, Failing: []string{}})
				}
			}

			rig.withdraw(waitRoot, defect, "The original report was mistaken.")
			rig.readAt(waitRoot, changeGeneration, passingRead)
			if got := rig.issue(waitRoot); got.Phase != tc.at || got.NextChange != tc.change {
				t.Fatalf("%s stands in %s with open change %d; want %s with open change %d", waitRoot, got.Phase, got.NextChange, tc.at, tc.change)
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
// change ends with no pull request only at a fresh read (changeUnresolved). Here the change stands in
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

// A new version or a person's approval of the Verification document the newest read names asks
// for a read of the checks of an issue whose next change is open, as it does in verifying
// (verificationChanged): a version can reword or drop a check whose fail is a reason the change
// carries, and that reason resolves only at a fresh read (changeUnresolved). Here the change carries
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
		rig.fact(intake.DispatchArtifact{Key: waitRoot, ArtifactID: waitDocument, Kind: kind, Version: 2, Actor: askPerson, Mark: record.EventMark{Seq: int64(10 + i)}})
		if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || reads[0].nextAt.After(rig.now) {
			t.Fatalf("the close_read rows after the Verification document's %s = %+v, want one due now, at %s", kind, reads, rig.now)
		}
	}
}

// removalOfCarriedChecks stands the root at the point where a version of its Verification document
// removes the checks whose fails its open next change carries. The read after the merge fails
// before_merge checks c-gone-1 and c-gone-2, has no result for c-gone-3 and passes c-kept, with
// version 77 holding all four: approved is 77 where a person approved it, and 0 where no person
// approved any version. The change starts carrying the two fails, and the owner's plan stands it in
// implementing with the implementer's task queued. Version 78 removes the three failing checks. It
// answers the queued start, the passing c-kept, the approval version 78's read holds before a person
// approves it, and version 78's check blocks.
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

// removalBaselines are the two approvals version 77 can stand on: a person approved it, or no person
// approved any version.
var removalBaselines = []struct {
	name     string
	approved int
}{{"a_person_approved_the_checks", 77}, {"no_person_approved_a_version", 0}}

// A version of the Verification document that no person approved changes no check, so its removal
// of the checks an open next change carries resolves none of their reasons, whether or not a person
// approved an earlier version: the read it asks for leaves the change open in implementing and the
// implementer's queued task standing.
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

// A person's approval of the version that removes the checks an open next change carries asks for a
// read, and that read, whose approved version no longer holds them, resolves their reasons with no
// result recorded, whether or not a person approved an earlier version: the change ends with no pull
// request, and no worker gets its queued task.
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
