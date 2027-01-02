package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const deployPlan = "7d1f3a52-8c64-4e0b-9b27-5a3e1c9d0f48"

func deployView(issue record.Issue, revision int64, before, during time.Time) dispatch.WorkflowSnapshot {
	task := func(id, role string) dispatch.WorkflowTask { return dispatch.WorkflowTask{ID: id, Role: role} }
	built, work := task("built", "implementer"), task("work", "implementer")
	reason := "the check moved into work"
	return dispatch.WorkflowSnapshot{
		Issue: issue.Key, Project: issue.Project, Open: true, Status: "in_progress", Labeled: true, Revision: revision,
		Plan: &dispatch.WorkflowPlan{ID: deployPlan, Generation: 1, Source: "owner", Version: new(3),
			Tasks: []dispatch.WorkflowTask{built, task("halted", "tester"), task("late", "reviewer"), work, task("spare", "tester")}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "built", Key: "built-block", Role: "implementer", Authored: true, Attempt: "run-built", LastMovedAt: &before},
			{ID: "halted", Key: "halted-block", Role: "tester", Authored: true, ClosedAt: &before, ReleaseID: "release-of-halted"},
			{ID: "late", Key: "late-block", Role: "reviewer", Authored: true, ClosedAt: &during, ReleaseID: "release-of-late"},
			{ID: "work", Key: "work-block", Role: "implementer", Authored: true, Attempt: "run-work"},
			{ID: "spare", Key: "spare-block", Role: "tester", Authored: true},
			{ID: "dropped", Key: "dropped-block", Role: "tester", Authored: true, Cancelled: true, CancelReason: &reason,
				Cancellation: &dispatch.WorkflowTaskCancellation{PlanID: deployPlan, Version: new(int64(2))}},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "run-built", Task: "built", TaskKey: "built-block", Definition: built, Current: true, PassStands: true},
			{ID: "run-work", Task: "work", TaskKey: "work-block", Definition: work, Current: true},
		},
	}
}

func deployViewAfter(issue record.Issue, revision int64, before, during, after time.Time) dispatch.WorkflowSnapshot {
	snapshot := deployView(issue, revision, before, during)
	reason := "spare is not needed"
	snapshot.Plan.Version, snapshot.Plan.Tasks = new(4), snapshot.Plan.Tasks[:4]
	snapshot.Tasks[3].LastMovedAt = &after
	snapshot.Tasks[4] = dispatch.WorkflowTaskSlot{ID: "spare", Key: "spare-block", Role: "tester", Authored: true, Cancelled: true,
		CancelReason: &reason, Cancellation: &dispatch.WorkflowTaskCancellation{PlanID: deployPlan, Version: new(int64(4))}}
	snapshot.Attempts[1].PassStands = true
	return snapshot
}

func bootTaskEndRelease(t *testing.T, pool *store.Pool, project, run string) {
	t.Helper()
	w := &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: project}, projectID: "legion",
		dispatchProject: project, log: quietLogger(),
		engine: workflow.New(record.NewStore(), workflow.Config{Project: project}, quietLogger(), workflowtest.Core)}
	if err := w.recordBoot(t.Context(), openOutboxStore(t, pool), run, api.Settings{}); err != nil {
		t.Fatalf("boot this release on the database of %s: %v", project, err)
	}
}

func recordReleaseBeforeBoot(t *testing.T, pool *store.Pool, project string, started, stopped time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into daemon_boot (project, started_at, stopped_at) values ($1, $2, $3)`,
		project, started, stopped); err != nil {
		t.Fatalf("record a boot of the release before, stopped at %s: %v", stopped, err)
	}
}

func deployIssue(t *testing.T, pool *store.Pool, records record.Store, key string) (record.Issue, func(dispatch.WorkflowSnapshot), func() []record.NoticeTaskFinished) {
	t.Helper()
	issue := podIssueRecord()
	issue.Key, issue.Tree, issue.Rank, issue.HandedOver, issue.LastDispatchSeq = key, key, key, true, 12
	putOutboxIssue(t, pool, records, issue)
	read := func(view dispatch.WorkflowSnapshot) {
		t.Helper()
		reconcileRestoredSlot(t, pool, records, issue, view, view.Revision)
	}
	told := func() []record.NoticeTaskFinished {
		t.Helper()
		var ends []record.NoticeTaskFinished
		for _, notice := range writtenNotices(t, pool, issue.Key, taskFinishedKind) {
			if notice.TaskFinished == nil || notice.TaskFinished.Mark == "" {
				t.Fatalf("a task-finished notice of %s carries no end or no mark: %+v", issue.Key, notice)
			}
			end := endWithoutMark(*notice.TaskFinished)
			end.Cancellation = nil
			ends = append(ends, end)
		}
		return ends
	}
	return issue, read, told
}

// TestTheDeployTellsNoTaskEndThatEndedBeforeIt: the first boot of the release that tells task
// ends finds plans that already hold ends. An end the release before could see, one that ended
// before it stopped, is no news: the deploy tells no done, no cancelled and no stopped end of it,
// and spends each end's mark, so no later read tells it either. A stop that happened while no
// daemon ran, after the release before stopped, is told, and so is every end after the deploy's
// first read of the issue, a cancellation too, which Dispatch names no time of. The marks are
// spelled out here, not built the way the daemon builds them.
func TestTheDeployTellsNoTaskEndThatEndedBeforeIt(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	recordOutboxWrites(t, pool)
	issue, read, told := deployIssue(t, pool, records, pauseIssue)
	now := time.Now().UTC().Truncate(time.Microsecond)
	stopped := now.Add(-time.Hour)
	recordReleaseBeforeBoot(t, pool, issue.Project, stopped.Add(-24*time.Hour), stopped)
	bootTaskEndRelease(t, pool, issue.Project, "4b8e2f61-0c3d-4a97-8e15-6d2c9b7a3f04")
	before, during, after := stopped.Add(-time.Minute), stopped.Add(time.Minute), now.Add(time.Minute)

	first := deployView(issue, 11, before, during)
	read(first)
	lateStopped := record.NoticeTaskFinished{Task: "late", Generation: 1, Ended: "stopped"}
	if got := told(); !slices.Equal(got, []record.NoticeTaskFinished{lateStopped}) {
		t.Fatalf("the deploy's first read told %+v, want only %+v: built passed, halted stopped and dropped was cancelled before the release before stopped, and late stopped after it",
			got, lateStopped)
	}
	for _, mark := range []string{
		issue.Key + "/done/built-block/run-built",
		issue.Key + "/stopped/halted-block/release-of-halted",
		issue.Key + "/dropped-block/cancellation/" + deployPlan + "/2",
		issue.Key + "/stopped/late-block/release-of-late",
	} {
		if !taskEndMarkSpent(t, pool, records, mark) {
			t.Errorf("the deploy's first read left the mark %s unspent, want every end it read spent", mark)
		}
	}
	read(first)
	if got := told(); !slices.Equal(got, []record.NoticeTaskFinished{lateStopped}) {
		t.Fatalf("a second read of the same ends told %+v, want still only %+v", got, lateStopped)
	}

	later := deployViewAfter(issue, 12, before, during, after)
	read(later)
	read(later)
	want := []record.NoticeTaskFinished{lateStopped, {Task: "spare", Generation: 1, Ended: "cancelled"}, {Task: "work", Generation: 1, Ended: "done"}}
	if got := told(); !slices.Equal(got, want) {
		t.Fatalf("the ends after the deploy's first read told %+v, want %+v: each ended after the deploy read the issue", got, want)
	}
}

// TestAnEndAfterTheDeployIsToldOnceAtTheFirstReadOfItsIssue: a task stops after the deploy's boot
// and before the daemon first reads its issue. That first read tells the stop, and tells it once,
// while it tells no end from before the release before stopped.
func TestAnEndAfterTheDeployIsToldOnceAtTheFirstReadOfItsIssue(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	recordOutboxWrites(t, pool)
	issue, read, told := deployIssue(t, pool, records, pauseIssue)
	stopped := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	recordReleaseBeforeBoot(t, pool, issue.Project, stopped.Add(-24*time.Hour), stopped)
	bootTaskEndRelease(t, pool, issue.Project, "4b8e2f61-0c3d-4a97-8e15-6d2c9b7a3f04")
	view := deployView(issue, 11, stopped.Add(-time.Minute), time.Now().UTC().Truncate(time.Microsecond))
	read(view)
	read(view)
	lateStopped := record.NoticeTaskFinished{Task: "late", Generation: 1, Ended: "stopped"}
	if got := told(); !slices.Equal(got, []record.NoticeTaskFinished{lateStopped}) {
		t.Fatalf("two reads of %s, the first after late stopped after the deploy, told %+v, want %+v once: built, halted and dropped ended before the release before stopped",
			issue.Key, got, lateStopped)
	}
}

// TestAnAttestedTaskDoneAfterTheDeployIsToldAtTheFirstReadOfItsIssue: a task passed before the
// release before stopped, and the task that attests it passed only after that stop, so Dispatch read
// the task done only after it. The first read of the issue after the deploy tells that end beside the
// attesting task's own: the end is dated by the last move of the slots that attest it, not by the
// move of its own slot alone, which the attestation does not move.
func TestAnAttestedTaskDoneAfterTheDeployIsToldAtTheFirstReadOfItsIssue(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	recordOutboxWrites(t, pool)
	issue, read, told := deployIssue(t, pool, records, pauseIssue)
	stopped := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	recordReleaseBeforeBoot(t, pool, issue.Project, stopped.Add(-24*time.Hour), stopped)
	bootTaskEndRelease(t, pool, issue.Project, "4b8e2f61-0c3d-4a97-8e15-6d2c9b7a3f04")
	passed, attested := stopped.Add(-time.Minute), stopped.Add(time.Minute)
	built := dispatch.WorkflowTask{ID: "built", Role: "implementer"}
	check := dispatch.WorkflowTask{ID: "check", Role: "implementer", Attests: []string{"built"}}
	read(dispatch.WorkflowSnapshot{
		Issue: issue.Key, Project: issue.Project, Open: true, Status: "in_progress", Labeled: true, Revision: 11,
		Plan: &dispatch.WorkflowPlan{ID: deployPlan, Generation: 1, Source: "owner", Version: new(3), Tasks: []dispatch.WorkflowTask{built, check}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "built", Key: "built-block", Role: "implementer", Authored: true, State: "done", Attempt: "run-built", LastMovedAt: &passed},
			{ID: "check", Key: "check-block", Role: "implementer", Authored: true, State: "done", Attempt: "run-check", LastMovedAt: &attested},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "run-built", Task: "built", TaskKey: "built-block", Definition: built, Current: true, PassStands: true},
			{ID: "run-check", Task: "check", TaskKey: "check-block", Definition: check, Current: true, PassStands: true},
		},
	})
	want := []record.NoticeTaskFinished{{Task: "built", Generation: 1, Ended: "done"}, {Task: "check", Generation: 1, Ended: "done"}}
	if got := told(); !slices.Equal(got, want) {
		t.Fatalf("the deploy's first read of %s told %+v, want %+v: check attested built after the release before stopped, so Dispatch read built done after it",
			issue.Key, got, want)
	}
}

// TestARollForwardTellsNoTaskEndTheFirstDeployPassedOver: after the first deploy, a rollback runs
// the release before again, and a roll-forward boots this release once more. The roll-forward
// tells nothing the first deploy passed over: the issue it read tells nothing new, and an issue it
// reads for the first time tells no end from before the first deploy. That issue's stop while the
// release before ran again is told, as an end the rollback delayed: the roll-forward reads the ends
// from the time the first deploy did, the first stop of the release before, not from its second.
func TestARollForwardTellsNoTaskEndTheFirstDeployPassedOver(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	recordOutboxWrites(t, pool)
	first, readFirst, toldFirst := deployIssue(t, pool, records, pauseIssue)
	second, readSecond, toldSecond := deployIssue(t, pool, records, "LEGION-9402")
	now := time.Now().UTC().Truncate(time.Microsecond)
	stopped, stoppedAgain := now.Add(-2*time.Hour), now.Add(time.Hour)
	recordReleaseBeforeBoot(t, pool, first.Project, stopped.Add(-24*time.Hour), stopped)
	bootTaskEndRelease(t, pool, first.Project, "4b8e2f61-0c3d-4a97-8e15-6d2c9b7a3f04")
	view := deployView(first, 11, stopped.Add(-time.Minute), stopped.Add(-time.Second))
	readFirst(view)
	if got := toldFirst(); len(got) != 0 {
		t.Fatalf("the first deploy's read of %s told %+v, want nothing: every end there came before the release before stopped", first.Key, got)
	}

	runFirstAttemptWayBack(t, pool)
	recordReleaseBeforeBoot(t, pool, first.Project, now.Add(time.Minute), stoppedAgain)
	rollForwardOverFirstAttempt(t, pool)
	bootTaskEndRelease(t, pool, first.Project, "9a31c7e2-5d48-4b06-b2f9-0e6a8c4d1b73")

	readFirst(view)
	if got := toldFirst(); len(got) != 0 {
		t.Fatalf("after the roll-forward the read of %s told %+v, want nothing", first.Key, got)
	}
	readSecond(deployView(second, 11, stopped.Add(-time.Minute), now.Add(30*time.Minute)))
	lateStopped := record.NoticeTaskFinished{Task: "late", Generation: 1, Ended: "stopped"}
	if got := toldSecond(); !slices.Equal(got, []record.NoticeTaskFinished{lateStopped}) {
		t.Fatalf("after the roll-forward the first read of %s told %+v, want only %+v: built, halted and dropped ended before the first deploy, late while the release before ran again",
			second.Key, got, lateStopped)
	}
}
