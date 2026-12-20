import Cores.Workflow.S6Bound
import Cores.Workflow.S6Cases

/-!
# Fault: a lost worker's entry owed again however often its sessions end (INFRA-6532)

The plant is the copy's `step` with the lost worker judged as `workerLostJudge` judges it but with its bound removed
(`unbounded`: a stop is a re-owe of the same entry, as Go's judge without its `w.Limit > 0 && lostAtRun(...) + 1 >=
w.Limit` check decides). It shows that `S6Bound.restarts_bounded` reads the bound:

- `fires`: under the limit 1, the tester's first lost session of `Witness.at_ 3` owes its entry again;
- `control`: the copy stops it there, owing nothing again;
- `refutes`: the plant breaks the guarantee: one owe again within the hour, above `L - 1 = 0`, along events that meet
  `S6Bound.Hyps` (`hyps`).
-/

namespace Workflow.Faults.S6RestartUnbounded

open Workflow Workflow.S6Bound

/-- The judge's decision with the bound removed. -/
def unbounded : Restart → Restart
  | .stopped o p _ => .reowe o (some p)
  | d => d

/-- The copy's `step`, with each lost worker judged unbounded. -/
def stepWith (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventWorkerLost then restartOut s e.«at» (unbounded (workerLostJudge s e.«at» e.workerLost))
  else step s e

/-- The tester's lost session under the deployment's limit 1. -/
def lost : WorkerLost := { S6Cases.lostTester with limit := 1 }

def events : List Event := [NewWorkerLost 200 lost]

/-- The tester's run of task `a`'s step 3, at entry 1. -/
def testerRun : LostWorker := { claim := "t", task := "a", place := 3, entry := 1, «at» := 0, n := 0 }

theorem fires : reowesWithin stepWith (Witness.at_ 3) events testerRun 200 = 1 := by decide +kernel

theorem control : reowesWithin step (Witness.at_ 3) events testerRun 200 = 0 := by decide +kernel

theorem hyps : Hyps (Witness.at_ 3) events 1 := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem refutes : ¬ Bounded stepWith := by
  intro h
  have h1 := h (Witness.at_ 3) events 1 (by decide) hyps testerRun 200
  have h2 : (1 : Int64).toInt = 1 := by decide
  rw [fires, h2] at h1
  omega

end Workflow.Faults.S6RestartUnbounded

/-- info: 'Workflow.Faults.S6RestartUnbounded.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Faults.S6RestartUnbounded.refutes
