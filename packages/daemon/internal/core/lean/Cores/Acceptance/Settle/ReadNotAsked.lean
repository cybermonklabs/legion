import Cores.Acceptance.Settle.Common

/-!
# A settle that never asks the ancestry read a passed task waits for is no settle

The copy's `finishAttested` (Go `attest.go:890-894`, Lean `Attest.lean:609-613`) asks, for each passed task whose needs
are done and whose own head no read proves yet, the ancestry read its attestation waits for (read_attestations,
doc.go "Effects" and "The merge's gate opens"). At `e6eeae09` `AttestRule` said nothing of a passed task whose
attestation is not complete, so the identity met `AttestationsSettled`. `AttestRule`'s last clause now states the ask
(`ReadDue`, `AsksRead`).

`readCase` is `DoneUnattested.incompleteCase`'s shape with a run of `x` at its place: the copy emits one
read_attestations (`read_inputs`) for `x` (`read_facts`, the control). `identity_is_not_a_settle` states that the
identity, which emits nothing, fails the rule.
-/

namespace Workflow.Acceptance.Settle.ReadNotAsked

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def readCase : Stepping :=
  { completeCase with
    s.tasks := [{ (default : Task) with
      id := "x", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "h", joinedHead := "h" }],
    s.runs := [{ (default : Run) with task := "x", place := 1, role := Implementer, entry := 1 }] }

theorem read_facts :
    ¬ AttestationComplete readCase.s (readCase.s.tasks.getD 0 default) ∧
    (settleAttestations readCase).s.tasks = readCase.s.tasks ∧
    (settleAttestations readCase).effects.map (·.kind) = [EffectReadInputs] ∧
    ((settleAttestations readCase).effects.getD 0 default).inputs.task = "x" := by
  decide +kernel

theorem not_unasked (m : List Effect) (hm : m = [])
    (h : AttestRule readCase 0 (readCase.s.tasks.getD 0 default) m) : False := by
  unfold AttestRule at h
  obtain ⟨-, -, -, -, -, h6, -⟩ := h
  obtain ⟨f, hf, -⟩ := h6 (by decide) (by decide +kernel)
  subst hm
  simp [readCase, completeCase] at hf

/-- The identity fails the rule of `x`, so the first pass of a `Settle` and `settle_moves`' statement with it. -/
theorem identity_is_not_a_settle :
    ¬ AttestationsSettled readCase readCase ∧ ¬ SettleMovesFor (patched readCase readCase) := by
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, hm, -, hr⟩
    have hm' : m = [] := by simpa using hm
    exact not_unasked m hm' ((hr rfl rfl rfl).1 0 (by decide))
  · have hb := h readCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, hm, -, hr⟩ := hb
    have hm' : m = [] := by simpa using hm
    exact not_unasked m hm' ((hr rfl rfl rfl).1 0 (by decide))

/--
info: 'Workflow.Acceptance.Settle.ReadNotAsked.identity_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms identity_is_not_a_settle

end Workflow.Acceptance.Settle.ReadNotAsked
