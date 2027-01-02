package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A start that replaces a worker's session, while the worker's machine still has an event to decide, is kept and made
// exactly once by the roster's first pass after the machine has decided it, not by the worker's machine (INFRA-10393,
// with main's INFRA-9239). The worker and the replacement are those of
// TestAReplacementThatTheLaunchGateRefusesIsMadeOnceTheGateAdmitsIt: the reported tester of LEGION-208, queued over its
// ended process with its session and no task, asks the roster for its start through a start row's retry, and the pass
// finds a new attempt of a tester slot whose task asks for a model that the tester's session does not have, so it
// replaces the session (taskgraph.ReplaceSession). Before the replacement the pass checks that the worker is still free
// (taskStart.stillFree): it waits at most inboxBound for the worker's machine to decide the events in its inbox, and
// when the machine has not, it starts nothing and waits for a later pass. Here an event waits undecided in the tester's
// inbox (the supervisor holds it before its decision, beforeDecision) while the pass runs. That pass starts no process,
// the tester stays as it was, the tester's machine starts nothing of its own, and the roster keeps the tester's ask.
// Once the machine has decided the event, the next pass starts the tester exactly once. The control is the same ask
// with nothing in the inbox: the pass that answers it starts the tester exactly once. The test fails while a start that
// stillFree holds is answered "not started": the tester's machine then starts the process itself, past the hold and
// past main's launch gate, in the session that the pass replaces.
func TestAReplacementWhoseWorkerStillHasEventsToDecideIsMadeOnceItIsFree(t *testing.T) {
	t.Parallel()
	const (
		row       = 9501
		readySlot = "test-2"
		// model is a model that no session of the tester has, so the pass replaces the tester's session.
		model = "legion-test-replacement-model"
	)
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "an event waits undecided in the tester's inbox at the replacement", held: true},
		{name: "control: the tester's inbox is empty", held: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, asks := newRosterAsksRig(t, false)
			board := &adoptGateDispatch{readyWorkerDispatch: rig.client}
			rig.tasks.dispatch = board
			rig.tasks.agentProgramOf = func(claim.Role) string { return "" }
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

			if tc.held {
				// The held event is a timer that the machine never armed, so deciding it later changes nothing: the machine
				// drops it as stale.
				held := supervise.Timer{Claim: rig.token, Kind: supervise.TimerPromptRetry, Generation: waiting.Generation, Seq: 1 << 40}
				reached, letGo := make(chan struct{}), make(chan struct{})
				reach, release := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(letGo) })
				t.Cleanup(release)
				rig.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
					if timer, ok := ev.(supervise.Timer); ok && token == rig.token && timer.Seq == held.Seq {
						reach()
						<-letGo
					}
				}
				if !rig.sup.post(rig.token, held) {
					t.Fatal("the premise: the supervisor took no event for the tester")
				}
				testwait.Receive(t, "the held event to reach the tester's machine", reached)
				ran := asks.answer(rig, "while an event waits undecided in the tester's inbox")
				c, kept := rig.claim(), rig.tasks.taskStartAsks.take(rig.issue.Key)
				rig.tasks.taskStartAsks.keep(rig.issue.Key, kept...)
				t.Logf("held: %d passes; starts %d -> %d; the roster keeps the asks of %v; answers: %d started not launched, %d machine "+
					"starts; claim %s generation %d in session %q, process %+v (ended %+v), pending %+v", ran, before, rig.starts(), kept,
					answers(answerStartedNotLaunched), answers(answerMachineStarts), c.State, c.Generation, c.Session, c.Locator,
					c.ProcessEnded, c.Pending)
				if ran == 0 {
					t.Fatalf("the premise: no roster pass answered the tester's ask while its event waited\n%s", asks.log())
				}
				if rig.starts() != before || answers(answerMachineStarts) != 0 {
					t.Fatalf("the pass whose replacement waited for the tester to decide its events made %d process starts, and the "+
						"tester's machine started it itself %d times; want none: the held start was answered \"not started\", and the "+
						"machine started it past the hold (stillFree) and past main's launch gate\n%s", rig.starts()-before,
						answers(answerMachineStarts), asks.log())
				}
				if c.State != waiting.State || c.Generation != waiting.Generation || c.Session != waiting.Session || c.Pending != nil {
					t.Fatalf("after the held replacement the tester is %s at generation %d in session %q holding %+v; before the pass it "+
						"was %s at generation %d in session %q holding no task: the held replacement moved the tester\n%s", c.State,
						c.Generation, c.Session, c.Pending, waiting.State, waiting.Generation, waiting.Session, asks.log())
				}
				if !slices.Equal(kept, []claim.Token{rig.token}) {
					t.Fatalf("after the held replacement the roster keeps the asks of %v; want the tester's ask kept for a later pass: "+
						"the held start lost the ask\n%s", kept, asks.log())
				}
				release()
				moveTurnDecided(t, rig.sup, rig.token)
				rig.rosterPass("the first roster pass after the tester decided its events")
			}
			ran := asks.answer(rig, "after the pass that answers the ask")
			c := rig.claim()
			t.Logf("after the start: %d more passes; starts %d -> %d; answers: %d started not launched, %d machine starts; "+
				"claim %s generation %d in session %q, process %+v (ended %+v), pending %+v", ran, before, rig.starts(),
				answers(answerStartedNotLaunched), answers(answerMachineStarts), c.State, c.Generation, c.Session, c.Locator, c.ProcessEnded,
				c.Pending)
			if rig.starts() != before+1 || answers(answerMachineStarts) != 0 {
				t.Fatalf("the pass over the free tester made %d process starts, and the tester's machine started it itself %d times; "+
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
