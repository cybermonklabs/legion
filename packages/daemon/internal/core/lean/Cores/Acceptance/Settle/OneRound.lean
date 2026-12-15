import Cores.Acceptance.Settle.Common

/-!
# A settle that makes done only the tasks complete before it starts meets `settle_moves` and `settle_passes`

The copy's `finishAttested` (Go `attest.go:873-907`, Lean `Attest.lean:623-631`) makes done "until a round makes
none": a task whose attestation becomes complete once a task it needs is made done is made done in the same settle.
`AttestRule`'s first clause (SettleAttest.lean:1093) reads `AttestationComplete` in the settle's input only, so a task
complete only after another is made done is free (the frame lets it stay passed).

`chainCase`: `y` passed and complete; `x` passed, needs `y`, and is complete once `y` is done. The copy makes both
done; `oneRoundOut` (one round of `finishPass`) makes only `y` done.
-/

namespace Workflow.Acceptance.Settle.OneRound

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def chainCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with
          id := "y", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "hy",
          joinedHead := "hy", joinedInputs := [{ key := "head:y", head := "hy" }] },
        { (default : Task) with
          id := "x", needs := ["y"], line := [dupStep], «at» := 1, state := TaskPassed,
          passedHead := "hx", joinedHead := "hx",
          joinedInputs := [{ key := "head:x", head := "hx" }, { key := "y", head := "hy" }] }] },
    effects := [], «at» := 0 }

def oneRoundOut : Stepping :=
  { chainCase with
    s.tasks := [{ chainCase.s.tasks.getD 0 default with state := TaskDone, wait := "" }, chainCase.s.tasks.getD 1 default] }

theorem chain_facts :
    AttestationComplete chainCase.s (chainCase.s.tasks.getD 0 default) ∧
    ¬ AttestationComplete chainCase.s (chainCase.s.tasks.getD 1 default) ∧
    AttestationComplete oneRoundOut.s (oneRoundOut.s.tasks.getD 1 default) ∧
    (finishPass chainCase).s.tasks = oneRoundOut.s.tasks ∧ (finishPass chainCase).effects = [] ∧
    ((settleAttestations chainCase).s.tasks.getD 1 default).state = TaskDone ∧
    (oneRoundOut.s.tasks.getD 1 default).state = TaskPassed := by
  decide +kernel

theorem oneRoundOut_settled : AttestationsSettled chainCase oneRoundOut :=
  settled_of chainCase oneRoundOut [] (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem oneRoundOut_moves : SettleMovesFor (patched chainCase oneRoundOut) := patched_moves oneRoundOut_settled

theorem oneRoundOut_passes : SettlePassesFor (settleWith (patched chainCase oneRoundOut)) :=
  patched_passes oneRoundOut_settled

#print axioms chain_facts
#print axioms oneRoundOut_settled
#print axioms oneRoundOut_moves
#print axioms oneRoundOut_passes

end Workflow.Acceptance.Settle.OneRound
