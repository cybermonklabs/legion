package daemon

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start that a task worker's machine asked the task roster for, and that the roster's pass answers while the
// project is paused, starts no process: the answer only keeps the ask, which waits for the first pass after the pause
// ends (INFRA-10393). Main's pause holds the task starts of a paused project (INFRA-9179): the roster's own launch
// stops at taskLaunchAllowed (task_launch.go:61), whose taskWorkHold gives taskWorkPaused for the open pause
// (task_launch.go:144-150), and the pass lists each start that the pause holds (pause_task_starts.go observe, which
// lists a launch-ready slot and no reported attempt, written by the deferred record of applyTaskSnapshot). The answer
// (answerTaskStarts) keeps the asks under the same hold (task_launch_delivery.go:144), and a start of the machine's own
// waits at the supervisor's pause gate (supervise wake.go reserveWake), which reads the same pause here as in the
// daemon (daemon_supervision.go). The worker is a reported tester whose start row wakes it for a message to its role,
// on an open issue whose plan holds a launch-ready slot of the tester's role: the pause list names that slot. While
// the pause holds, the pass must start no process, take no slot in Dispatch, keep the tester's ask for a later pass,
// leave the tester's machine with no launch of the answer's, and leave the pause list as main writes it: the ready
// slot's row only. After the pause ends, the first pass starts the tester once. The control is the same ask on a
// project with no pause: the pass that answers it starts the tester once.
func TestATaskStartAskedOnAPausedProjectWaitsForThePauseToEnd(t *testing.T) {
	t.Parallel()
	const readySlot = "test-2"
	for _, tc := range []struct {
		name   string
		paused bool
	}{
		{name: "the project is paused when the pass answers the ask", paused: true},
		{name: "control: the project is not paused", paused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			var pauses atomic.Pointer[pause.Service]
			rig, asks := newRosterAsksRig(t, false, func(deps *supervise.Deps) {
				deps.Paused = func() (int64, bool) {
					if s := pauses.Load(); s != nil {
						return s.Paused()
					}
					return 0, false
				}
				deps.PausedController = func() (int64, bool) {
					if s := pauses.Load(); s != nil {
						return s.ControllerPaused()
					}
					return 0, false
				}
			})
			service, err := pause.New(pause.Options{Store: rig.st, Records: record.NewStore(), Project: "LEGION", Log: quietLogger()})
			if err != nil {
				t.Fatal(err)
			}
			pauses.Store(service)
			rig.tasks.pauses = &projectPause{service: service}
			taking := &takingDispatch{readyWorkerDispatch: rig.client}
			rig.tasks.dispatch = taking
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			ended := rig.claim()
			if ended.State != supervise.StateQueued || ended.Session == "" || ended.Locator != nil && ended.ProcessEndedAt().IsZero() ||
				ended.StopHolds() || ended.Pending != nil || rig.current().Report == nil {
				t.Fatalf("the premise: after the end of its idle session the tester is %s in session %q with process %+v (ended %+v), "+
					"its stop holding %t, holding %+v, and its attempt's report is %+v; want it queued with its session, no live process, "+
					"no stop and no task, and its attempt reported", ended.State, ended.Session, ended.Locator, ended.ProcessEnded,
					ended.StopHolds(), ended.Pending, rig.current().Report)
			}
			asks.answer(rig, "after the end")
			rig.snapshot.Tasks = []dispatch.WorkflowTaskSlot{rig.slot,
				{Key: readySlot, Role: string(claim.RoleTester), Ready: true, ReadinessRevision: 7}}
			before, asked := rig.starts(), asks.count()
			const row = 9300
			task := runWakeStartRow(t, rig, row)
			if asks.count() == asked || rig.starts() != before {
				t.Fatalf("the premise: start row %d asked the roster %d times and made %d process starts before any pass; want an ask and no start\n%s",
					row, asks.count()-asked, rig.starts()-before, asks.log())
			}

			if tc.paused {
				// waiting is the tester before the pass: an answer that records only that the start waits leaves it so.
				waiting := rig.claim()
				if wake := rig.machine.View().WakeWaiting; wake != nil {
					t.Fatalf("the premise: before the pass the tester's machine waits with %+v; want no wake", wake)
				}
				operator := store.PauseActor{Kind: store.PauseByOperator}
				held, err := service.Pause(ctx, operator, "hold every start")
				if err != nil {
					t.Fatal(err)
				}
				ran := asks.answer(rig, "while the project is paused")
				c, kept := rig.claim(), rig.tasks.taskStartAsks.take(rig.issue.Key)
				rig.tasks.taskStartAsks.keep(rig.issue.Key, kept...)
				t.Logf("while paused: %d passes, takes %v; starts %d -> %d; the roster keeps the asks of %v; claim %s, process %+v (ended %+v), "+
					"pending %+v, its wake %+v", ran, taking.taken(), before, rig.starts(), kept, c.State, c.Locator, c.ProcessEnded, c.Pending,
					rig.machine.View().WakeWaiting)
				if rig.starts() != before {
					t.Fatalf("while the project is paused the pass that answered the tester's ask made %d process starts; want none: "+
						"the answer started a process that the pause holds\n%s", rig.starts()-before, asks.log())
				}
				if takes := taking.taken(); len(takes) != 0 {
					t.Fatalf("the premise: while the project is paused the pass took %v in Dispatch; want no take, as the pause holds "+
						"the roster's launch (taskLaunchAllowed)", takes)
				}
				if c.State != waiting.State || c.Generation != waiting.Generation || rig.machine.View().WakeWaiting != nil {
					t.Fatalf("while the project is paused the tester is %s at generation %d, and its machine waits with %+v; before the pass it "+
						"was %s at generation %d with no wake: the answer made a launch, which the pause then held\n%s", c.State, c.Generation,
						rig.machine.View().WakeWaiting, waiting.State, waiting.Generation, asks.log())
				}
				if !slices.Equal(kept, []claim.Token{rig.token}) {
					t.Fatalf("while the project is paused the roster keeps the asks of %v; want the tester's ask kept for a later pass: "+
						"the answer may record only that the start waits\n%s", kept, asks.log())
				}
				if got, want := pauseListedTaskStarts(t, rig, held.ID), []store.PauseTaskStart{{Task: readySlot}}; !slices.Equal(got, want) {
					t.Fatalf("while the project is paused the pause lists the task starts %+v of %s; want %+v, the list that main's pass "+
						"writes for this issue (pause_task_starts.go observe)", got, rig.issue.Key, want)
				}
				if _, _, err := service.Resume(ctx, operator); err != nil {
					t.Fatal(err)
				}
				rig.rosterPass("the first roster pass after the pause ended")
			}
			ran := asks.answer(rig, "after the pass that answers the ask")
			c := rig.claim()
			t.Logf("after the answering pass: %d more passes, takes %v; starts %d -> %d; claim %s generation %d, process %+v (ended %+v), pending %+v",
				ran, taking.taken(), before, rig.starts(), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending)
			if rig.starts() != before+1 || len(taking.taken()) == 0 {
				t.Fatalf("the pass that answered the tester's ask with the project not paused took %v in Dispatch and made %d process "+
					"starts; want the ready slot taken and exactly one start of the tester\n%s", taking.taken(), rig.starts()-before, asks.log())
			}
			// Duplicates: the started tester boots and is sent the row's task, and a later pass starts nothing more.
			// Dispatch now holds the taken slot's attempt, which this rig does not run, so later passes see only the tester's.
			rig.snapshot.Tasks = rig.snapshot.Tasks[:1]
			rig.boot()
			sentPrompt(t, rig, task.ID, 1)
			rig.rosterPass("a roster pass after the started tester was sent the row's task")
			asks.answer(rig, "after the started tester was sent the row's task")
			if starts := rig.starts(); starts != before+1 {
				t.Fatalf("after the started tester was sent the row's task, %d processes in all started since the start row; want exactly one\n%s",
					starts-before, asks.log())
			}
		})
	}
}

// pauseListedTaskStarts reads the task starts that pause id lists for the rig's issue (project_pause_task_starts).
func pauseListedTaskStarts(t *testing.T, rig *readyWorkerRig, id int64) []store.PauseTaskStart {
	t.Helper()
	var starts []store.PauseTaskStart
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select task, attempt, claim from project_pause_task_starts where pause_id = $1 and issue = $2 order by task`,
			id, rig.issue.Key)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var start store.PauseTaskStart
			var token string
			if err := rows.Scan(&start.Task, &start.Attempt, &token); err != nil {
				return err
			}
			start.Claim = claim.Token(token)
			starts = append(starts, start)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read the task starts that pause %d lists: %v", id, err)
	}
	return starts
}
