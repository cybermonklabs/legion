package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/wait"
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

func waitRefresh(t *testing.T, rig wakeRig) blockers.WaitReads {
	t.Helper()
	var reads blockers.WaitReads
	inFactTx(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reads, err = blockers.WaitedOn(ctx, tx, rig.engine.store, "LEGION", nil, rig.clock.Now())
		return err
	})
	return reads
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
	if reads := waitRefresh(t, rig); !slices.Contains(reads.IssueKeys, foreign) {
		t.Fatalf("status refresh = %+v, want the foreign blocker", reads)
	}
	observe(2, "done")
	oneBlockerWake(t, rig, run)
}

const hiddenBlocker = "OTHER-1"

func declareWaitOnHiddenBlocker(t *testing.T, rig wakeRig, beside ...string) record.Run {
	t.Helper()
	blockedBy := append(beside, hiddenBlocker)
	mirrorChild(t, rig.pool, "LEGION-208", "", "in_progress", 1, blockedBy...)
	for _, blocker := range beside {
		mirrorChild(t, rig.pool, blocker, "", "in_progress", 1)
	}
	hiddenBlockerShown(t, rig, 1, "in_progress")
	run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, wakeToken(t, claim.RoleImplementer))
	result := applyWaitFacts(t, rig.pool, rig.engine, "declare:hidden-wait", intake.WaitDeclared{
		Run: run.Ref, Claim: run.Claim, Generation: claimGenerationOf(t, rig.pool, run.Claim), Session: "session-implementer", ID: "hidden-wait",
		WaitingOn: "the close of " + hiddenBlocker, At: wakeAt, WakeAt: wakeAt.Add(time.Hour), TakenEntry: run.Entry.Entry, TakenDelivery: "taken-delivery",
	})
	if result.Wait == nil || result.Wait.Wait == nil || !slices.Equal(result.Wait.Wait.Blockers, blockedBy) {
		t.Fatalf("the declaration kept %+v, want a wait on %v", result.Wait, blockedBy)
	}
	return *result.Wait
}

func hiddenBlockerShown(t *testing.T, rig wakeRig, seq int64, status string) {
	t.Helper()
	applyBlockerFact(t, rig, fmt.Sprintf("%s-%s-%d", hiddenBlocker, status, seq), intake.ControllerTick{Observed: []intake.IssueStatus{{
		Key: hiddenBlocker, Project: "OTHER", Seq: seq, Status: status,
	}}})
}

func forgetHiddenBlocker(t *testing.T, rig wakeRig) {
	t.Helper()
	inFactTx(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.store.ForgetDispatchIssue(ctx, tx, "LEGION", hiddenBlocker)
	})
	blockerMoves(t, rig, "LEGION-90", "in_progress", 1)
}

func TestADeclaredWaitStandsWhileDispatchHidesItsBlocker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hide func(t *testing.T, rig wakeRig)
	}{
		{"the daemon forgets the blocker", forgetHiddenBlocker},
		{"Dispatch leaves the blocker out of the blocked issue", func(t *testing.T, rig wakeRig) {
			applyBlockerFact(t, rig, "blocker left out", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.updated",
				Status: "in_progress", Title: "root", Rank: "U"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			run := declareWaitOnHiddenBlocker(t, rig)

			tc.hide(t, rig)
			waitStands(t, rig, run)
			keys := waitRefresh(t, rig).IssueKeys
			if blocker := slices.Index(keys, hiddenBlocker); blocker < 0 {
				t.Fatalf("the daemon reads %v, want %s among them: that read finds that Dispatch hides it, or shows it again", keys, hiddenBlocker)
			} else if waiting := slices.Index(keys, "LEGION-208"); waiting < 0 || waiting > blocker {
				t.Fatalf("the daemon reads %v, want LEGION-208 before %s: only that order proves that a person removed the link", keys, hiddenBlocker)
			}

			forgetHiddenBlocker(t, rig)
			waitStands(t, rig, run)
			rig.clock.now = run.Wait.WakeAt
			applyWaitFacts(t, rig.pool, rig.engine, "due:hidden-wait", intake.WaitDue{Issue: run.Ref.Issue(), ID: run.Wait.ID})
			starts := superviseRowsOf(t, rig.pool, run.Ref.Issue(), "start")
			if len(starts) != 1 || starts[0].WaitID != run.Wait.ID || strings.Contains(starts[0].Task, hiddenBlocker) {
				t.Fatalf("at the time of the wait the start rows are %+v, want one wake for wait %s that does not name %s", starts, run.Wait.ID, hiddenBlocker)
			}
		})
	}
}

func TestADeclaredWaitEndsWhenDispatchShowsItsHiddenBlockerDone(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	run := declareWaitOnHiddenBlocker(t, rig)
	forgetHiddenBlocker(t, rig)
	run = runWaitOf(t, rig.pool, run.Ref)
	hiddenBlockerShown(t, rig, 2, "in_progress")
	waitStands(t, rig, run)

	hiddenBlockerShown(t, rig, 3, "done")
	oneBlockerWake(t, rig, run)
}

func TestADeclaredWaitDoesNotOutlastAHiddenBlockerThatWasDone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		beside []string
		finish func(t *testing.T, rig wakeRig, run record.Run)
	}{
		{"Dispatch hides it, then the other blocker is done", []string{firstBlocker}, func(t *testing.T, rig wakeRig, run record.Run) {
			hiddenBlockerShown(t, rig, 2, "done")
			forgetHiddenBlocker(t, rig)
			waitStands(t, rig, run)
			blockerMoves(t, rig, firstBlocker, "done", 2)
		}},
		{"the other blocker is done, then Dispatch hides it", []string{firstBlocker}, func(t *testing.T, rig wakeRig, run record.Run) {
			hiddenBlockerShown(t, rig, 2, "done")
			waitStands(t, rig, run)
			blockerMoves(t, rig, firstBlocker, "done", 2)
			oneBlockerWake(t, rig, run)
			forgetHiddenBlocker(t, rig)
		}},
		{"a pause keeps the wait on it alone until Dispatch hides it", nil, func(t *testing.T, rig wakeRig, run record.Run) {
			pause := openWakePause(t, rig.pool, wakeAt)
			hiddenBlockerShown(t, rig, 2, "done")
			forgetHiddenBlocker(t, rig)
			waitStands(t, rig, run)
			endWakePause(t, rig.pool, pause)
			blockerMoves(t, rig, "LEGION-90", "in_progress", 2)
			starts := superviseRowsOf(t, rig.pool, run.Ref.Issue(), "start")
			const words = "no longer blocks it: an issue that Dispatch does not show."
			if len(starts) != 1 || !strings.Contains(starts[0].Task, words) || strings.Contains(starts[0].Task, hiddenBlocker) {
				t.Fatalf("after the pause the start rows are %+v, want one wake that says %q and does not name %s", starts, words, hiddenBlocker)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			run := declareWaitOnHiddenBlocker(t, rig, tc.beside...)
			tc.finish(t, rig, run)
			oneBlockerWake(t, rig, runWaitOf(t, rig.pool, run.Ref))
		})
	}
}

func TestADeclaredWaitStandsOnAHiddenBlockerThatWasOpenWhenTheOthersAreDone(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	run := declareWaitOnHiddenBlocker(t, rig, firstBlocker)
	forgetHiddenBlocker(t, rig)
	blockerMoves(t, rig, firstBlocker, "done", 2)
	waitStands(t, rig, run)
}

func TestADeclaredWaitEndsWhenDispatchShowsItsUnlinkedBlocker(t *testing.T) {
	t.Parallel()
	shown := func(key, project string, blockedBy ...string) intake.IssueStatus {
		return intake.IssueStatus{Key: key, Project: project, Seq: 2, Status: "in_progress", Blockers: blockedBy}
	}
	blocker, unlinked := shown(hiddenBlocker, "OTHER"), shown("LEGION-208", "LEGION")
	for _, tc := range []struct {
		name     string
		observed []intake.IssueStatus
		ends     bool
	}{
		{"the tick reads the issue without the link, then the blocker", []intake.IssueStatus{unlinked, blocker}, true},
		{"the tick does not see the blocker", []intake.IssueStatus{unlinked}, false},
		{"the tick does not see the issue", []intake.IssueStatus{blocker}, false},
		{"the tick reads the blocker, then the issue without the link", []intake.IssueStatus{blocker, unlinked}, false},
		{"the tick reads the issue with the link, then the blocker", []intake.IssueStatus{shown("LEGION-208", "LEGION", hiddenBlocker), blocker}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			run := declareWaitOnHiddenBlocker(t, rig)
			applyBlockerFact(t, rig, "the link is gone", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.updated",
				Status: "in_progress", Title: "root", Rank: "U"})
			waitStands(t, rig, run)

			for _, tick := range []string{"first tick", "second tick"} {
				applyBlockerFact(t, rig, tick, intake.ControllerTick{Observed: tc.observed})
				if tc.ends {
					oneBlockerWake(t, rig, run)
				} else {
					waitStands(t, rig, run)
				}
			}
		})
	}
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

func endWakePause(t *testing.T, pool *pgxpool.Pool, pause int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update project_pauses set ended_at = $2, ended_by_kind = 'operator',
		ended_by_session = '' where id = $1`, pause, wakeAt.Add(time.Minute)); err != nil {
		t.Fatalf("end the pause: %v", err)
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

	endWakePause(t, rig.pool, pause)
	applyBlockerFact(t, rig, "resumed", intake.ProjectResumed{Pause: pause})
	oneBlockerWake(t, rig, run)
}

// Under a stop of the claim neither the time of a wait nor the end of its blockers ends it. Once the stop is lifted, the due
// event of its time, which stays in the outbox, ends it, and any fact ends it for its blockers. A start of the claim that is
// queued after the stop lets any fact end it, before the start has run.
func TestAWaitOfAStoppedClaimStandsUntilTheStopEnds(t *testing.T) {
	t.Parallel()
	due := func(rig wakeRig, run record.Run) error {
		_, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "outbox", "wait-due:"+run.Wait.ID,
			intake.WaitDue{Issue: run.Ref.Issue(), ID: run.Wait.ID}, rig.engine, admissionStub{}, WaitReconciler{Engine: rig.engine})
		return err
	}
	news := func(t *testing.T, rig wakeRig, time int64) {
		t.Helper()
		blockerMoves(t, rig, "LEGION-90", "in_progress", time)
	}
	for name, c := range map[string]struct {
		comes func(t *testing.T, rig wakeRig, run record.Run)
		again func(t *testing.T, rig wakeRig, run record.Run, time int64)
	}{
		"its blockers finish": {comes: func(t *testing.T, rig wakeRig, _ record.Run) {
			blockerMoves(t, rig, firstBlocker, "done", 2)
			blockerMoves(t, rig, secondBlocker, "done", 2)
		}, again: func(t *testing.T, rig wakeRig, _ record.Run, time int64) { news(t, rig, time) }},
		"its time comes": {comes: func(t *testing.T, rig wakeRig, run record.Run) {
			rig.clock.now = run.Wait.WakeAt
			for range 2 {
				if err := due(rig, run); !errors.Is(err, wait.ErrWaiting) || !wait.OnlyRoutine(err) {
					t.Fatalf("the time of a wait whose claim is stopped = %v, want it to wait for the lift", err)
				}
			}
		}, again: func(t *testing.T, rig wakeRig, run record.Run, _ int64) {
			if err := due(rig, run); err != nil {
				t.Fatalf("the time of a wait after the lift = %v", err)
			}
		}},
	} {
		for _, started := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", and the stop is lifted", true: ", and a start is queued after the stop"}[started], func(t *testing.T) {
				t.Parallel()
				rig := newWakeRig(t)
				run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
				start := func(named claim.Token, more string) (row int64) {
					t.Helper()
					if err := rig.pool.QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
						values ('supervise', $1, $2, 0, now(), '') returning id`,
						run.Ref.Issue(), fmt.Sprintf(`{"op": "start", "role": "implementer", "claim": %q, "task": "Work."%s}`, named, more)).Scan(&row); err != nil {
						t.Fatalf("queue a start of %s: %v", run.Claim, err)
					}
					return row
				}
				stop := func(mark int64) {
					t.Helper()
					if made, err := rig.pool.Exec(t.Context(), `update claims set stopped_start_row = $2, last_start_row = 0 where token = $1`,
						string(run.Claim), mark); err != nil || made.RowsAffected() != 1 {
						t.Fatalf("set the stop mark of %s to %d: %d rows, %v", run.Claim, mark, made.RowsAffected(), err)
					}
				}
				words := func() (words []record.SuperviseRequest) {
					for _, row := range superviseRowsOf(t, rig.pool, run.Ref.Issue(), "start") {
						if row.WaitID == run.Wait.ID {
							words = append(words, row)
						}
					}
					return words
				}
				stop(start(run.Claim, ""))
				start(run.Claim, `, "waitId": "the-wait-before"`)
				start(run.Claim, `, "news": true`)
				c.comes(t, rig, run)
				news(t, rig, 1)
				if kept := runWaitOf(t, rig.pool, run.Ref); kept.Wait == nil || kept.Wait.EndedAt != nil || len(words()) != 0 {
					t.Fatalf("under the stop the wait is %+v and its words are %+v, want it standing and none", kept.Wait, words())
				}
				if started {
					start("", "")
					news(t, rig, 2)
					if len(words()) != 1 {
						t.Fatalf("after the fact that came behind the start the words of the wait are %+v, want one", words())
					}
				} else {
					stop(0)
				}
				for time := range int64(2) {
					c.again(t, rig, run, time+3)
				}
				if ended := words(); len(ended) != 1 {
					t.Fatalf("the words of the wait are %+v, want one, of wait %s", ended, run.Wait.ID)
				}
			})
		}
	}
}
