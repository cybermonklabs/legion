package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const (
	firstBlocker  = "LEGION-310"
	secondBlocker = "LEGION-311"
)

func applyBlockerFact(t *testing.T, rig wakeRig, id string, fact intake.Fact) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "dispatch", id, fact,
		blockers.NewMirror(rig.engine.store, "LEGION"), rig.engine, admissionStub{}, WaitReconciler{Engine: rig.engine}); err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
}

func blockerMoves(t *testing.T, rig wakeRig, key, status string, seq int64) {
	t.Helper()
	kind := "issue.updated"
	if status == "done" {
		kind = "issue.closed"
	}
	applyBlockerFact(t, rig, fmt.Sprintf("%s-%s-%d", key, status, seq),
		intake.DispatchIssue{Key: key, Seq: seq, Type: kind, Status: status, Title: key, Rank: "V"})
}

func declareBlockedWait(t *testing.T, rig wakeRig, blockedBy ...string) record.Run {
	t.Helper()
	mirrorChild(t, rig.pool, "LEGION-208", "", "in_progress", 1, blockedBy...)
	for _, blocker := range blockedBy {
		mirrorChild(t, rig.pool, blocker, "", "in_progress", 1)
	}
	run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, wakeToken(t, claim.RoleImplementer))
	run = declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "blocked-wait", wakeAt)
	if !slices.Equal(run.Wait.Blockers, blockedBy) {
		t.Fatalf("the declaration recorded blockers %v, want %v", run.Wait.Blockers, blockedBy)
	}
	return run
}

func waitStands(t *testing.T, rig wakeRig, run record.Run) {
	t.Helper()
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none while the wait stands", starts)
	}
	if kept := runWaitOf(t, rig.pool, run.Ref); kept.Wait == nil || kept.Wait.ID != run.Wait.ID || kept.Wait.EndedAt != nil {
		t.Fatalf("the wait = %+v, want %s standing", kept.Wait, run.Wait.ID)
	}
}

func oneBlockerWake(t *testing.T, rig wakeRig, run record.Run) {
	t.Helper()
	starts := superviseRowsOf(t, rig.pool, run.Ref.Issue(), "start")
	starts = slices.DeleteFunc(starts, func(start record.SuperviseRequest) bool { return start.ResumeTask && start.WaitID == "" })
	if len(starts) != 1 || starts[0].Role != run.Role || starts[0].WaitID != run.Wait.ID {
		t.Fatalf("start rows = %+v, want one %s wake for wait %s", starts, run.Role, run.Wait.ID)
	}
	for _, name := range append([]string{run.Wait.ID, run.Wait.WaitingOn}, run.Wait.Blockers...) {
		if !strings.Contains(starts[0].Task, name) {
			t.Fatalf("the wake task = %q, want it to name %q", starts[0].Task, name)
		}
	}
}

func waitRefresh(t *testing.T, rig wakeRig, readMerges bool) blockers.WaitReads {
	t.Helper()
	var reads blockers.WaitReads
	inFactTx(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reads, err = blockers.WaitedOn(ctx, tx, rig.engine.store, "LEGION", nil, rig.clock.Now(), readMerges)
		return err
	})
	return reads
}

func currentDelivery(t *testing.T, rig wakeRig, blocker string) *record.BlockerMerge {
	t.Helper()
	var rows map[string]blockers.Row
	inFactTx(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = blockers.Load(ctx, tx, rig.engine.store, "LEGION", []string{blocker})
		return err
	})
	return rows[blocker].Merge
}

func TestADeclaredWaitEndsOnceWhenTheLastOfItsBlockersStopsBlocking(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		last func(t *testing.T, rig wakeRig, run record.Run)
	}{
		{"the second blocker closes", func(t *testing.T, rig wakeRig, _ record.Run) { blockerMoves(t, rig, secondBlocker, "done", 2) }},
		{"the second blocker is iced, comes back and closes", func(t *testing.T, rig wakeRig, run record.Run) {
			blockerMoves(t, rig, secondBlocker, "icebox", 2)
			waitStands(t, rig, run)
			blockerMoves(t, rig, secondBlocker, "todo", 3)
			blockerMoves(t, rig, secondBlocker, "done", 4)
		}},
		{"the link to the second blocker is removed", func(t *testing.T, rig wakeRig, _ record.Run) {
			applyBlockerFact(t, rig, "unlinked", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.updated",
				Status: "in_progress", Title: "root", Rank: "U", Blockers: []string{firstBlocker}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
			blockerMoves(t, rig, firstBlocker, "done", 2)
			waitStands(t, rig, run)

			tc.last(t, rig, run)
			oneBlockerWake(t, rig, run)
			kept := runWaitOf(t, rig.pool, run.Ref)
			if kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != record.WaitBlockersFinished {
				t.Fatalf("the wait = %+v, want it ended because its blockers finished", kept.Wait)
			}

			blockerMoves(t, rig, firstBlocker, "in_progress", 3)
			blockerMoves(t, rig, firstBlocker, "done", 4)
			oneBlockerWake(t, rig, run)
		})
	}
}

func TestADeclaredWaitOfASlotlessMergerEndsOnTheLastPlannedMerge(t *testing.T) {
	t.Parallel()
	const issue, repo = "LEGION-208", "acme/widgets"
	rig := newWakeRig(t)
	rig.engine.store = record.NewStoreWithBlockerMerges("LEGION", 5*time.Minute, rig.clock.Now)
	root := issueRecord(t, rig.pool, issue)
	root.Status = "retro"
	seedAt(t, rig.pool, *root, phase.Merging)
	seedWakeClaimOf(t, rig.pool, issue, claim.RoleMerger, "session-merger", wakeIssueGeneration)
	mirrorChild(t, rig.pool, issue, "", "retro", 1, firstBlocker, secondBlocker)
	mirrorChild(t, rig.pool, firstBlocker, "", "in_progress", 1)
	mirrorChild(t, rig.pool, secondBlocker, "", "in_progress", 1)
	if reads := waitRefresh(t, rig, true).MergeReads; reads[firstBlocker] != nil {
		t.Fatalf("merge reads before the wait = %v, want none of %s: a merging issue without a slot binding keeps no slot", reads, firstBlocker)
	}
	run := claimRunOf(t, rig.pool, issue, wakeIssueGeneration, wakeToken(t, claim.RoleMerger))
	run = declareWaitOn(t, rig.pool, rig.engine, run, "session-merger", "merge-wait", wakeAt)
	if reads := waitRefresh(t, rig, true).MergeReads; !slices.Equal(reads[firstBlocker], []string{issue}) {
		t.Fatalf("merge reads = %v, want %s read for the waiting merger of %s", reads, firstBlocker, issue)
	}

	tasks := []string{"schema", "api"}
	read := record.BlockerMerge{Issue: firstBlocker, Seq: 1, Known: true, Repo: repo, CreatedAt: wakeAt,
		Plans:      []record.BlockerPlan{{Generation: 1, MadeAt: wakeAt, Merging: tasks, NeedsKnown: true}},
		Dependents: []record.BlockerDependent{{Key: issue, LinkedAt: wakeAt}}}
	for i, task := range tasks {
		started := rig.clock.Now()
		rig.clock.now = started.Add(time.Minute)
		read.ReadAt = rig.clock.Now()
		read.Merges = append(read.Merges, record.BlockerTaskMerge{Generation: 1, Task: task, Repo: repo, Number: i + 1, StartedAt: started})
		read.Pulls = append(read.Pulls, record.BlockerPull{Repo: repo, Number: i + 1, Attributed: true, HeadRepo: repo,
			Branch: task, Base: "main", DefaultBranch: "main", State: record.PullRequestMerged,
			CreatedAt: started, MergedAt: read.ReadAt, ClosedAt: read.ReadAt})
		applyBlockerFact(t, rig, "merged-"+task, intake.ControllerTick{BlockerMerges: []record.BlockerMerge{read}})
		waitStands(t, rig, run)
		if i == 0 && !slices.Equal(waitRefresh(t, rig, true).MergeReads[firstBlocker], []string{issue}) {
			t.Fatal("an intermediate merge stopped the refresh of the first blocker")
		}
	}
	rig.clock.now = rig.clock.Now().Add(10 * time.Minute)
	if currentDelivery(t, rig, firstBlocker) != nil {
		t.Fatal("the first delivery is still fresh")
	}
	if reads := waitRefresh(t, rig, true).MergeReads; reads[firstBlocker] != nil || !slices.Equal(reads[secondBlocker], []string{issue}) {
		t.Fatalf("remaining merge reads = %v, want only %s", reads, secondBlocker)
	}
	read.Issue, read.ReadAt = secondBlocker, rig.clock.Now()
	for i := range read.Pulls {
		read.Pulls[i].Number += len(tasks)
		read.Merges[i].Number = read.Pulls[i].Number
	}
	applyBlockerFact(t, rig, "second-merged", intake.ControllerTick{BlockerMerges: []record.BlockerMerge{read}})
	oneBlockerWake(t, rig, run)
	blockerMoves(t, rig, firstBlocker, "done", 2)
	oneBlockerWake(t, rig, run)
}

func TestADeclaredWaitRefreshesForeignBlockersWhileAnotherTaskWorks(t *testing.T) {
	t.Parallel()
	const issue, foreign = "LEGION-208", "OTHER-1"
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedTasks(t, pool, issue, wakeIssueGeneration,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskRunning, place: stepPlace(1)})
	})
	mirrorChild(t, rig.pool, issue, "", "in_progress", 1, foreign)
	token := wakeToken(t, claim.RoleImplementer)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: issue, Role: claim.RoleImplementer, Claim: token, StepTask: "a", StepPlace: 1})
	seedRun(t, rig.pool, issue, wakeIssueGeneration, "a", 1, token, true)
	run := seedEntry(t, rig.pool, issue, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Do a."}, wakeAt)
	checkForeignBlockerWake(t, rig, run, "session-implementer", foreign)
}

func TestADeclaredWaitInAClosedRetroRefreshesForeignBlockers(t *testing.T) {
	t.Parallel()
	const issue, foreign = "LEGION-209", "OTHER-1"
	rig := newWakeRig(t)
	run := seedNoPhaseRetroWait(t, rig.pool, issue, "LEGION-208", "session-retro", "initial")
	child := issueRecord(t, rig.pool, issue)
	child.Status, child.OwnState = "done", record.IssueDone
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return rig.engine.store.PutStanding(t.Context(), tx, *child, record.PhaseCopy{Phase: phase.Done})
	})
	mirrorChild(t, rig.pool, issue, "LEGION-208", "done", 1, foreign)
	checkForeignBlockerWake(t, rig, run, "session-retro", foreign)
}

func checkForeignBlockerWake(t *testing.T, rig wakeRig, run record.Run, session, foreign string) {
	t.Helper()
	observe := func(seq int64, status string) {
		t.Helper()
		applyBlockerFact(t, rig, "foreign-"+status, intake.ControllerTick{Observed: []intake.IssueStatus{{
			Key: foreign, Project: "OTHER", Seq: seq, Status: status,
		}}})
	}
	observe(1, "in_progress")
	run = declareWaitOn(t, rig.pool, rig.engine, run, session, "foreign", wakeAt)
	if reads := waitRefresh(t, rig, false); !slices.Contains(reads.IssueKeys, foreign) || len(reads.MergeReads) != 0 {
		t.Fatalf("status-only refresh = %+v, want the foreign blocker", reads)
	}
	if reads := waitRefresh(t, rig, true); !slices.Equal(reads.MergeReads[foreign], []string{run.Ref.Issue()}) {
		t.Fatalf("merge refresh = %+v, want the waiting worker's dependency", reads)
	}
	observe(2, "done")
	oneBlockerWake(t, rig, run)
}

func TestADeclaredWaitForABlockerWithNoMergesNeedsItsClose(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.engine.store = record.NewStoreWithBlockerMerges("LEGION", time.Hour, rig.clock.Now)
	run := declareBlockedWait(t, rig, firstBlocker)
	applyBlockerFact(t, rig, "no-merges", intake.ControllerTick{BlockerMerges: []record.BlockerMerge{{
		Issue: firstBlocker, Seq: 1, Known: true, ReadAt: wakeAt,
		Plans: []record.BlockerPlan{{Generation: 1, MadeAt: wakeAt, NeedsKnown: true}},
	}}})
	if read := currentDelivery(t, rig, firstBlocker); read == nil || !read.Known {
		t.Fatalf("the delivery read of %s = %+v, want the current known read", firstBlocker, read)
	}
	waitStands(t, rig, run)
	blockerMoves(t, rig, firstBlocker, "done", 2)
	oneBlockerWake(t, rig, run)
}

func TestADeclaredWaitStandsWhileABlockerIsStillOpen(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
	blockerMoves(t, rig, secondBlocker, "done", 2)
	blockerMoves(t, rig, firstBlocker, "in_review", 2)
	waitStands(t, rig, run)
}

func TestADeclaredWaitWithNoUnfinishedBlockerIsLeftToItsTime(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	mirrorChild(t, rig.pool, "LEGION-208", "", "in_progress", 1, firstBlocker)
	mirrorChild(t, rig.pool, firstBlocker, "", "done", 1)
	run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, wakeToken(t, claim.RoleImplementer))
	run = declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "unblocked-wait", wakeAt)
	if run.Wait.Blockers != nil {
		t.Fatalf("the declaration recorded blockers %v, want none: its one blocker was done", run.Wait.Blockers)
	}
	mirrorChild(t, rig.pool, secondBlocker, "", "in_progress", 1)
	applyBlockerFact(t, rig, "linked", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: "root", Rank: "U", Blockers: []string{firstBlocker, secondBlocker}})
	blockerMoves(t, rig, secondBlocker, "done", 2)
	waitStands(t, rig, run)
}

func TestADeclaredWaitOfAHeldIssueWakesNothingWhenItsBlockersFinish(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return recordtest.SeedHeldTask(t.Context(), tx, run.Ref.Task(), record.HoldEscalated)
	})
	blockerMoves(t, rig, firstBlocker, "done", 2)
	blockerMoves(t, rig, secondBlocker, "done", 2)
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none for a held issue", starts)
	}
	if kept := runWaitOf(t, rig.pool, run.Ref); kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != "step no longer open" {
		t.Fatalf("the held issue's wait = %+v, want it ended by its hold, not by its blockers", kept.Wait)
	}
}

func TestAPausedProjectKeepsTheWaitUntilThePauseEnds(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	seedSlot(t, rig.pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: wakeAt.Add(-time.Hour)})
	run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
	seedGivenEntry(t, rig.pool, run.Claim, run.Entry.Entry)
	pause := openWakePause(t, rig.pool, wakeAt)
	blockerMoves(t, rig, firstBlocker, "done", 2)
	blockerMoves(t, rig, secondBlocker, "done", 2)
	waitStands(t, rig, run)

	if _, err := rig.pool.Exec(context.Background(), `update project_pauses set ended_at = $2, ended_by_kind = 'operator',
		ended_by_session = '' where id = $1`, pause, wakeAt.Add(time.Minute)); err != nil {
		t.Fatalf("end the pause: %v", err)
	}
	applyBlockerFact(t, rig, "resumed", intake.ProjectResumed{Pause: pause})
	oneBlockerWake(t, rig, run)
}
