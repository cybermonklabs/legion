import Cores.Acceptance.Settle.Common

/-!
# A settle that moves a task the rule leaves waiting meets `settle_moves` and `settle_passes`

doc.go:652: only "each task whose join is ready (each input it joins passed at a recorded head) is settled";
doc.go:659-660: a task waiting at reviewing moves "only on an approval of its pull request's head". `AttestRule`
(SettleAttest.lean:1092-1097) states what must happen to a task its clauses name and nothing about any other task,
and the frame (SettleAttest.lean:1196-1199) lets a task that waited for attestation become anything once an
`end_step` names it.

`notReadyCase`: `x` waits for attestation and needs `z`, which still runs, so `x`'s join is not ready and the copy
leaves it waiting. `notReadyOut` moves it on (passed, as the copy moves `soloCase`'s task) with an `end_step`.
`reviewCase`: `r` waits for attestation at reviewing on a completed review approving head `old`, its pull request at
`p`; the copy leaves it waiting. `reviewOut` moves it on with an `end_step`.
-/

namespace Workflow.Acceptance.Settle.StayMoved

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def notReadyCase : Stepping :=
  { soloCase with s.tasks := [{ dupTask with wait := WaitAttestation, needs := ["z"] }, { dupTask with id := "z" }] }

def endOf (id : String) (place : Int64) (role : String) : Effect :=
  { (default : Effect) with
    kind := EffectEndStep,
    step := { (default : StepRecord) with task := id, place := place, role := role, result := ResultPassed } }

def notReadyOut : Stepping :=
  { notReadyCase with
    s.tasks := [{ notReadyCase.s.tasks.getD 0 default with state := TaskPassed, wait := "" },
                notReadyCase.s.tasks.getD 1 default],
    effects := [endOf "x" 1 Implementer] }

theorem notReady_facts :
    ¬ JoinReady notReadyCase.s (notReadyCase.s.tasks.getD 0 default) ∧
    ¬ SettleAttest.MovesOn notReadyCase.s (notReadyCase.s.tasks.getD 0 default) ∧
    (settleAttestations notReadyCase).s.tasks = notReadyCase.s.tasks ∧
    (settleAttestations notReadyCase).effects = [] ∧
    ((settleAttestations soloCase).s.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

theorem notReadyOut_settled : AttestationsSettled notReadyCase notReadyOut :=
  settled_of notReadyCase notReadyOut notReadyOut.effects (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem notReadyOut_moves : SettleMovesFor (patched notReadyCase notReadyOut) := patched_moves notReadyOut_settled

theorem notReadyOut_passes : SettlePassesFor (settleWith (patched notReadyCase notReadyOut)) :=
  patched_passes notReadyOut_settled

def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer }

def reviewCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [{ (default : Task) with
        id := "r", «at» := 2, state := TaskRunning, wait := WaitAttestation, pullHead := "p",
        line := [dupStep, reviewStep] }],
      rows := [{ (default : Row) with
        task := "r", place := 2, role := Reviewer, completed := 1,
        decision := { (default : ReviewDecision) with state := DecisionApproved, head := "old" } }] },
    effects := [], «at» := 0 }

def reviewOut : Stepping :=
  { reviewCase with
    s.tasks := [{ reviewCase.s.tasks.getD 0 default with state := TaskPassed, wait := "" }],
    effects := [endOf "r" 2 Reviewer] }

theorem review_facts :
    WaitsSettled reviewCase.s (reviewCase.s.tasks.getD 0 default) ∧
    ¬ ReviewLets reviewCase.s (reviewCase.s.tasks.getD 0 default) ∧
    (settleAttestations reviewCase).s.tasks = reviewCase.s.tasks ∧
    (settleAttestations reviewCase).effects = [] := by
  decide +kernel

theorem reviewOut_settled : AttestationsSettled reviewCase reviewOut :=
  settled_of reviewCase reviewOut reviewOut.effects (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem reviewOut_moves : SettleMovesFor (patched reviewCase reviewOut) := patched_moves reviewOut_settled

theorem reviewOut_passes : SettlePassesFor (settleWith (patched reviewCase reviewOut)) :=
  patched_passes reviewOut_settled

#print axioms notReady_facts
#print axioms notReadyOut_settled
#print axioms notReadyOut_moves
#print axioms notReadyOut_passes
#print axioms review_facts
#print axioms reviewOut_settled
#print axioms reviewOut_moves
#print axioms reviewOut_passes

end Workflow.Acceptance.Settle.StayMoved
