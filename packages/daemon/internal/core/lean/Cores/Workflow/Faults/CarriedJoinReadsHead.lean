import Cores.Workflow.VersionRules

/-!
# CarriedJoinReadsHead: a need carried from an ended change joins at its passed head

The unfiltered join (`joinInputsUnfiltered`) tries to read every need at its passed head. In the probe, `a`
implements, so the no-work exception cannot skip it. At rule (1)'s next change, `a` is carried unmerged and
`x` waits at its first step for a join. The unfiltered join is never ready when `a`'s passed head is empty;
the copy skips `a` because it was carried unmerged.

- `CarriedJoinRule joinFn`: a join whose every need and implementation input is a carried need that did not merge takes
  the base: ready, with no input.
- `carried_join_rule`: the copy's `joinInputs` meets it (`VersionRules.carried_unmerged_base`).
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
theorem carried_join_rule : CarriedJoinRule joinInputs := carried_unmerged_base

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
      joinInputs inChange (inChange.getD 1 default) = joinInputsUnfiltered inChange (inChange.getD 1 default) := by
  obtain ⟨hcopy, hagree⟩ := in_change_control
  exact ⟨hagree.symm.trans hcopy, hagree⟩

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
