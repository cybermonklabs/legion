import Cores.ProgressLine.Workflow.ProgressPullKeptStep

namespace ProgressLine
open _root_.Workflow

/-!
# The engine's review functions keep the walk `KeepsPQ` (INFRA-6532)

The review handler (`reviewHandler`, `ReviewHandler.lean`) and the round's settle (`Progress.roundSettle`) write only
reviewer rows, evidence, linked pull requests and notices, and settle the round through the engine's moves
(`engineSettleReview`): a move writes its task at its next place and enters it (`engineEnter`), which writes the step's
row afresh, so a task that comes to its merge has no completed merger row there. `reviewHandler_mergerKept`,
`roundSettle_mergerKept`: each keeps `MergerKept` from a state that keeps `PullKept`.
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress PullKeptWalk

section
variable {a x : Stepping} {ex : List String}

theorem KeepsPQ.engineTell {e : Effect} (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.engineTell x e) ex := by sorry

theorem KeepsPQ.keepCore {b : Stepping} (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.keepCore b x) ex := by sorry

theorem KeepsPQ.arrived (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.arrived x) ex := by sorry

theorem KeepsPQ.seeReview {v : ReviewFact} (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.seeReview x v) ex := by sorry

theorem KeepsPQ.engineWait {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.engineWait x ti) ex := by sorry

/-- The step a task stands at where it stands at no step is the default one, which is no merge. -/
theorem stepAt_fst_of_not {t : Task} {p : Int64} {step : LineStep} (h : stepAt t p = (step, false)) :
    step = default := by sorry

/-- The engine's entry of a task the walk moved, from a stepping whose every task of the moved id is the task at the
entered index: its row written afresh (`KeepsPQ.rowsIf`), and at a merge it takes on its move, its task verifying. -/
theorem KeepsPQ.engineEnterAt {ti : Nat} {e : String} (h : KeepsPQ a x (e :: ex))
    (hT : ∀ u ∈ x.s.tasks, u.id = e → u = x.s.tasks.getD ti default) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineEnter x ti) ex := by sorry

/-- The engine's entry of a task a move wrote at its index (`engineMoveOn`, `engineReturnWork`,
`engineReturnAttested`): where the index stands in the tasks, every task of the written id is the written one, so the
entry writes its row afresh; past the tasks the write changes nothing and the entry finds no step. -/
theorem KeepsPQ.engineEnter {ti : Nat} {T : Task} (h : KeepsPQ a x ex) (hT : TaskPN a.s ti T)
    (hid : T.id = (x.s.tasks.getD ti default).id) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineEnter (_root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask x.s.tasks ti T }) ti) ex := by sorry

theorem KeepsPQ.engineTellStuckMergeState {t : Task} {row : Row} {r : Round} {said : String} (h : KeepsPQ a x ex)
    (hrow : RowHeld a x row) : KeepsPQ a (_root_.ProgressLine.Workflow.engineTellStuckMergeState x t row r said) ex := by sorry

theorem KeepsPQ.engineStuckRound {t : Task} {row : Row} {before r : Round} {answered : Bool} {said : String}
    (h : KeepsPQ a x ex) (hrow : RowHeld a x row) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineStuckRound x t row before r answered said) ex := by sorry

theorem KeepsPQ.engineRejectionReturnsWork {t : Task} {row : Row} {failed : List String} {other : Nat}
    (h : KeepsPQ a x ex) : KeepsPQP a ex (_root_.ProgressLine.Workflow.engineRejectionReturnsWork x t row failed other) := by sorry

theorem KeepsPQ.engineRejectedAttestation {t : Task} {row : Row} {other : Nat} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (_root_.ProgressLine.Workflow.engineRejectedAttestation x t row other) := by sorry

theorem KeepsPQ.engineFinishPass (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.engineFinishPass x) ex := by sorry

theorem KeepsPQ.engineFinishRounds : ∀ (n : Nat) {x : Stepping}, KeepsPQ a x ex →
    KeepsPQ a (_root_.ProgressLine.Workflow.engineFinishRounds n x) ex
  := by sorry

theorem KeepsPQ.engineFinishAttested (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.engineFinishAttested x) ex := by sorry

theorem KeepsPQ.engineMergeAttested {ti : Nat} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (_root_.ProgressLine.Workflow.engineMergeAttested x ti) := by sorry

/-- A rejoined task stands at its first attesting step, on its line. -/
theorem phaseAt_rejoined (t : Task) :
    phaseAt (SettleAttest.Rejoined t) = (stepAt t (firstAttesting t)).1.phase := by sorry

/-- The rejoin of an attester whose own work is on main writes its task running at its first attesting step, which
is no merge (`phase_firstAttesting`), or the wait for its attestation. -/
theorem KeepsPQ.engineRejoinAttester {ti : Nat} (h : KeepsPQ a x ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineRejoinAttester x ti) ex := by sorry

end

/-! ### The engine's moves, which may err (`Option`) -/

/-- The walk's invariant as a predicate of the stepping, for `PassedNoMerge.Opt`. -/
def KeepsPQO (a : Stepping) (ex : List String) (y : Stepping) : Prop := KeepsPQ a y ex

/-- The walk of an engine move that may err, for `KeepsPQ`: its branches, its errors, its binds of the engine's moves
(each named lemma gives the invariant of the move's result), and the steppings it returns. -/
syntax "opt_kq" ("[" term,* "]")? : tactic

macro_rules
  | `(tactic| opt_kq) => `(tactic| opt_kq [])
  | `(tactic| opt_kq [$ls,*]) => do
    let binds ← ls.getElems.mapM fun l => `(tacticSeq| refine PassedNoMerge.opt_bind_same ($l ?_) fun _ _ => ?_)
    let directs ← ls.getElems.mapM fun l => `(tacticSeq| refine $l ?_)
    `(tactic| (
      repeat' (first
        | exact PassedNoMerge.opt_failure
        | exact PassedNoMerge.opt_failure_bind
        | with_reducible apply PassedNoMerge.opt_ite
        | with_reducible apply PassedNoMerge.opt_pure
        | first | fail "no bind" $[| $binds]*
        | first | fail "no move" $[| $directs]*
        | split)
      all_goals (try dsimp only [ForInStep.value, KeepsPQO])
      all_goals (repeat' kq_step)))

section
variable {a x : Stepping} {ex : List String}

/-- The engine's gate in an `Option` walk, where `engineMoveOn` reads its pure result (`some`). -/
theorem optKq_gate_bind {ti : Nat} {k : Bool × Stepping → Option Stepping} (h : KeepsPQ a x ex)
    (hk : ∀ p : Bool × Stepping, KeepsPQ a p.2 ex → PassedNoMerge.Opt (KeepsPQO a ex) (k p)) :
    PassedNoMerge.Opt (KeepsPQO a ex) (some (_root_.ProgressLine.Workflow.engineMergeAttested x ti) >>= k) := by sorry

/-- The task `engineMoveOn` writes past its line: done or verifying (`doneState`), its wait ended. -/
abbrev movedDone (x : Stepping) (L : List Task) (ti : Nat) : Task :=
  { L.getD ti default with state := doneState { x.s with tasks := L } (L.getD ti default), wait := "" }

/-- The task `engineMoveOn` writes at its next place, its wait ended. -/
abbrev movedNext (L : List Task) (ti : Nat) : Task :=
  { L.getD ti default with «at» := (L.getD ti default).«at» + 1, wait := "" }

/-- `engineMoveOn`'s move past the task's line, from the tasks `L` of a stepping the walk reaches: no task it writes
runs. -/
theorem KeepsPQ.moveDone {L : List Task} {ti : Nat} (h : KeepsPQ a { x with s.tasks := L } ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask L ti (movedDone x L ti) }) ex := by sorry

/-- `engineMoveOn`'s move to the task's next place, entered (`KeepsPQ.engineEnter`). -/
theorem KeepsPQ.moveNext {L : List Task} {ti : Nat} (h : KeepsPQ a { x with s.tasks := L } ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineEnter (_root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask L ti (movedNext L ti) }) ti) ex := by sorry

set_option maxHeartbeats 2000000 in
/-- The engine's move on: its head recorded, its gate, and the move past its line (`doneState`) or to its next place,
entered (`KeepsPQ.engineEnter`). -/
theorem KeepsPQ.engineMoveOn {ti : Nat} {row : Row} (h : KeepsPQ a x ex) :
    PassedNoMerge.Opt (KeepsPQO a ex) (_root_.ProgressLine.Workflow.engineMoveOn x ti row) := by sorry

theorem KeepsPQ.engineReturnAttested {ti : Nat} {row : Row} (h : KeepsPQ a x ex) :
    PassedNoMerge.Opt (KeepsPQO a ex) (_root_.ProgressLine.Workflow.engineReturnAttested x ti row) := by sorry

theorem KeepsPQ.engineReturnWork {ti : Nat} {row : Row} (h : KeepsPQ a x ex) :
    PassedNoMerge.Opt (KeepsPQO a ex) (_root_.ProgressLine.Workflow.engineReturnWork x ti row) := by sorry

/-- The engine's settle of a review round: its rejection and approval write evidence alone, then the return or the
move keeps the walk; a stuck round writes the reviewer's row it reads (`RowHeld`). -/
theorem KeepsPQ.engineSettleReview {ti : Nat} {row : Row} {before : Round} {said : String} {answered : Bool}
    (h : KeepsPQ a x ex) (hrow : RowHeld a x row) :
    PassedNoMerge.Opt (KeepsPQO a ex) (_root_.ProgressLine.Workflow.engineSettleReview x ti row before said answered) := by sorry

/-- A row of no merger's role is read as the walk reads every row. -/
theorem rowHeld_of_role {row : Row} (h : row.role ≠ Merger) : RowHeld a x row := by sorry

end

/-- The walk's end keeps `MergerKept`: where the start's own pull request has no state, no task is `MergerDone`. -/
theorem mergerKept_of_keeps {a X : Stepping} (h : KeepsPQ a X []) : MergerKept X.s := by sorry

/-! ### The walk of an event's output (`KeepsPQR`), as `kp_step` walks `KeepsPNR` -/

section
variable {a : Stepping}
open PullKeptStep

theorem kqR_ite {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KeepsPQR a x)
    (hy : KeepsPQR a y) : KeepsPQR a (if c then x else y) := by sorry

theorem kqR_bind {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KeepsPQ a m [])
    (hk : ∀ y, KeepsPQ a y [] → KeepsPQR a (k y)) : KeepsPQR a (m >>= k : Id (State × List Effect)) := by sorry

theorem kqR_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : KeepsPQ a (Id.run m).1 []) (hk : ∀ y : Stepping × β, KeepsPQ a y.1 [] → KeepsPQR a (k y)) :
    KeepsPQR a (m >>= k : Id (State × List Effect)) := by sorry

theorem kqR_run {x : Id (State × List Effect)} (h : KeepsPQR a x) : KeepsPQR a (Id.run x) := by sorry

theorem kqR_pure {p : State × List Effect} (h : KeepsPQR a p) :
    KeepsPQR a (Pure.pure p : Id (State × List Effect)) := by sorry

end

open Lean Elab Tactic Meta in
/-- One step of the walk of an event's output (`KeepsPQR`) by the head of the output, as `kp_step` walks `KeepsPNR`;
else one step of `kq_step`. -/
elab "kqR_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  unless tgt.getAppFn.constName? == some ``_root_.ProgressLine.Workflow.PullKeptStep.KeepsPQR do
    evalTactic (← `(tactic| kq_step))
    return
  let x := tgt.appArg!.consumeMData
  if x.isLet then
    -- Keep `{ s, … }.s.tasks` as it stands, so a record update of the stepping names it (`kq_step`'s lemmas read the
    -- written stepping off the update's fields).
    evalTactic (← `(tactic| dsimp (config := { proj := false }) only))
    return
  let env ← getEnv
  let hd := x.getAppFn.constName?
  if hd == some ``ite then
    evalTactic (← `(tactic| first | apply kqR_ite | split))
  else if hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
    evalTactic (← `(tactic| split))
  else if hd == some ``Bind.bind then
    evalTactic (← `(tactic| first | apply kqR_bind | apply kqR_bind_fst))
  else if hd == some ``Id.run then
    evalTactic (← `(tactic| apply kqR_run))
  else if hd == some ``Pure.pure then
    evalTactic (← `(tactic| apply kqR_pure))
  else if hd == some ``Prod.mk then
    evalTactic (← `(tactic| first | apply PullKeptStep.kqR_mk | apply PullKeptStep.kqR_state))
  else
    evalTactic (← `(tactic| dsimp (config := { proj := false }) only))

namespace PullKeptEngine

open PullKeptStep

set_option maxHeartbeats 4000000 in
/-- **The review handler keeps `MergerKept`**: it writes the reviewer's row (no merger's), the linked pull requests and
its notices, and settles the round through the engine's moves. -/
theorem reviewHandler_mergerKept (s : State) (at_ : Core.Time) (v : ReviewFact) (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) : MergerKept (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 := by sorry

set_option maxHeartbeats 1000000 in
/-- **The round's settle keeps `MergerKept`**: it settles the round of the reviewer's row through the engine's moves. -/
theorem roundSettle_mergerKept (s : State) (at_ : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup) :
    MergerKept (Progress.roundSettle s at_ task before said answered).1 := by sorry

end PullKeptEngine

end Workflow



end ProgressLine
