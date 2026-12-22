import Cores.Workflow.Faults.ResetReruns

/-!
# ResetWithdrawsHeld: a reset withdraws a held start of a stale step as a task's withdrawal does

Three planted faults of `supersedeReruns`'s withdrawal of held starts (Go `core/workflow/approval.go` and
`agent_wait.go` at CoreDeletions' 84c51654: `withdrawAgentWaits`, shared with `mootAgentTask`), on task `a` at its merge
with the reviewer's step (3) running again (`Faults/ResetReruns.lean`'s stepping). Each refutes
`ResetRerun.SupersedesOnlyStaleStarts`: every start moot the withdrawal adds names a held start of the task at a place
of its reruns off its own, with an episode, as superseded at the state's generation and as its run's end at an earlier
one (C5's `RerunStartSuperseded`).

- `refutes_episodeZero` and `refutes_priorGeneration` (TestAResetWithdrawsAHeldRerunStartAsTheTaskWithdrawsIt):
  4d334b0d's loop moots every held start at a rerun place as superseded: a start loaded with no episode gets a moot that
  names no open start, and one of an earlier generation is mooted as superseded, not as its run's end.
- `refutes_offRerun`: a withdrawal of every held start of the task moots one at a place that is not among its reruns.

Each `fires_*` is the planted fault on its state, `control_*` the copy meeting the property, `control_*_here` the copy on
the same state.
-/

namespace Workflow.Faults.ResetWithdrawsHeld

open Workflow Workflow.ResetRerun Workflow.Faults.ResetReruns

/-- 4d334b0d's `supersedeReruns`: each held start at a rerun place is mooted as superseded. -/
def supersedeAllSuperseded (st : Stepping) (t : Task) : Stepping := Id.run do
  let mut st := st
  for place in t.reruns do
    let (step, ok) := stepAt t place
    if ok then
      st := mootOwed st (fun o => o.task == t.id && o.place == place && o.role == step.role) Core.EntrySuperseded
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    if w.task == t.id && t.reruns.contains w.place && w.place != t.«at» then
      st := mootAgentWait st i Core.EntrySuperseded
    else i := i + 1
  return st

/-- A withdrawal of every held start of the task, at its reruns or not. -/
def supersedeEveryWait (st : Stepping) (t : Task) : Stepping :=
  withdrawAgentWaits st (fun w => w.task == t.id) Core.EntrySuperseded

/-- Task `a` at its merge, the reviewer's step running again, one start held at `place` for `role`. -/
def heldAt (place : Int64) (role : String) (generation : Int64) (episode : Core.EffectID) : Stepping :=
  here true [3] runs []
    [{ (default : AgentWaiter) with generation, task := "a", place, role, claim := "LEG-7/" ++ role, episode }]

def taskA (st : Stepping) : Task := st.s.tasks.getD 0 default

/-- A start moot among `effects` that names no held start of `t` that `SupersedesOnlyStaleStarts` lets the withdrawal
moot. -/
def StrayStartMoot (st : Stepping) (t : Task) (effects : List Effect) : Prop :=
  ∃ f ∈ effects, f.kind = EffectMoot ∧ f.moot.kind = "start" ∧
    ¬ ∃ w ∈ st.s.agentWaiters, w.task = t.id ∧ w.place ∈ t.reruns ∧ w.place ≠ t.«at» ∧ w.episode ≠ 0 ∧
      f.moot.episode = w.episode ∧
      f.moot.by_ = (if w.generation != st.s.generation then Core.RunEnd else Core.EntrySuperseded)

instance (st : Stepping) (t : Task) (effects : List Effect) : Decidable (StrayStartMoot st t effects) := by
  unfold StrayStartMoot; infer_instance

/-- `SupersedesOnlyStaleStarts` refuses a withdrawal that adds a stray start moot on a stepping with no effects. -/
theorem refutes_of {sup : Stepping → Task → Stepping} {X : Stepping} (h0 : X.effects = [])
    (hs : StrayStartMoot X (taskA X) (sup X (taskA X)).effects) : ¬ SupersedesOnlyStaleStarts sup := fun h => by
  obtain ⟨f, hf, hk, hm, hn⟩ := hs
  obtain ⟨l, hl, hall⟩ := h X (taskA X)
  rw [h0, List.nil_append] at hl
  rw [hl] at hf
  exact hn (hall f hf hk hm)

/-! ## A start loaded with no episode at the rerun place 3 -/

def episodeZero : Stepping := heldAt 3 Reviewer 3 0

theorem fires_episodeZero :
    episodeZero.effects = [] ∧
    StrayStartMoot episodeZero (taskA episodeZero) (supersedeAllSuperseded episodeZero (taskA episodeZero)).effects := by
  decide +kernel

/-- CLOSED: `SupersedesOnlyStaleStarts` refuses a moot of a held start with no episode. -/
theorem refutes_episodeZero : ¬ SupersedesOnlyStaleStarts supersedeAllSuperseded :=
  refutes_of fires_episodeZero.1 fires_episodeZero.2

theorem control_episodeZero : SupersedesOnlyStaleStarts supersedeReruns := supersedeReruns_starts

theorem control_episodeZero_here :
    ¬ StrayStartMoot episodeZero (taskA episodeZero) (supersedeReruns episodeZero (taskA episodeZero)).effects := by
  decide +kernel

/-! ## A held start of the generation before the state's (3) at the rerun place 3 -/

def priorGeneration : Stepping := heldAt 3 Reviewer 2 9

theorem fires_priorGeneration :
    priorGeneration.effects = [] ∧
    StrayStartMoot priorGeneration (taskA priorGeneration)
      (supersedeAllSuperseded priorGeneration (taskA priorGeneration)).effects := by
  decide +kernel

/-- CLOSED: `SupersedesOnlyStaleStarts` refuses a held start of an earlier generation mooted as superseded. -/
theorem refutes_priorGeneration : ¬ SupersedesOnlyStaleStarts supersedeAllSuperseded :=
  refutes_of fires_priorGeneration.1 fires_priorGeneration.2

theorem control_priorGeneration : SupersedesOnlyStaleStarts supersedeReruns := supersedeReruns_starts

theorem control_priorGeneration_here :
    ¬ StrayStartMoot priorGeneration (taskA priorGeneration)
      (supersedeReruns priorGeneration (taskA priorGeneration)).effects := by
  decide +kernel

/-! ## A held start of the tester's step at 2, which is no rerun place -/

def offRerun : Stepping := heldAt 2 Tester 3 9

theorem fires_offRerun :
    offRerun.effects = [] ∧
    StrayStartMoot offRerun (taskA offRerun) (supersedeEveryWait offRerun (taskA offRerun)).effects := by
  decide +kernel

/-- CLOSED: `SupersedesOnlyStaleStarts` refuses a moot of a held start that is not stale. -/
theorem refutes_offRerun : ¬ SupersedesOnlyStaleStarts supersedeEveryWait :=
  refutes_of fires_offRerun.1 fires_offRerun.2

theorem control_offRerun : SupersedesOnlyStaleStarts supersedeReruns := supersedeReruns_starts

theorem control_offRerun_here :
    ¬ StrayStartMoot offRerun (taskA offRerun) (supersedeReruns offRerun (taskA offRerun)).effects := by
  decide +kernel

/-- info: 'Workflow.Faults.ResetWithdrawsHeld.refutes_episodeZero' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_episodeZero
/-- info: 'Workflow.Faults.ResetWithdrawsHeld.refutes_priorGeneration' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_priorGeneration
/-- info: 'Workflow.Faults.ResetWithdrawsHeld.refutes_offRerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_offRerun
/-- info: 'Workflow.Faults.ResetWithdrawsHeld.control_offRerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_offRerun

end Workflow.Faults.ResetWithdrawsHeld
