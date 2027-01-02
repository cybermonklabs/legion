package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// A start that the roster's pass makes for an asked worker, and whose launch the wake pacing holds, is made exactly
// once, by the roster's pass at the pacing's turn, not by the worker's machine (INFRA-10393). The pass notes its start
// for its answer (noteTaskProcessStart) right before it asks the machine to start the process (taskStart.start), and
// the start returns with no launch (supervise.ErrTaskStartPaced). The pass then answers the machine that it asked for
// the start, which has not launched yet, so the machine keeps its ask and starts nothing of its own. The worker is the
// reported tester of LEGION-208, whose session the daemon ended, so it has no process and holds no task. A start row's
// retry asks the roster for its start. The pass over the issue then finds a new attempt of a tester slot (test-2, which
// an earlier pass took in Dispatch) and starts the tester for it (taskgraph.StartProcess). The pacing allows one launch
// a minute, and the tester's own first launch spent it, so the pacing holds the start until its turn. The control has
// no pacing: the pass's start launches at once. The test fails while the pass's start is not noted: the pass answers
// "not started", and the tester's machine starts the process itself, past the roster.
func TestARosterStartWhoseLaunchThePacingHoldsIsMadeOnceByTheRoster(t *testing.T) {
	t.Parallel()
	const (
		row       = 9600
		readySlot = "test-2"
	)
	for _, tc := range []struct {
		name  string
		paced bool
	}{
		{name: "the wake pacing holds the pass's start", paced: true},
		{name: "control: the pass's start launches at once", paced: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			var configure []func(*supervise.Deps)
			if tc.paced {
				configure = append(configure, func(deps *supervise.Deps) {
					limiter := wakepace.New(1, 1, func(time.Duration) time.Duration { return 0 })
					deps.WakePace = supervise.WakePace{Rate: 1, Burst: 1}
					deps.WakePace.Pacer, deps.WakePace.Interval = supervise.NewPacer(limiter, deps.Clock), limiter.Interval()
				})
			}
			rig, asks := newRosterAsksRig(t, false, configure...)
			board := &adoptGateDispatch{readyWorkerDispatch: rig.client}
			rig.tasks.dispatch = board
			answers := func(line string) int { return strings.Count(asks.logs.String(), line) }
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			ended := rig.claim()
			if ended.State != supervise.StateQueued || ended.Locator != nil && ended.ProcessEndedAt().IsZero() || ended.Pending != nil ||
				ended.StopHolds() {
				t.Fatalf("the premise: after the end of its idle session the tester is %s over %+v (ended %+v), holding %+v, its stop "+
					"holding %t; want it queued with no live process, no task and no stop\n%s", ended.State, ended.Locator, ended.ProcessEnded,
					ended.Pending, ended.StopHolds(), asks.log())
			}

			// An earlier pass takes the ready tester slot in Dispatch, which grants it a new attempt.
			first := rig.starts()
			rig.snapshot.Tasks = []dispatch.WorkflowTaskSlot{rig.slot,
				{Key: readySlot, Role: string(claim.RoleTester), Ready: true, ReadinessRevision: 7}}
			rig.rosterPass("the pass that takes the ready tester slot")
			grant, granted := board.grantOf(readySlot)
			if !granted || rig.starts() != first {
				t.Fatalf("the premise: the pass over the ready tester slot took %v in Dispatch and made %d process starts; "+
					"want a take of %s and no start", board.taken(), rig.starts()-first, readySlot)
			}
			rig.snapshot.Tasks = rig.snapshot.Tasks[:1]

			// A start row's retry asks the roster for the tester's start, and gives the tester no task.
			before, asked := rig.starts(), asks.count()
			if err := rig.machine.StartedBy(ctx, row, nil); err != nil {
				t.Fatalf("record start row %d: %v", row, err)
			}
			rig.handle(supervise.RequestRetry{Claim: rig.token, Row: row})
			if asks.count() == asked || rig.starts() != before || rig.claim().Pending != nil {
				t.Fatalf("the premise: the retry of start row %d asked the roster %d times and made %d process starts, and the tester "+
					"holds %+v; want an ask, no start and no task\n%s", row, asks.count()-asked, rig.starts()-before, rig.claim().Pending,
					asks.log())
			}
			// Dispatch now shows the granted attempt of the tester slot, ready to launch.
			attempt := readyWorkerAttemptOf(grant.Attempt, grant.TeamRun, "Test it again.")
			attempt.TaskKey, attempt.Definition.ID = readySlot, readySlot
			rig.snapshot.Attempts = append(rig.snapshot.Attempts, attempt)
			rig.snapshot.Plan.Tasks = append(rig.snapshot.Plan.Tasks, attempt.Definition)
			rig.snapshot.Tasks = append(rig.snapshot.Tasks, dispatch.WorkflowTaskSlot{Key: readySlot, Role: string(claim.RoleTester),
				TeamRun: grant.TeamRun, Attempt: grant.Attempt, LaunchReady: true, ReadinessRevision: 7})

			ran := asks.answer(rig, "the pass that answers the ask")
			c := rig.claim()
			t.Logf("the pass that answers the ask: %d passes; starts %d -> %d; answers: %d started not launched, %d machine starts; "+
				"claim %s generation %d, process %+v (ended %+v), pending %+v, wake %+v", ran, before, rig.starts(),
				answers(answerStartedNotLaunched), answers(answerMachineStarts), c.State, c.Generation, c.Locator, c.ProcessEnded,
				c.Pending, rig.machine.View().WakeWaiting)
			if answers(answerMachineStarts) != 0 {
				t.Fatalf("the pass that answered the ask made %d process starts, and the tester's machine started it itself %d times; "+
					"want no start by the machine: the pass's start was answered \"not started\"\n%s", rig.starts()-before,
					answers(answerMachineStarts), asks.log())
			}
			if tc.paced {
				if rig.starts() != before || answers(answerStartedNotLaunched) != 1 || rig.machine.View().WakeWaiting == nil {
					t.Fatalf("the premise: with the pacing holding the pass's start, the pass made %d process starts and answered the "+
						"tester's machine %d times that its start has not launched yet, and the tester's wake is %+v; want no start yet, "+
						"one such answer and a waiting wake\n%s", rig.starts()-before, answers(answerStartedNotLaunched),
						rig.machine.View().WakeWaiting, asks.log())
				}
				for step := 1; step <= 6 && rig.starts() == before; step++ {
					fired := passTimersDueWithin(t, rig, 2*time.Minute)
					more := asks.answer(rig, fmt.Sprintf("step %d of the pacing", step))
					t.Logf("step %d: %d timers fired, %d passes; starts %d -> %d; answers: %d started not launched, %d machine starts",
						step, fired, more, before, rig.starts(), answers(answerStartedNotLaunched), answers(answerMachineStarts))
				}
			}
			if rig.starts() != before+1 || answers(answerMachineStarts) != 0 {
				t.Fatalf("the tester made %d process starts since the start row, and its machine started it itself %d times; want exactly "+
					"one start, made by the roster's pass\n%s", rig.starts()-before, answers(answerMachineStarts), asks.log())
			}
			// Duplicates: a later pass, while the started tester's launch is under way, starts nothing more.
			rig.rosterPass("a roster pass after the tester started")
			asks.answer(rig, "after the tester started")
			if starts := rig.starts(); starts != before+1 || answers(answerMachineStarts) != 0 {
				t.Fatalf("after the tester started, %d processes in all started since the start row, and the tester's machine started it "+
					"itself %d times; want exactly one start\n%s", starts-before, answers(answerMachineStarts), asks.log())
			}
		})
	}
}
