import Cores.Workflow.S6Bound
import Cores.Workflow.S6Cases

/-!
# Fault: a bound that a ready agent clears (INFRA-6532)

The plant is the copy's `step` where a ready agent (`agentAvailable`) also clears the kept points of lost workers, so
the count `lostAtRun` reads starts again from none after each ready. Go's judge clears no point on a retry, a ready agent
or a delivered start (`workerLostJudge`'s comment); the copy writes the points only at a lost worker (`step_lostWorkers`).
It shows that `S6Bound.restarts_bounded` reads that no other event clears them:

- `fires`: under the limit 2, the tester's session of `Witness.at_ 3` ends, its owed entry is delivered, an agent is
  ready, and the session ends again within the hour: the plant owes the entry again both times;
- `control`: the copy owes it again the first time and stops it the second;
- `refutes`: the plant breaks the guarantee: two owes again within the hour, above `L - 1 = 1`, along events that meet
  `S6Bound.Hyps` (`hyps`).
-/

namespace Workflow.Faults.S6RestartReadyClears

open Workflow Workflow.S6Bound

/-- The copy's `step`, with a ready agent clearing the kept points. -/
def stepWith (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAgentAvailable then ({ (step s e).1 with lostWorkers := [] }, (step s e).2) else step s e

/-- The tester's lost session under the deployment's limit 2. -/
def lost : WorkerLost := { S6Cases.lostTester with limit := 2 }

def firstEnd : Event := NewWorkerLost 200 lost

/-- The id of the owe the first end makes (its `owe_entry`, the step's first effect). -/
def owedId : Core.EffectID := ((step (Witness.at_ 3) firstEnd).2.getD 0 default).id

/-- The end, the delivery of its owed entry, a ready agent, and the end again, within the hour. -/
def events : List Event :=
  [firstEnd, NewDelivered 201 owedId, NewAgentAvailable 202 (Witness.at_ 3).generation, NewWorkerLost 203 lost]

/-- The tester's run of task `a`'s step 3, at entry 1. -/
def testerRun : LostWorker := { claim := "t", task := "a", place := 3, entry := 1, «at» := 0, n := 0 }

theorem fires : reowesWithin stepWith (Witness.at_ 3) events testerRun 203 = 2 := by decide +kernel

theorem control : reowesWithin step (Witness.at_ 3) events testerRun 203 = 1 := by decide +kernel

theorem hyps : Hyps (Witness.at_ 3) events 2 := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem refutes : ¬ Bounded stepWith := by
  intro h
  have h1 := h (Witness.at_ 3) events 2 (by decide) hyps testerRun 203
  have h2 : (2 : Int64).toInt = 2 := by decide
  rw [fires, h2] at h1
  omega

end Workflow.Faults.S6RestartReadyClears

/-- info: 'Workflow.Faults.S6RestartReadyClears.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Faults.S6RestartReadyClears.refutes
