import Cores.Workflow.VersionRules

/-!
# CarriedAttestListed: a tester attests a carried need its join never read

At rule (1)'s next change a need carried from the ended change whose work did not merge joins as nothing (`joinIds`).
Today's attested inputs (`attestedInputsBefore`, 3cfe2c74; `record.StoredPlan.AttestedInputs`,
`record/attestations.go:67-82` on main) still list it, so a tester the version adds waits for a pass on that need's empty
head, which no evidence can give (`attesterCovered` refuses an input at an empty passed head). LEGION's ruling (B) of
2026-12-19 07:25:55Z: the attested inputs use the join's predicate, so a carried unmerged need is no attested input.

- `AttestRule attFn`: an attesting step of a task that implements nothing attests no carried unmerged need.
- `attest_rule`: the copy's `attestedInputs` meets it (`VersionRules.attested_not_carried`).
- `plant_listed`: the probe's tester `t`, added by the version and needing `a` (carried, done at an empty head):
  today's attested inputs list `a`. `refutes`: `attest_rule`'s statement refuses the plant.
- `probe_green`: the copy's `t` attests nothing of `a`, and its coverage passes with no evidence.
- `control`: a tester needing a MERGED implementer still lists it, under both.
-/

namespace Workflow.Faults.CarriedAttestListed

open Workflow Workflow.VersionRules

/-- Ruling (B) over an attested-inputs function. -/
def AttestRule (attFn : State → Task → Int64 → List String) : Prop :=
  ∀ (s : State) (t : Task) (p : Int64) (id : String), implements t = false → id ∈ attFn s t p →
    (taskOf s.tasks id).1.endedUnmerged = false

/-- The copy's attested inputs meet ruling (B). -/
theorem attest_rule : AttestRule attestedInputs := fun s t p id hi h => attested_not_carried s t p id hi h

/-- The tester the version adds: a reviewing step that attests, needing `a`. -/
def tester : Task := { (default : Task) with id := "t", line := [reviewStep], needs := ["a"], state := TaskRunning }

/-- `a` carried from the ended change: done at an empty head, marked unmerged; and `a` merged at `h1`. -/
def aCarried : Task := { aEnded "" with state := TaskDone, endedUnmerged := true }
def aMergedDone : Task := { aMerged with state := TaskDone }

def carriedState : State := { (default : State) with attests := true, tasks := [aCarried, tester] }
def mergedState : State := { (default : State) with attests := true, tasks := [aMergedDone, tester] }

/-- **The plant lists the carried need**: today's attested inputs of `t` name `a`, carried unmerged at an empty head. -/
theorem plant_listed :
    attestedInputsBefore carriedState tester 1 = ["a"] ∧ (taskOf carriedState.tasks "a").1.endedUnmerged = true ∧
      (taskOf carriedState.tasks "a").1.passedHead = "" := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- `attest_rule`'s statement refuses the plant. -/
theorem refutes : ¬ AttestRule attestedInputsBefore := by
  intro h
  have := h carriedState tester 1 "a" (by decide +kernel) (by rw [plant_listed.1]; exact List.mem_singleton_self _)
  rw [plant_listed.2.1] at this
  exact Bool.noConfusion this

/-- **Green**: the copy's `t` attests nothing of `a`, its join is ready at the base, and its coverage passes with no
evidence. -/
theorem probe_green :
    attestedInputs carriedState tester 1 = [] ∧ joinInputs carriedState.tasks tester = ([], true) ∧
      attesterCovered carriedState tester = true := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- **Control**: a tester needing a merged implementer lists it under both. -/
theorem control :
    attestedInputs mergedState tester 1 = ["a"] ∧ attestedInputsBefore mergedState tester 1 = ["a"] := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Faults.CarriedAttestListed.attest_rule' depends on axioms: [propext] -/
#guard_msgs in #print axioms attest_rule
/-- info: 'Workflow.Faults.CarriedAttestListed.plant_listed' depends on axioms: [propext] -/
#guard_msgs in #print axioms plant_listed
/-- info: 'Workflow.Faults.CarriedAttestListed.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.CarriedAttestListed.probe_green' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms probe_green
/-- info: 'Workflow.Faults.CarriedAttestListed.control' depends on axioms: [propext] -/
#guard_msgs in #print axioms control

end Workflow.Faults.CarriedAttestListed
