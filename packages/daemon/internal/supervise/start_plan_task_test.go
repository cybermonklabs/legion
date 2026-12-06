package supervise

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// judgedAsTheRecord is a judge of a delivery's or a start's work (Deps.PhaseHolds) that answers
// as record.PhaseHolds answers an issue standing at at, where task a is held or stopped at at
// beside task b's step there: a's work holds nowhere (record.Issue.TaskWorksAt: a held task's step
// is held, and a stopped task runs none), b's holds at at, and work naming no task holds at at,
// the phase the issue stands in. *aRuns, where the test gives it, says a still runs unheld at at,
// for a test whose task a is held during a wait. Each plan task it is asked of is appended to
// *asked where the test gives a list.
func judgedAsTheRecord(at phase.Phase, aRuns *bool, asked *[]string) func(context.Context, Claim, Delivery) (bool, error) {
	return func(_ context.Context, _ Claim, d Delivery) (bool, error) {
		if asked != nil {
			*asked = append(*asked, d.PlanTask)
		}
		if d.PlanTask == "a" {
			return aRuns != nil && *aRuns && d.Phase == at, nil
		}
		return d.Phase == at, nil
	}
}

// placeOf is the word for the place of a task whose step runs as at: its merge or its retro.
func placeOf(at phase.Phase) string {
	if at == phase.Merging {
		return "merge"
	}
	return "retro"
}

// A workflow start names the plan task whose step it starts (StartWork.PlanTask), and the machine
// judges it under its lock by that task (startHolds), as the outbox's own read of the row did
// (record.Issue.HoldsStart): a spawn for task a, held or stopped at its merge or its retro beside
// task b's, starts nothing and answers ErrStartLeft, though b stands the issue in that phase; a
// spawn for b starts the process, and so does one that names no plan task, which the judge answers
// on the phase the issue stands in. The judge is asked once, of the start's own plan task.
//
// The fault it catches is startHolds judging a start by its phase and run alone (its control:
// startHolds asking the judge of a Delivery of the start's phase and run with no plan task, under
// which the judge is asked of no task and every spawn for task a starts the process).
func TestAStartOfAHeldOrStoppedTasksWorkIsJudgedByItsPlanTask(t *testing.T) {
	for _, stood := range []string{"held", "stopped"} {
		for _, at := range []phase.Phase{phase.Merging, phase.Retro} {
			for _, tc := range []struct {
				task   string
				starts bool
			}{{"a", false}, {"b", true}, {"", true}} {
				t.Run(fmt.Sprintf("task a %s at its %s beside task b's, a spawn for task %q", stood, placeOf(at), tc.task), func(t *testing.T) {
					var asked []string
					h := newBareHarness(t)
					h.deps.PhaseHolds = judgedAsTheRecord(at, nil, &asked)
					if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
						t.Fatal(err)
					}
					h.start(queuedClaim())

					err := h.handle(RequestSpawn{Claim: testToken, Start: StartWork{Phase: at, Generation: 1, PlanTask: tc.task}})

					if len(asked) != 1 || asked[0] != tc.task {
						t.Fatalf("the spawn asked the judge of the plan tasks %q, want once, of %q", asked, tc.task)
					}
					if tc.starts {
						if err != nil {
							t.Fatalf("the spawn for task %q = %v, want it to start the process", tc.task, err)
						}
						h.wantStarts(testToken, 1)
						h.wantState(StateLaunching)
						return
					}
					if !errors.Is(err, ErrStartLeft) {
						t.Fatalf("the spawn for task a = %v, want ErrStartLeft", err)
					}
					h.wantStarts(testToken, 0)
					h.wantState(StateQueued)
				})
			}
		}
	}
}

// Each door a workflow start brings its claim back by judges the start's plan task: the resume by
// rule of a claim the daemon suspended and the retry of a failed claim, under the machine's lock
// before anything of the claim changes, and the turn of a launch the wake pacing parked, which
// judges the start the claim keeps in memory (Claim.Start, its plan task among it). A start for
// task a, held at its merge beside task b's, resumes no session and retries nothing, and a parked
// start for a that a still ran when it was asked starts no process once a is held at the turn: the
// claim is suspended for the daemon, and a's task it holds is retired with it, since its send
// would drop it too (pendingWorkHolds, pendingDrop). The controls are the same doors for task b,
// whose work holds.
//
// The faults it catches are startHolds judging a start with no plan task (its control: startHolds
// asking the judge of the start's phase and run alone, under which every door for task a starts the
// process) and the claim keeping the start without its plan task (its control: StartWork.kept
// clearing PlanTask, under which the parked start for a launches at its turn).
func TestEachDoorOfAStartJudgesTheStartsPlanTask(t *testing.T) {
	for _, tc := range []struct {
		task   string
		starts bool
	}{{"a", false}, {"b", true}} {
		start := StartWork{Phase: phase.Merging, Generation: 1, PlanTask: tc.task}
		t.Run(fmt.Sprintf("a resume by rule for task %q", tc.task), func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.PhaseHolds = judgedAsTheRecord(phase.Merging, nil, nil)
			suspended := queuedClaim()
			suspended.State, suspended.Generation, suspended.Session, suspended.SessionFile = StateSuspended, 1, session, sessionFile
			suspended.SuspendedBy = SuspendedByDaemon
			if err := h.store.PutClaim(h.ctx, suspended); err != nil {
				t.Fatal(err)
			}
			h.start(suspended)

			err := h.handle(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase", Start: start})

			if tc.starts {
				if err != nil {
					t.Fatalf("the resume by rule for task b = %v, want it to resume the session", err)
				}
				h.wantCalls("Resume", 1)
				return
			}
			if got := h.claim(); !errors.Is(err, ErrStartLeft) || got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon {
				t.Fatalf("the resume by rule for task a = %v, the claim %s by %q; want ErrStartLeft and the claim suspended by the daemon as it was",
					err, got.State, got.SuspendedBy)
			}
			h.wantCalls("Resume", 0)
		})
		t.Run(fmt.Sprintf("a retry for task %q", tc.task), func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.PhaseHolds = judgedAsTheRecord(phase.Merging, nil, nil)
			failed := queuedClaim()
			failed.State, failed.Generation, failed.Session, failed.SessionFile = StateFailed, 1, session, sessionFile
			failed.Failure, failed.FailureCause = "launch failures ran out", CauseNeverRegistered
			if err := h.store.PutClaim(h.ctx, failed); err != nil {
				t.Fatal(err)
			}
			h.start(failed)

			err := h.handle(RequestRetry{Claim: testToken, Start: start})

			if tc.starts {
				if err != nil {
					t.Fatalf("the retry for task b = %v, want it to relaunch the claim", err)
				}
				h.wantStarts(testToken, 1)
				return
			}
			if got := h.claim(); !errors.Is(err, ErrStartLeft) || got.State != StateFailed || got.Failure != failed.Failure {
				t.Fatalf("the retry for task a = %v, the claim %s with failure %q; want ErrStartLeft and the failed claim as it was",
					err, got.State, got.Failure)
			}
			h.wantStarts(testToken, 0)
		})
		t.Run(fmt.Sprintf("a parked start for task %q at its turn", tc.task), func(t *testing.T) {
			aRuns := true
			h := pacedHarness(t, wakeRate, func(d *Deps) { d.PhaseHolds = judgedAsTheRecord(phase.Merging, &aRuns, nil) })
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token})
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: start})
			h.mustPostTo(second, RequestDeliver{Claim: secondToken, Task: "merge the task's pull request", Phase: phase.Merging,
				Generation: 1, PlanTask: tc.task})
			if got := h.claimOf(second); got.State != StateLaunching || got.Start.PlanTask != tc.task {
				t.Fatalf("the parked start's claim is %s keeping the start %+v, want %s keeping the plan task %q",
					got.State, got.Start, StateLaunching, tc.task)
			}
			h.wantStarts(secondToken, 0)

			aRuns = false
			h.clock.Advance(wakeInterval + wakePart)
			h.settle(second)

			got := h.claimOf(second)
			if tc.starts {
				h.wantStarts(secondToken, 1)
				if got.State != StateLaunching {
					t.Fatalf("the parked start's claim for task b is %s after its turn, want %s", got.State, StateLaunching)
				}
				return
			}
			h.wantStarts(secondToken, 0)
			if got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Pending != nil {
				t.Fatalf("the parked start's claim for task a after its turn = %s by %q holding %+v, want suspended by the daemon holding no task",
					got.State, got.SuspendedBy, got.Pending)
			}
			h.wantNoTimerFaults()
		})
	}
}

// A claim's pending task names the plan task its start named (Delivery.PlanTask), and its send
// puts it to the judge whole (pendingDrop, phaseHolds): task a's task, a held or stopped at its
// merge or its retro beside task b's, is dropped rather than sent, though b stands the issue in
// that phase, and b's task, and a task that names no plan task, judged on the phase the issue
// stands in, are sent. A launch that waited for a start whose work the issue left goes on only for
// a pending task its send would deliver (pendingWorkHolds): over a's task it suspends the claim
// with no process started, and over b's task or a task that names none it starts the process.
//
// The fault it catches is a drop that judges a pending task with no plan task (its control: the
// delivery queue builds with no PlanTask, or the judge handed a delivery without it, under which
// a's task is sent and the launch goes on for it).
func TestATaskOfAHeldOrStoppedTaskIsDroppedAtItsSend(t *testing.T) {
	for _, stood := range []string{"held", "stopped"} {
		for _, at := range []phase.Phase{phase.Merging, phase.Retro} {
			for _, tc := range []struct {
				task  string
				sends bool
			}{{"a", false}, {"b", true}, {"", true}} {
				t.Run(fmt.Sprintf("task a %s at its %s beside task b's, the task of task %q", stood, placeOf(at), tc.task), func(t *testing.T) {
					var asked []string
					h := newBareHarness(t)
					h.deps.PhaseHolds = judgedAsTheRecord(at, nil, &asked)
					if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
						t.Fatal(err)
					}
					h.start(queuedClaim())
					h.reach(StateReady)

					h.must(RequestDeliver{Claim: testToken, Task: "do the task's work", Phase: at, Generation: 1, PlanTask: tc.task})

					if len(asked) == 0 || asked[len(asked)-1] != tc.task {
						t.Fatalf("the send asked the judge of the plan tasks %q, want last of %q", asked, tc.task)
					}
					if tc.sends {
						if prompts := h.wantPrompts(1); prompts[0].Message != "do the task's work" {
							t.Fatalf("the task of task %q was sent as %+v, want its own text", tc.task, prompts[0])
						}
						return
					}
					h.wantPrompts(0)
					if p := h.claim().Pending; p != nil {
						t.Fatalf("the claim still holds task a's task %+v, want it dropped", p)
					}
					if lines := h.logs.lines("supervise: the issue has left the phase this task was queued for"); len(lines) != 1 {
						t.Fatalf("the drop's lines = %v, want the one line of a task whose phase its issue left", lines)
					}
				})
			}
		}
	}
	for _, tc := range []struct {
		task   string
		goesOn bool
	}{{"a", false}, {"b", true}, {"", true}} {
		t.Run(fmt.Sprintf("a parked start whose work its issue left, over the task of task %q at its merge", tc.task), func(t *testing.T) {
			startHolds := true
			record := judgedAsTheRecord(phase.Merging, nil, nil)
			h := pacedHarness(t, wakeRate, func(d *Deps) {
				d.PhaseHolds = func(ctx context.Context, c Claim, d Delivery) (bool, error) {
					if d.Phase == phase.Testing {
						return startHolds, nil
					}
					return record(ctx, c, d)
				}
			})
			other := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.mustPostTo(other, RequestSpawn{Claim: secondToken})
			h.must(RequestSpawn{Claim: h.token, Start: StartWork{Phase: phase.Testing, Generation: 1}})
			h.wantState(StateLaunching)

			startHolds = false
			h.must(RequestDeliver{ID: "outbox:41", Row: 41, Claim: h.token, Task: "merge the task's pull request", Phase: phase.Merging,
				Generation: 1, PlanTask: tc.task})
			h.advance(wakeInterval + wakePart)

			got := h.claim()
			if tc.goesOn {
				h.wantStarts(h.token, 1)
				if got.State != StateLaunching || got.Pending == nil || got.Pending.PlanTask != tc.task {
					t.Fatalf("the parked start's claim after its turn = %s holding %+v, want launching, holding the task of task %q",
						got.State, got.Pending, tc.task)
				}
				return
			}
			h.wantStarts(h.token, 0)
			if got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Pending != nil {
				t.Fatalf("the parked start's claim after its turn = %s by %q holding %+v, want suspended by the daemon holding no task",
					got.State, got.SuspendedBy, got.Pending)
			}
		})
	}
}
