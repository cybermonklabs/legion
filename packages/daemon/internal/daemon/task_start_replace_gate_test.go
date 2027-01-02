package daemon

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A start that replaces a worker's session, and that main's launch gate refuses, is kept and made exactly once by the
// roster's first pass after the gate admits it, not by the worker's machine (INFRA-10393). The worker is the reported
// tester of LEGION-208, whose process died: it is queued over its ended process with its session, and it holds no
// task. A start row's retry asks the roster for its start. The pass over the issue then finds a new attempt of a tester
// slot (test-2, which an earlier pass took in Dispatch) whose task asks for a model that the tester's session does not
// have, so the pass replaces the session (taskgraph.ReplaceSession): main's gate (mayLaunch) reads the hold of the
// issue, then the pass ends the session (EndIncompatibleTaskSession) and starts a process in a new one
// (taskStart.start). In the refused case the issue is stopped after the pass read the issue's hold
// (launchSelectedTask) and before the gate: the pass reads the test's agentProgramRole as it reads the facts of the
// start (taskStart.read), and the test writes the stop there. The stop ends after the gate refused and before the pass
// answers its asks (beforeTaskStartAnswers), so the pass reads no hold. The refusing pass starts no process, the tester
// stays as it was, in its session, the tester's machine starts nothing of its own, and the roster keeps the tester's
// ask. The next pass, which the gate admits, starts the tester exactly once. The control is the same ask with no stop:
// the pass that answers it starts the tester exactly once. In both cases the roster's pass makes the start, not the
// machine, and a later pass starts nothing more. The test fails while a refused replacement is answered "not started":
// the tester's machine then starts the process itself, past main's gate and in the session that the pass replaces.
func TestAReplacementThatTheLaunchGateRefusesIsMadeOnceTheGateAdmitsIt(t *testing.T) {
	t.Parallel()
	const (
		row       = 9500
		readySlot = "test-2"
		// model is a model that no session of the tester has, so the pass replaces the tester's session.
		model = "legion-test-replacement-model"
	)
	for _, tc := range []struct {
		name    string
		refused bool
	}{
		{name: "the issue is stopped at the replacement, and the stop ends before the pass answers", refused: true},
		{name: "control: the issue is not stopped", refused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, asks := newRosterAsksRig(t, false)
			board := &adoptGateDispatch{readyWorkerDispatch: rig.client}
			rig.tasks.dispatch = board
			var stopAtStart atomic.Bool
			var stops, lifts atomic.Int32
			rig.tasks.agentProgramRole = func(claim.Role) bool {
				if stopAtStart.CompareAndSwap(true, false) {
					if _, err := rig.st.Pool().Exec(ctx, `update issues set stopped_by = key where key = $1`, rig.issue.Key); err != nil {
						t.Errorf("stop %s before the replacement: %v", rig.issue.Key, err)
					} else {
						stops.Add(1)
					}
				}
				return false
			}
			answers := func(line string) int { return strings.Count(asks.logs.String(), line) }
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			running := rig.claim()
			if running.Locator == nil || !running.ProcessEndedAt().IsZero() || running.Pending != nil {
				t.Fatalf("the premise: the reported tester is %s over %+v holding %+v; want its process running and no task",
					running.State, running.Locator, running.Pending)
			}
			if err := rig.machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *running.Locator, Kind: runtime.Gone, At: rig.sup.deps.Clock.Now()}}); err != nil {
				t.Logf("the death: %v", err)
			}
			testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
			asks.answer(rig, "after the death")
			dead := rig.claim()
			if dead.State != supervise.StateQueued || dead.Session == "" || dead.Locator == nil || dead.ProcessEndedAt().IsZero() ||
				dead.Pending != nil || dead.StopHolds() {
				t.Fatalf("the premise: after the death of its process the tester is %s in session %q over %+v (ended %+v), holding %+v, "+
					"its stop holding %t; want it queued with its session over its ended process, no task and no stop\n%s", dead.State,
					dead.Session, dead.Locator, dead.ProcessEnded, dead.Pending, dead.StopHolds(), asks.log())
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
			waiting := rig.claim()
			if asks.count() == asked || rig.starts() != before || waiting.Pending != nil || waiting.Session != dead.Session {
				t.Fatalf("the premise: the retry of start row %d asked the roster %d times and made %d process starts, and the tester is "+
					"%s in session %q holding %+v; want an ask, no start, the tester in its session and no task\n%s", row,
					asks.count()-asked, rig.starts()-before, waiting.State, waiting.Session, waiting.Pending, asks.log())
			}
			// Dispatch now shows the granted attempt of the tester slot, ready to launch, whose task asks for another model.
			attempt := readyWorkerAttemptOf(grant.Attempt, grant.TeamRun, "Test it with the other model.")
			attempt.TaskKey, attempt.Definition.ID, attempt.Definition.Model = readySlot, readySlot, model
			rig.snapshot.Attempts = append(rig.snapshot.Attempts, attempt)
			rig.snapshot.Plan.Tasks = append(rig.snapshot.Plan.Tasks, attempt.Definition)
			rig.snapshot.Tasks = append(rig.snapshot.Tasks, dispatch.WorkflowTaskSlot{Key: readySlot, Role: string(claim.RoleTester),
				TeamRun: grant.TeamRun, Attempt: grant.Attempt, LaunchReady: true, ReadinessRevision: 7})

			if tc.refused {
				rig.tasks.beforeTaskStartAnswers = func(ctx context.Context, issue string) {
					if issue != rig.issue.Key || stops.Load() != 1 || !lifts.CompareAndSwap(0, 1) {
						return
					}
					if _, err := rig.st.Pool().Exec(ctx, `update issues set stopped_by = '' where key = $1`, rig.issue.Key); err != nil {
						t.Errorf("end the stop of %s before the pass answers: %v", rig.issue.Key, err)
					}
				}
				stopAtStart.Store(true)
				ran := asks.answer(rig, "as the issue is stopped at the replacement")
				rig.tasks.beforeTaskStartAnswers = nil
				c, kept := rig.claim(), rig.tasks.taskStartAsks.take(rig.issue.Key)
				rig.tasks.taskStartAsks.keep(rig.issue.Key, kept...)
				stop, err := rig.st.IssueStopSource(ctx, rig.issue.Key)
				t.Logf("refused: %d passes, %d stops written, %d ended before the answer (the issue's stop %q, %v); starts %d -> %d; "+
					"the roster keeps the asks of %v; answers: %d started not launched, %d machine starts; claim %s generation %d in "+
					"session %q, process %+v (ended %+v), pending %+v", ran, stops.Load(), lifts.Load(), stop, err, before, rig.starts(), kept,
					answers(answerStartedNotLaunched), answers(answerMachineStarts), c.State, c.Generation, c.Session, c.Locator,
					c.ProcessEnded, c.Pending)
				if stops.Load() != 1 || lifts.Load() != 1 || stop != "" || err != nil {
					t.Fatalf("the premise: the pass wrote %d stops and ended %d before it answered, and the issue's stop is %q (%v); want "+
						"the one stop that the test writes before the replacement, ended before the answer", stops.Load(), lifts.Load(), stop, err)
				}
				if rig.starts() != before || answers(answerMachineStarts) != 0 {
					t.Fatalf("the pass whose replacement the launch gate refused made %d process starts, and the tester's machine started it "+
						"itself %d times; want none: the refused start was answered \"not started\", and the machine started it past main's "+
						"launch gate (mayLaunch)\n%s", rig.starts()-before, answers(answerMachineStarts), asks.log())
				}
				if c.State != waiting.State || c.Generation != waiting.Generation || c.Session != waiting.Session || c.Pending != nil {
					t.Fatalf("after the refused replacement the tester is %s at generation %d in session %q holding %+v; before the pass it "+
						"was %s at generation %d in session %q holding no task: the refused replacement moved the tester\n%s", c.State,
						c.Generation, c.Session, c.Pending, waiting.State, waiting.Generation, waiting.Session, asks.log())
				}
				if !slices.Equal(kept, []claim.Token{rig.token}) {
					t.Fatalf("after the refused replacement the roster keeps the asks of %v; want the tester's ask kept for a later pass: "+
						"the refused start lost the ask\n%s", kept, asks.log())
				}
				rig.rosterPass("the first roster pass after the stop ended")
			}
			ran := asks.answer(rig, "after the pass that answers the ask")
			c := rig.claim()
			t.Logf("after the start: %d more passes; starts %d -> %d; answers: %d started not launched, %d machine starts; "+
				"claim %s generation %d in session %q, process %+v (ended %+v), pending %+v", ran, before, rig.starts(),
				answers(answerStartedNotLaunched), answers(answerMachineStarts), c.State, c.Generation, c.Session, c.Locator, c.ProcessEnded,
				c.Pending)
			if rig.starts() != before+1 || answers(answerMachineStarts) != 0 {
				t.Fatalf("the pass that the launch gate admits made %d process starts, and the tester's machine started it itself %d times; "+
					"want exactly one start, made by the roster's pass\n%s", rig.starts()-before, answers(answerMachineStarts), asks.log())
			}
			// Duplicates: a later pass, while the started tester's launch is under way, starts nothing more.
			rig.rosterPass("a roster pass after the replacement started the tester")
			asks.answer(rig, "after the replacement started the tester")
			if starts := rig.starts(); starts != before+1 || answers(answerMachineStarts) != 0 {
				t.Fatalf("after the replacement started the tester, %d processes in all started since the start row, and the tester's "+
					"machine started it itself %d times; want exactly one start\n%s", starts-before, answers(answerMachineStarts), asks.log())
			}
		})
	}
}
