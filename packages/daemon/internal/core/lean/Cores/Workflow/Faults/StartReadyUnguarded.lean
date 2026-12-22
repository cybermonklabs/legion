import Cores.Workflow.VersionRules

/-!
# StartReadyUnguarded: the engine's start of ready tasks starts a task while a task verifies

`startReady` without its verifying guard (`startReadyUnguarded`) starts each ready task whatever the issue's phase, so
each caller needs a guard of its own; a caller without one (the gate, a transition, the core's door) starts a task at
the generation that verifies, its join reading a need done at an empty head, never ready. The guard in `startReady`
(`workflow/tasks.go:114-119`) holds every caller.

- `StartRule sr`: over a state where a task verifies, the start writes nothing.
- `start_rule`: the copy's `startReady` meets it (`VersionRules.startReady_holds`).
- `plant_starts`: `a` verifying at an empty head, `x` needing it and waiting at no act: the unguarded start puts `x` at
  its first step, waiting for a join that is never ready, where the copy's start writes nothing. `refutes`:
  `start_rule`'s statement refuses the plant.
- `control`: `a` done (no task verifies): both starts put `x` at its first step alike.
-/

namespace Workflow.Faults.StartReadyUnguarded

open Workflow Workflow.VersionRules

/-- Over a state where a task verifies, a start writes nothing. -/
def StartRule (sr : State → State) : Prop :=
  ∀ s : State, aTaskVerifies s.tasks = true → sr s = s

/-- The copy's start meets the rule. -/
theorem start_rule : StartRule startReady := fun _ h => startReady_holds h

/-- `x` waiting at no act, needing `a`. -/
def xWaiting : Task := { xGiven with state := TaskRunning }

/-- The issue in verifying over `a`, at an empty head; `x` waits at no act. -/
def heldState : State := { endedState (aEnded "") with tasks := [aEnded "", xWaiting] }

/-- **The plant starts `x` while a task verifies**: the unguarded start puts `x` at its first step, waiting for a join
that is never ready (`a` at an empty head); the copy's start writes nothing. -/
theorem plant_starts :
    aTaskVerifies heldState.tasks = true ∧ ((startReadyUnguarded heldState).tasks.getD 1 default).«at» = 1 ∧
      ((startReadyUnguarded heldState).tasks.getD 1 default).wait = WaitJoin ∧
      joinInputs (startReadyUnguarded heldState).tasks ((startReadyUnguarded heldState).tasks.getD 1 default) =
        ([], false) ∧
      startReady heldState = heldState := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `start_rule`'s statement refuses the plant. -/
theorem refutes : ¬ StartRule startReadyUnguarded := by
  intro h
  have := h heldState (by decide +kernel)
  have hx := congrArg (fun s : State => (s.tasks.getD 1 default).«at») this
  exact absurd hx (by decide +kernel)

/-- The issue at its work: `a` done, `x` waiting at no act. -/
def freeState : State :=
  { endedState (aEnded "") with tasks := [{ aEnded "" with state := TaskDone }, xWaiting] }

/-- **Control**: where no task verifies, both starts put `x` at its first step alike. -/
theorem control :
    aTaskVerifies freeState.tasks = false ∧ startReady freeState = startReadyUnguarded freeState ∧
      ((startReady freeState).tasks.getD 1 default).«at» = 1 := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Faults.StartReadyUnguarded.start_rule' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms start_rule
/--
info: 'Workflow.Faults.StartReadyUnguarded.plant_starts' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_starts
/-- info: 'Workflow.Faults.StartReadyUnguarded.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.StartReadyUnguarded.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.StartReadyUnguarded
