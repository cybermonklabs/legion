import Cores.Workflow.VersionRules

/-!
# CarriedJoinReadsHead: a need carried from an ended change joins at its passed head

The unfiltered join (`joinInputsUnfiltered`; `record.StoredPlan.JoinInputs` without its carried-need case,
`record/attestations.go`) reads every need at its passed head. At rule (1)'s next change, a need carried from the ended
change is no work of the change: the plan carried with its run state, the change's gate opened on a run that attests,
`x` waits at its first step for a join that is never ready, `a`'s passed head being empty. A need carried from an ended
change joins only as what of it merged.

- `CarriedJoinRule joinFn`: a join whose every need and implementation input is a carried need that did not merge takes
  the base: ready, with no input.
- `carried_join_rule`: the copy's local loop meets it (`VersionRules.carried_unmerged_base`).
- `probe_red`: the probe's case (`a` ended at an empty head): the plant's join is not ready. `unmerged_red`: the
  non-empty case (`a` passed at `h1` before the change ended, its work unmerged): the plant's join takes `h1`.
  `refutes`: `carried_join_rule`'s statement refuses the plant.
- `control`: the in-change case (`x` needing `a` of the running change, passed at `h1`): the plant's join and the copy's
  alike take `h1`.
-/

namespace Workflow.Faults.CarriedJoinReadsHead

open Workflow Workflow.VersionRules

/-- The carried-need case over a join function. -/
def CarriedJoinRule (joinFn : List Task → Task → List Input × Bool) : Prop :=
  ∀ (tasks : List Task) (t : Task),
    (∀ id ∈ t.needs ++ implementationInputs tasks t, carriedUnmerged (taskOf tasks id).1 = true) →
    joinFn tasks t = ([], true)

/-- The copy's join meets the carried-need case. -/
theorem carried_join_rule : CarriedJoinRule joinLocalInputs := carried_unmerged_base

/-- **Red: the probe's case**: at the change's gate, the plant's join of `x` is never ready. -/
theorem probe_red :
    joinInputsUnfiltered (gate (changed (aEnded ""))).tasks (xAtGate (aEnded "")) = ([], false) := by
  decide +kernel

/-- **Red: the non-empty case**: the plant's join takes `a`'s unmerged head. -/
theorem unmerged_red :
    joinInputsUnfiltered (gate (changed (aEnded "h1"))).tasks (xAtGate (aEnded "h1")) =
      ([{ key := "a", head := "h1" }], true) := by
  decide +kernel

/-- `carried_join_rule`'s statement refuses the plant, at the probe's case. -/
theorem refutes : ¬ CarriedJoinRule joinInputsUnfiltered := by
  intro h
  have := h (gate (changed (aEnded ""))).tasks (xAtGate (aEnded "")) (by decide +kernel)
  rw [probe_red] at this
  exact absurd this (by decide)

/-- **Control: the in-change case**: `x` needing `a` of the running change joins `a`'s passed head under both. -/
theorem control :
    joinInputsUnfiltered inChange (inChange.getD 1 default) = ([{ key := "a", head := "h1" }], true) ∧
      joinLocalInputs inChange (inChange.getD 1 default) = joinInputsUnfiltered inChange (inChange.getD 1 default) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Faults.CarriedJoinReadsHead.carried_join_rule' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms carried_join_rule
/-- info: 'Workflow.Faults.CarriedJoinReadsHead.probe_red' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms probe_red
/--
info: 'Workflow.Faults.CarriedJoinReadsHead.unmerged_red' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unmerged_red
/-- info: 'Workflow.Faults.CarriedJoinReadsHead.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.CarriedJoinReadsHead.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.CarriedJoinReadsHead
