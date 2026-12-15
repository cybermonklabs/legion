import Cores.Acceptance.Settle.Common

/-!
# A move on is stated as an `end_step` only: where the task goes, and the entry's effects, are free

doc.go:658-660: "Any other task that waits for attestation at a step whose work stands moves on, carrying its row's
report"; doc.go:553-557 (to move on): past the last place the task is done or passed, otherwise it stands at the next
place, which is entered (owe_task and its open, doc.go:613-614); either way notice (phase-finished) tells Owner.
`AttestRule`'s move clause (SettleAttest.lean:1096) asks only `EndsStep`: some `end_step` of the task in the added
effects. The frame (SettleAttest.lean:1196-1199) lets a task that waited for attestation be anything once such an
effect names it.

In `enterCase` task `x` waits for attestation at its implementing place before a testing place; the copy moves it to
place 2 and emits owe_task, open, the phase-finished notice and end_step. `stayOut` leaves `x` where it stood, still
waiting, and emits only the end_step; `stopOut` makes `x` stopped at place 9 with the same end_step. In `twoCase` both
tasks move; `firstOnlyOut` moves the first as the copy does and, of the second, emits only its end_step and leaves it
waiting. `junkOut` makes `completeCase`'s task done, as the rule says, and adds an open the copy never emits. Each
meets `AttestationsSettled`; each planted pass meets `settle_moves`' and `settle_passes`' statements for every input.
-/

namespace Workflow.Acceptance.Settle.MoveOnUnconstrained

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

/-- `x` waits for attestation at its implementing place 1; place 2 is a testing place with a row of its claim. -/
def enterCase : Stepping :=
  { s := { (default : State) with
      attests := true, issue := "L-1", owner := "L-1/architect",
      tasks := [
        { (default : Task) with
          id := "x", «at» := 1, state := TaskRunning, wait := WaitAttestation,
          line := [dupStep, { (default : LineStep) with phase := Testing, role := Tester }] }],
      rows := [{ (default : Row) with task := "x", place := 2, role := Tester, claim := "L-1/tester" }] },
    effects := [], «at» := 0 }

/-- The end_step the copy emits for `x`. -/
def copyEnd : List Effect := (settleAttestations enterCase).effects.filter (·.kind == EffectEndStep)

/-- The rule's move clause binds `x`, no gate is read, and the copy enters place 2 with owe_task, open, the
phase-finished notice and end_step. -/
theorem enter_facts :
    SettleAttest.MovesOn enterCase.s (enterCase.s.tasks.getD 0 default) ∧
    ¬ GateRead (enterCase.s.tasks.getD 0 default) ∧
    ((settleAttestations enterCase).s.tasks.getD 0 default).«at» = 2 ∧
    (settleAttestations enterCase).effects.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    copyEnd.length = 1 := by
  decide +kernel

/-- `x` left where it stood, still waiting for attestation, with only the end_step. -/
def stayOut : Stepping := { enterCase with effects := copyEnd }

theorem stayOut_settled : AttestationsSettled enterCase stayOut :=
  settled_of enterCase stayOut copyEnd (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem stayOut_moves : SettleMovesFor (patched enterCase stayOut) := patched_moves stayOut_settled

theorem stayOut_passes : SettlePassesFor (settleWith (patched enterCase stayOut)) := patched_passes stayOut_settled

/-- The planted `settle` leaves `x` at place 1 and opens nothing; the copy's moves it to place 2 and opens its
step. -/
theorem stayOut_settle_differs :
    ((settleWith (patched enterCase stayOut) enterCase.s enterCase.«at»).1.tasks.getD 0 default).«at» = 1 ∧
    (settleWith (patched enterCase stayOut) enterCase.s enterCase.«at»).2.any (·.kind == EffectOpen) = false ∧
    ((settle enterCase.s enterCase.«at»).1.tasks.getD 0 default).«at» = 2 ∧
    (settle enterCase.s enterCase.«at»).2.any (·.kind == EffectOpen) = true := by
  rw [settleWith_patched_at _ _ rfl]
  decide +kernel

/-- `x` stopped at place 9, with the end_step. -/
def stopOut : Stepping :=
  { enterCase with
    s.tasks := [{ enterCase.s.tasks.getD 0 default with state := TaskStopped, «at» := 9, wait := "" }],
    effects := copyEnd }

theorem stopOut_settled : AttestationsSettled enterCase stopOut :=
  settled_of enterCase stopOut copyEnd (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem stopOut_moves : SettleMovesFor (patched enterCase stopOut) := patched_moves stopOut_settled

/-- Two tasks waiting for attestation at their last place, each moved on by the rule. -/
def twoCase : Stepping :=
  { soloCase with
    s.tasks := [{ dupTask with wait := WaitAttestation }, { dupTask with id := "y", wait := WaitAttestation }] }

/-- The first task moved as the copy moves it; of the second, its end_step only, and it stays waiting. -/
def firstOnlyOut : Stepping :=
  { twoCase with
    s.tasks := [(settleAttestations twoCase).s.tasks.getD 0 default, twoCase.s.tasks.getD 1 default],
    effects := (settleAttestations twoCase).effects.filter (fun e => e.kind == EffectEndStep || e.notice.task != "y") }

theorem firstOnly_facts :
    SettleAttest.MovesOn twoCase.s (twoCase.s.tasks.getD 1 default) ∧
    ((settleAttestations twoCase).s.tasks.getD 1 default).state = TaskPassed ∧
    (firstOnlyOut.s.tasks.getD 1 default).wait = WaitAttestation ∧
    firstOnlyOut.effects.map (·.kind) = [EffectNotice, EffectEndStep, EffectEndStep] ∧
    (firstOnlyOut.effects.getD 0 default).notice.task = "x" := by
  decide +kernel

theorem firstOnlyOut_settled : AttestationsSettled twoCase firstOnlyOut :=
  settled_of twoCase firstOnlyOut firstOnlyOut.effects (SettleKeeps.Kept.refl _) rfl rfl rfl rfl
    (by decide +kernel) rfl (by decide +kernel) (by decide +kernel)

theorem firstOnlyOut_moves : SettleMovesFor (patched twoCase firstOnlyOut) := patched_moves firstOnlyOut_settled

/-- `completeCase`'s task made done, as the rule says, with an open of an obligation the copy never emits. -/
def junkOut : Stepping :=
  { completeCase with
    s.tasks := [{ completeCase.s.tasks.getD 0 default with state := TaskDone, wait := "" }],
    effects := [{ (default : Effect) with
      kind := EffectOpen, «open» := { (default : Core.Open) with subject := "L-9/ghost/1/tester/1" } }] }

theorem junk_facts : (settleAttestations completeCase).effects = [] := by decide +kernel

theorem junkOut_settled : AttestationsSettled completeCase junkOut :=
  settled_of completeCase junkOut junkOut.effects (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem junkOut_moves : SettleMovesFor (patched completeCase junkOut) := patched_moves junkOut_settled

theorem junkOut_passes : SettlePassesFor (settleWith (patched completeCase junkOut)) := patched_passes junkOut_settled

#print axioms enter_facts
#print axioms stayOut_settled
#print axioms stayOut_moves
#print axioms stayOut_passes
#print axioms stayOut_settle_differs
#print axioms stopOut_settled
#print axioms stopOut_moves
#print axioms firstOnly_facts
#print axioms firstOnlyOut_settled
#print axioms firstOnlyOut_moves
#print axioms junk_facts
#print axioms junkOut_settled
#print axioms junkOut_moves
#print axioms junkOut_passes

end Workflow.Acceptance.Settle.MoveOnUnconstrained
