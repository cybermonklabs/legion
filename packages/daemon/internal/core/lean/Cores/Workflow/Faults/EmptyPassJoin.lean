import Cores.Workflow.ProgressCloseRead
import Cores.Workflow.ProgressStalls

/-!
# EmptyPassJoin: a pass at no commit that blocks the join and the finish

A step that passes at no commit and with no pull request records an empty passed head (`passAttested`). Such a task
finished with no work to join (LEGION 2026-12-20 18:32Z). Before the rule, a dependent's join was never ready while
one of its inputs had an empty passed head (`joinInputs` returned not ready), and a passed task at an empty head was
never made done (`finishPass` required its own head current and held). `Progress.Stalls.sE` was then a stall: `t` passed,
its need `u` done at an empty head, and neither moved.

- `joinInputsOld`: the plant, the old guard: an input at an empty passed head makes the join not ready.
- `JoinReady`: the rule: a join whose every input passed its steps is ready, and takes no empty head.
- `copy_joinReady`: the copy keeps it. `old_refuted`: the plant does not, at `sE`'s `t`.
- `control`: where every input passed at a commit, the plant and the copy take the same join.
- `finish_empty_done`: a passed task at an empty head, its needs done, is made done by the settle; `finish_control`: a
  passed task at an empty head whose need is not done is not.
- `sE_moves`: the copy moves `sE`: the settle rejoins `t` at its new join, so `sE` is no rest.
-/

namespace Workflow.Faults.EmptyPassJoin

open Workflow

/-- The plant: Go's `joinInputs` before the rule, where an input at an empty passed head made the join not ready. -/
def joinInputsOld (tasks : List Task) (t : Task) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  for id in t.needs ++ implementationInputs tasks t do
    let (need, ok) := taskOf tasks id
    if !ok || !stepsPassed need || need.passedHead == "" then
      return ([], false)
    inputs := putInput inputs { key := id, head := need.passedHead }
    if t.needs.contains id && need.joinedHead != "" && need.joinedHead != need.passedHead then
      inputs := putInput inputs { key := "work:" ++ id, head := need.joinedHead }
  return (inputs, true)

/-- The rule: a join whose every input names a task that passed its steps is ready. -/
def JoinReady (j : List Task → Task → List Input × Bool) : Prop :=
  ∀ (tasks : List Task) (t : Task), (∀ id ∈ t.needs ++ implementationInputs tasks t,
    (taskOf tasks id).2 = true ∧ stepsPassed (taskOf tasks id).1 = true) → (j tasks t).2 = true

theorem copy_joinReady : JoinReady joinInputs := fun _ _ h => Progress.Close.joinInputs_ready h

/-- At `sE`, `t`'s need `u` passed its steps at an empty head: the copy's join is ready and takes no head, the plant's
is not ready. -/
theorem old_fires :
    (∀ id ∈ Progress.Stalls.tE.needs ++ implementationInputs Progress.Stalls.sE.tasks Progress.Stalls.tE,
      (taskOf Progress.Stalls.sE.tasks id).2 = true ∧ stepsPassed (taskOf Progress.Stalls.sE.tasks id).1 = true) ∧
    (joinInputsOld Progress.Stalls.sE.tasks Progress.Stalls.tE).2 = false ∧
    joinInputs Progress.Stalls.sE.tasks Progress.Stalls.tE = ([], true) := by
  decide +kernel

theorem old_refuted : ¬ JoinReady joinInputsOld := by
  intro h
  obtain ⟨hp, hold, -⟩ := old_fires
  rw [h _ _ hp] at hold
  exact absurd hold (by decide)

/-- `u` of `sE`, passed at a commit. -/
def uAt : Task := { Progress.Stalls.uE with passedHead := "hu" }

/-- **Control**: where every input passed at a commit, the plant takes the copy's join. -/
theorem control :
    joinInputsOld [uAt, Progress.Stalls.tE] Progress.Stalls.tE = joinInputs [uAt, Progress.Stalls.tE] Progress.Stalls.tE ∧
      (joinInputs [uAt, Progress.Stalls.tE] Progress.Stalls.tE).2 = true := by
  decide +kernel

/-- A planner step that writes no code. -/
def planStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

/-- `p` passed its planning at no commit. -/
def pTask : Task := { (default : Task) with id := "p", line := [planStep], «at» := 1, state := TaskPassed }

/-- `d` implements and needs `p`. -/
def dTask : Task := { (default : Task) with
  id := "d", line := [Progress.Stalls.implStep], «at» := 1, state := TaskRunning, needs := ["p"] }

def planned : State := { (default : State) with attests := true, tasks := [pTask, dTask], runningAgentsKnown := true }

/-- **A pass at no commit finishes**: the settle makes `p` done, and `d`'s join is ready with no head. -/
theorem finish_empty_done :
    ((settle planned 5).1.tasks.getD 0 default).state = TaskDone ∧ joinInputs planned.tasks dTask = ([], true) := by
  decide +kernel

/-- `q`, a planner still running. -/
def qTask : Task := { (default : Task) with id := "q", line := [planStep], «at» := 1, state := TaskRunning }

/-- `p` passed at no commit, but needs `q`, which is not done. -/
def plannedWaits : State := { planned with tasks := [{ pTask with needs := ["q"] }, dTask, qTask] }

/-- **Control**: a pass at no commit whose need is not done is not made done: the finish still reads the needs. -/
theorem finish_control : ((settle plannedWaits 5).1.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

/-- **`sE` is no rest**: the copy's settle moves it. -/
theorem sE_moves : (settle Progress.Stalls.sE 5).1 ≠ Progress.Stalls.sE := by
  decide +kernel

/-- info: 'Workflow.Faults.EmptyPassJoin.copy_joinReady' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_joinReady
/-- info: 'Workflow.Faults.EmptyPassJoin.old_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_fires
/-- info: 'Workflow.Faults.EmptyPassJoin.old_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_refuted
/-- info: 'Workflow.Faults.EmptyPassJoin.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.EmptyPassJoin.finish_empty_done' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms finish_empty_done
/-- info: 'Workflow.Faults.EmptyPassJoin.finish_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms finish_control
/-- info: 'Workflow.Faults.EmptyPassJoin.sE_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sE_moves

end Workflow.Faults.EmptyPassJoin
