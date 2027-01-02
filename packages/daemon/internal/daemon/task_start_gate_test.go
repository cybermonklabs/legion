package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The answer lines of the tester's machine (supervise.Machine.AnswerTaskStart): the pass asked for the start and it has
// not launched yet, or the pass started nothing and the machine makes the start itself.
const (
	answerStartedNotLaunched = "which has not launched yet; the claim keeps its ask"
	answerMachineStarts      = "starts no process for the start this task claim was asked for"
)

// A start that the task roster's pass makes for a worker that holds a task of its own, and that main's launch gate
// refuses, is kept and made exactly once by the first pass after the gate admits it (INFRA-10393). The pass makes that
// start in taskStart.startForMessage (a worker of a role that an agent program runs starts for a message of no
// launch): main's gate (mayLaunch) reads the hold of the issue that runs the task, and only then the pass notes the
// start for its answer (noteTaskProcessStart) and the machine starts the process. The worker is the reported tester of
// LEGION-208, whose role an agent program runs. A start row wakes it for a message to its role, so it holds the row's
// task, has no process, and asks the roster for its start. The pass over the issue then finds a new attempt of a
// tester slot (test-2, which an earlier pass took in Dispatch): it reserves that attempt's first launch for the tester
// and makes the tester's start for the row's task. In the refused cases the issue is stopped after the pass read the
// issue's hold (launchSelectedTask, taskLaunchAllowed) and before the start: the pass reads the test's
// agentProgramOf first as it reads the facts of the start (taskStart.read), and the test writes the stop there, so
// only the gate can refuse the start. (a) The refusing pass starts no process, the tester stays as it was, holding the
// row's task, its machine starts nothing of its own, the roster keeps its ask, and the pass does not answer the
// machine that it started the tester: it started nothing. While the stop holds, the pass answers no ask under the
// issue's hold (answerTaskStarts). In the second case the stop ends after the gate refused and before the pass answers
// (beforeTaskStartAnswers), so the pass reads no hold, and it keeps unanswered the ask whose start the gate refused
// (refuseTaskProcessStart). (b) With the stop lifted, the next pass starts the tester exactly once. (c) The control is
// the same ask with no stop: the pass that answers it starts the tester exactly once. In (b) and (c) the roster's pass
// makes the start, not the machine, and a later pass, after the started tester was sent the row's task, starts nothing
// more.
func TestAStartThatTheLaunchGateRefusesIsMadeOnceTheGateAdmitsIt(t *testing.T) {
	t.Parallel()
	const (
		row       = 9400
		readySlot = "test-2"
	)
	for _, tc := range []struct {
		name    string
		refused bool
		// liftedBeforeAnswer ends the stop after the gate refused the start and before the pass answers its asks.
		liftedBeforeAnswer bool
	}{
		{name: "the issue is stopped at the start, then the stop is lifted", refused: true},
		{name: "the issue is stopped at the start, and the stop ends before the pass answers", refused: true, liftedBeforeAnswer: true},
		{name: "control: the issue is not stopped", refused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, asks := newRosterAsksRig(t, false)
			board := &adoptGateDispatch{readyWorkerDispatch: rig.client}
			rig.tasks.dispatch = board
			var stopAtStart atomic.Bool
			var stops atomic.Int32
			rig.tasks.agentProgramOf = func(role claim.Role) string {
				if stopAtStart.CompareAndSwap(true, false) {
					if _, err := rig.st.Pool().Exec(ctx, `update issues set stopped_by = key where key = $1`, rig.issue.Key); err != nil {
						t.Errorf("stop %s before the start: %v", rig.issue.Key, err)
					} else {
						stops.Add(1)
					}
				}
				return everyRoleOnClaudeCode(role)
			}
			answers := func(line string) int { return strings.Count(asks.logs.String(), line) }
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

			// An earlier pass takes the ready tester slot in Dispatch, which grants it a new attempt. Until the start row
			// runs, Dispatch shows that slot as taken and not ready to launch.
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

			before, asked := rig.starts(), asks.count()
			task := runWakeStartRow(t, rig, row)
			held := rig.claim()
			if asks.count() == asked || rig.starts() != before || held.Pending == nil || held.Pending.ID != task.ID ||
				held.Pending.TaskLaunch != nil || held.Locator != nil && held.ProcessEndedAt().IsZero() {
				t.Fatalf("the premise: start row %d asked the roster %d times and made %d process starts before any pass, and the tester "+
					"holds %+v with process %+v (ended %+v); want an ask, no start, the row's task held and no live process\n%s",
					row, asks.count()-asked, rig.starts()-before, held.Pending, held.Locator, held.ProcessEnded, asks.log())
			}
			// Dispatch now shows the granted attempt of the tester slot, ready to launch.
			attempt := readyWorkerAttemptOf(grant.Attempt, grant.TeamRun, "Test it again.")
			attempt.TaskKey, attempt.Definition.ID = readySlot, readySlot
			rig.snapshot.Attempts = append(rig.snapshot.Attempts, attempt)
			rig.snapshot.Plan.Tasks = append(rig.snapshot.Plan.Tasks, attempt.Definition)
			rig.snapshot.Tasks = append(rig.snapshot.Tasks, dispatch.WorkflowTaskSlot{Key: readySlot, Role: string(claim.RoleTester),
				TeamRun: grant.TeamRun, Attempt: grant.Attempt, LaunchReady: true, ReadinessRevision: 7})

			if tc.refused {
				// waiting is the tester before the pass: a refused start leaves it so.
				waiting, startedAnswers := rig.claim(), answers(answerStartedNotLaunched)
				var lifts atomic.Int32
				wantLifts := int32(0)
				if tc.liftedBeforeAnswer {
					wantLifts = 1
					rig.tasks.beforeTaskStartAnswers = func(ctx context.Context, issue string) {
						if issue != rig.issue.Key || stops.Load() != 1 || !lifts.CompareAndSwap(0, 1) {
							return
						}
						if _, err := rig.st.Pool().Exec(ctx, `update issues set stopped_by = '' where key = $1`, rig.issue.Key); err != nil {
							t.Errorf("end the stop of %s before the pass answers: %v", rig.issue.Key, err)
						}
					}
				}
				stopAtStart.Store(true)
				ran := asks.answer(rig, "as the issue is stopped at the start")
				rig.tasks.beforeTaskStartAnswers = nil
				c, kept := rig.claim(), rig.tasks.taskStartAsks.take(rig.issue.Key)
				rig.tasks.taskStartAsks.keep(rig.issue.Key, kept...)
				stop, err := rig.st.IssueStopSource(ctx, rig.issue.Key)
				launch, found, launchErr := rig.st.LatestTaskLaunch(ctx, rig.issue.Key, readySlot, grant.Attempt)
				t.Logf("refused: %d passes, %d stops written, %d ended before the answer (the issue's stop %q, %v); starts %d -> %d; "+
					"the roster keeps the asks of %v; answers: %d started not launched, %d machine starts; claim %s generation %d, "+
					"process %+v (ended %+v), pending %+v; %s's latest launch %+v (found %t, %v)", ran, stops.Load(), lifts.Load(), stop, err,
					before, rig.starts(), kept, answers(answerStartedNotLaunched)-startedAnswers, answers(answerMachineStarts), c.State,
					c.Generation, c.Locator, c.ProcessEnded, c.Pending, readySlot, launch, found, launchErr)
				if stops.Load() != 1 || lifts.Load() != wantLifts || (stop == "") != tc.liftedBeforeAnswer || err != nil {
					t.Fatalf("the premise: the pass wrote %d stops and ended %d before it answered, and the issue's stop is %q (%v); want "+
						"the one stop that the test writes before the start, ended before the answer: %t", stops.Load(), lifts.Load(), stop, err,
						tc.liftedBeforeAnswer)
				}
				if rig.starts() != before {
					t.Fatalf("the pass whose start the launch gate refused made %d process starts; want none: the start went past main's "+
						"launch gate (mayLaunch)\n%s", rig.starts()-before, asks.log())
				}
				if got := answers(answerStartedNotLaunched) - startedAnswers; got != 0 {
					t.Fatalf("the pass whose start the launch gate refused answered the tester's machine %d times that it asked for the "+
						"start, which has not launched yet; want no such answer: the pass started nothing\n%s", got, asks.log())
				}
				if c.State != waiting.State || c.Generation != waiting.Generation || c.Pending == nil || c.Pending.ID != task.ID ||
					answers(answerMachineStarts) != 0 {
					t.Fatalf("after the refused start the tester is %s at generation %d holding %+v, and its machine started it itself %d "+
						"times; before the pass it was %s at generation %d holding the row's task %s: the refused start moved the tester\n%s",
						c.State, c.Generation, c.Pending, answers(answerMachineStarts), waiting.State, waiting.Generation, task.ID, asks.log())
				}
				if !slices.Equal(kept, []claim.Token{rig.token}) {
					t.Fatalf("after the refused start the roster keeps the asks of %v; want the tester's ask kept for a later pass: "+
						"the refused start lost the ask\n%s", kept, asks.log())
				}
				if !tc.liftedBeforeAnswer {
					if _, err := rig.st.Pool().Exec(ctx, `update issues set stopped_by = '' where key = $1`, rig.issue.Key); err != nil {
						t.Fatalf("lift the stop of %s: %v", rig.issue.Key, err)
					}
				}
				rig.rosterPass("the first roster pass after the stop was lifted")
			}
			ran := asks.answer(rig, "after the pass that answers the ask")
			c := rig.claim()
			t.Logf("after the start: %d more passes; starts %d -> %d; answers: %d started not launched, %d machine starts; "+
				"claim %s generation %d, process %+v (ended %+v), pending %+v", ran, before, rig.starts(), answers(answerStartedNotLaunched),
				answers(answerMachineStarts), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending)
			if rig.starts() != before+1 || answers(answerMachineStarts) != 0 {
				t.Fatalf("the pass that the launch gate admits made %d process starts, and the tester's machine started it itself %d times; "+
					"want exactly one start, made by the roster's pass\n%s", rig.starts()-before, answers(answerMachineStarts), asks.log())
			}
			// Duplicates: the started tester boots and is sent the row's task, and a later pass starts nothing more.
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

// adoptGateDispatch is the tester's Dispatch, which also grants each take of a task a new attempt and confirms the
// launches of a granted attempt.
type adoptGateDispatch struct {
	*readyWorkerDispatch
	mu     sync.Mutex
	grants []dispatch.TaskGrant
}

func (d *adoptGateDispatch) TakeTask(_ context.Context, _, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	grant := dispatch.TaskGrant{Task: task, Attempt: uuid.NewString(), TeamRun: take.TeamRun}
	d.grants = append(d.grants, grant)
	return grant, nil
}

func (d *adoptGateDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	task := readyWorkerTask
	d.mu.Lock()
	for _, grant := range d.grants {
		if grant.Attempt == attempt {
			task = grant.Task
		}
	}
	d.mu.Unlock()
	l, err := d.store.ReadTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: number}, d.team)
	if err != nil || binding.TeamRun != d.team || binding.BindingID != l.BindingID || l.EndedAt != nil {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of launch %d of %s/%s/%s: binding=%+v launch=%+v err=%v",
			number, issue, task, attempt, binding, l, err)
	}
	return report.Confirmation{Placement: &d.placement}, nil
}

func (d *adoptGateDispatch) grantOf(task string) (dispatch.TaskGrant, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, grant := range d.grants {
		if grant.Task == task {
			return grant, true
		}
	}
	return dispatch.TaskGrant{}, false
}

func (d *adoptGateDispatch) taken() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var tasks []string
	for _, grant := range d.grants {
		tasks = append(tasks, grant.Task)
	}
	return tasks
}
