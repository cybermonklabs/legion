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

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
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
