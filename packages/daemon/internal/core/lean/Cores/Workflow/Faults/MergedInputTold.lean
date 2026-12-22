import Cores.Workflow.Main9982Rules
import Cores.Workflow.Witnesses.Main9982

/-!
# MergedInputTold: the tasks that need merged work are told it failed

Main's merged #9982 (22fa0ba1, `workflow/attestation.go:427-436`, `returnable`; its test at `attestation_test.go:1389`,
D told nothing at `:1424-1428`): nobody is told that merged work failed, and the tasks that need such an input hear no
"failed" head of it. The copy before told the input head for every failed input (`oldReturnAttested`). On `revokeCase`
(the comparison's probe P1: the integration task `t` fails `a` and `c`, both done, `a`'s own pull request merged to
main, and `d`, which implements and needs `a`, runs) the plant tells `d` that `a` failed.

`refutes` reads `TellsOffMain` (`Main9982Rules.revoke_tells_off_main`); `control`: the revoke's case holds, the copy's
revoke tells nobody, and the plant's tells `d`.
-/

namespace Workflow.Faults.MergedInputTold

open Workflow Workflow.Main9982Rules Workflow.Witnesses.Main9982

/-- The copy's `returnAttested` before main's 22fa0ba1: every failed input's head told to the tasks that need it; the
rest as the merged copy (a return that carries no report gives each failed input the return's `reason` as its review
words, c2101c3a; while a task verifies, the inputs are held where they stand, main's 9b985062). -/
def oldReturnAttested (st : Stepping) (ti : Nat) (carried : Handoff) (reason : String) : Bool × Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t t.«at»).length == 0 then
    return (false, st)
  let role := (stepAt t t.«at»).1.role
  let row := rowAt st.s.rows t.id t.«at» role
  let (entry, _) := entryRun st.s.runs t.id t.«at» role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length == 0 then
    return (false, st)
  let verifies := aTaskVerifies st.s.tasks
  st := waitAttestation st ti
  for id in failed do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  let reviewBody := if carried == (default : Handoff) then reason else row.decision.body
  st := if verifies then holdInputs st failed else returnInputs st failed { (default : FailedInput) with
    task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody } carried
  return (true, st)

/-- `t`'s failed attestation of `input` at its tester, of entry 1 and join attempt 1, read at `t1`. -/
def failedBy (input source : String) : Attestation :=
  { (default : Attestation) with
    task := input, attester := "t", position := 1, entry := 1, attempt := 1, sourceHead := source, readHead := "t1",
    verdict := VerdictFail }

/-- P1's state as the revoke reads it: `t`'s tester has failed `a` and `c`; `a`'s own pull request merged to main. -/
def revokeCase : Stepping :=
  { s := { integration PullRequestMerged with evidence := [failedBy "a" "a1", failedBy "c" "c1"] },
    effects := [], «at» := 200 }

/-- The control: the revoke's case holds at `t` (index 3); the copy's revoke tells nobody; the plant's tells `d`. -/
theorem control :
    revokeCase.s.attests = true ∧ implements (revokeCase.s.tasks.getD 3 default) = false ∧
    attestedInputs revokeCase.s (revokeCase.s.tasks.getD 3 default) (revokeCase.s.tasks.getD 3 default).«at» ≠ [] ∧
    failedFor revokeCase 3 ≠ [] ∧
    (returnAttested revokeCase 3 default "").2.effects.any (fun f => f.kind == EffectTell) = false ∧
    (oldReturnAttested revokeCase 3 default "").2.effects.any
      (fun f => f.kind == EffectTell && f.tell.task == "d") = true := by
  decide +kernel

/-- `revoke_tells_off_main` refuses the plant. -/
theorem refutes : ¬ TellsOffMain oldReturnAttested := by
  intro h
  obtain ⟨ha, himp, hin, hf, hc, ho⟩ := control
  have hv : aTaskVerifies revokeCase.s.tasks = false := by decide +kernel
  have he : (oldReturnAttested revokeCase 3 default "").2 = (returnAttested revokeCase 3 default "").2 :=
    (h revokeCase 3 default "" ha himp hin hf hv).trans
      (revoke_tells_off_main revokeCase 3 default "" ha himp hin hf hv).symm
  rw [he] at ho
  have : (returnAttested revokeCase 3 default "").2.effects.any (fun f => f.kind == EffectTell) = true := by
    obtain ⟨f, hm, hk⟩ := List.any_eq_true.mp ho
    simp only [Bool.and_eq_true] at hk
    exact List.any_eq_true.mpr ⟨f, hm, hk.1⟩
  rw [hc] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.MergedInputTold.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergedInputTold.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergedInputTold
