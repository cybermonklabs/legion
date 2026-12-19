import Cores.Workflow.SettleDetermined
import Cores.Workflow.AcceptedOnly
import Cores.Workflow.AcceptedPlaceCases

/-!
# Planted faults: the start effect does not name the owner's sign-off, or names a place it was handed

Before LEGION's decision of 2026-12-18 (00:59Z), the workflow core's start effect named no sign-off: the move out of an
owner's acceptance owed the next step's start with no accepted place, and the engine inferred the sign-off from the
state's shape (`signedOffFrom` in `corerun/workflowcore/carry.go`, `keepAcceptedRows` in `save.go`).
`signOffsUnnamed` and `attestationsUnnamed` are the copy's two sign-off moves with that behaviour: each moves as the
copy moves, and no effect it writes names an accepted place (`unaccepted`).

- `signOffs_differs`: on `SignOffRules.signedAt` the copy's pass owes the retro's start naming place 2, the reviewer's
  step the owner accepted, and the fault's names 0. `signOffs_refutes`: the fault fails the sign-off rule
  (`SignOffRules.SignOffsFor`), which fixes the pass's output. `signOffs_copy_meets` is the control.
- `attestations_differs`: on `attestingAt`, a task of an attesting plan waiting for attestation at its signed-off
  acceptance, the copy's move names place 2 and the fault's 0. `attestations_refutes`: the fault fails the attestation
  settle's rule (`SettlePasses.AttestationsSettled`), which fixes its output (`SettleDetermined.settled_is_the_copy`).
  `attestations_copy_meets` is the control.

A second fault is the other way to get the field wrong: `stepHandedKept` is the copy's `step` where the `await_agent`
an `AwaitAgent` answers names the place its handed start names. `handedKept_refutes`: it fails
`AcceptedOnly.OnlySignOffsName` on `C5Witness.busyAt2` with a start naming place 7. `handedKept_copy_meets` is the
control.
-/

namespace Workflow.Faults.AcceptedUnnamed

open SignOffRules SettlePasses AcceptedOnly

/-- Today's sign-off pass: it moves as the copy moves, and no start it owes names an accepted place. -/
def signOffsUnnamed (st : Stepping) : Stepping :=
  { settleSignOffs st with effects := (settleSignOffs st).effects.map unaccepted }

/-- Today's attestation settle: its move out of the acceptance names no accepted place. -/
def attestationsUnnamed (st : Stepping) : Stepping :=
  { settleAttestations st with effects := (settleAttestations st).effects.map unaccepted }

theorem signOffs_differs :
    ((settleSignOffs signedAt).effects.getD 0 default).kind = EffectOweTask ∧
    ((settleSignOffs signedAt).effects.getD 0 default).owe.accepted = 2 ∧
    ((signOffsUnnamed signedAt).effects.getD 0 default).owe.accepted = 0 ∧
    (signOffsUnnamed signedAt).effects ≠ (settleSignOffs signedAt).effects := by
  decide +kernel

theorem signOffs_refutes : ¬ SignOffsFor signOffsUnnamed :=
  refutes_of_differs signedAt (by decide) fun h => signOffs_differs.2.2.2 (congrArg Stepping.effects h)

theorem signOffs_copy_meets : SignOffsFor settleSignOffs := signOffsFor_copy

/-- `AcceptedPlaceCases.attesting` as the settle of the attestations reaches it at 300. -/
def attestingAt : Stepping := { s := AcceptedPlaceCases.attesting, effects := [], «at» := 300 }

theorem attestations_differs :
    ((settleAttestations attestingAt).effects.getD 0 default).kind = EffectOweTask ∧
    ((settleAttestations attestingAt).effects.getD 0 default).owe.accepted = 2 ∧
    ((attestationsUnnamed attestingAt).effects.getD 0 default).owe.accepted = 0 ∧
    (attestationsUnnamed attestingAt).effects ≠ (settleAttestations attestingAt).effects := by
  decide +kernel

theorem attestations_refutes :
    ¬ ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsSettled st (attestationsUnnamed st) := by
  intro h
  have he := SettleDetermined.settled_is_the_copy (by decide) (h attestingAt (by decide))
  exact attestations_differs.2.2.2 (congrArg Stepping.effects he)

theorem attestations_copy_meets :
    ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsSettled st (settleAttestations st) :=
  fun st hN => Acceptance.Settle.copy_settled st hN

/-- The copy's `step`, but the `await_agent` an `AwaitAgent` answers names the place its handed start names. -/
def stepHandedKept (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then
    ((step s e).1, (step s e).2.map fun f =>
      if f.kind == EffectAwaitAgent then { f with owe.accepted := e.agentStart.accepted } else f)
  else step s e

theorem handedKept_differs :
    let f := (stepHandedKept C5Witness.busyAt2 (NewAwaitAgent 300 AcceptedPlaceCases.namedStart)).2.getD 0 default
    f ∈ (stepHandedKept C5Witness.busyAt2 (NewAwaitAgent 300 AcceptedPlaceCases.namedStart)).2 ∧
      f.kind = EffectAwaitAgent ∧ f.owe.accepted = 7 ∧
      ∀ T ∈ C5Witness.busyAt2.tasks, T.id = f.owe.task → (stepAt T (f.owe.accepted + 1)).1.phase ≠ Accepting := by
  decide +kernel

theorem handedKept_refutes : ¬ OnlySignOffsName stepHandedKept := by
  intro h
  obtain ⟨hm, hk, ha, hn⟩ := handedKept_differs
  obtain ⟨-, T, hT, hid, hph⟩ := h _ _ (by decide) _ hm (Or.inr (Or.inr hk)) (by rw [ha]; decide)
  exact hn T hT hid hph

theorem handedKept_copy_meets : OnlySignOffsName step := only_signOffs_name

/-- info: 'Workflow.Faults.AcceptedUnnamed.signOffs_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_differs
/-- info: 'Workflow.Faults.AcceptedUnnamed.signOffs_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_refutes
/--
info: 'Workflow.Faults.AcceptedUnnamed.signOffs_copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffs_copy_meets
/--
info: 'Workflow.Faults.AcceptedUnnamed.attestations_differs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestations_differs
/--
info: 'Workflow.Faults.AcceptedUnnamed.attestations_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestations_refutes
/--
info: 'Workflow.Faults.AcceptedUnnamed.attestations_copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestations_copy_meets
/--
info: 'Workflow.Faults.AcceptedUnnamed.handedKept_differs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms handedKept_differs
/--
info: 'Workflow.Faults.AcceptedUnnamed.handedKept_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms handedKept_refutes
/--
info: 'Workflow.Faults.AcceptedUnnamed.handedKept_copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms handedKept_copy_meets

end Workflow.Faults.AcceptedUnnamed
