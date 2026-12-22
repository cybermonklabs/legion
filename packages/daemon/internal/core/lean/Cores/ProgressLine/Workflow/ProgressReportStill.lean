import Cores.ProgressLine.Workflow.C5Reach

namespace ProgressLine
open _root_.Workflow

/-!
# A taken report that moves no task

`C5Reach.report_takenAt` gives every taken report's output as a stepping `ReachAt` reaches, settled; `ReachAt` admits a
move of the report's own task but does not say in which branch. A move needs its task running at a step. Here: where
the report is not of its task's current run (`¬ Current`), or its task does not run at a step (`¬ Moves`), the report
moves nothing: its output is a stepping `Still` reaches (what rule 17 does before a move, then quiet effects),
settled (`report_still`).
-/

namespace Workflow.ProgressReport

open Workflow C5Reach

set_option linter.unusedSimpArgs false

/-- The report's own task runs at a step: the one case a taken report moves it. -/
def Moves (s : State) (r : Report) : Prop :=
  (Case.task s r).state = TaskRunning ∧ (stepAt (Case.task s r) (Case.task s r).«at»).2 = true

instance (s : State) (r : Report) : Decidable (Moves s r) := by unfold Moves; infer_instance

/-- What rule 17 does with a taken report that moves no task. -/
inductive Still (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : Pre s t r st → Still s t r st
  | plain {st : Stepping} (f : Effect) : Quiet f → Still s t r st → Still s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : Still s t r a → Still s t r b → Still s t r (if p then a else b)

/-- The output of a taken report that moves no task. -/
def FinishesStill (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, Still s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem finishesStill_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : FinishesStill s t r a.run) (hb : FinishesStill s t r b.run) :
    FinishesStill s t r (if p then a else b).run := by sorry

theorem finishesStill_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Still s t r st) :
    FinishesStill s t r (pure (report.settleStep st) : Id (State × List Effect)).run := by sorry

theorem finishesStill_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Still s t r st) :
    FinishesStill s t r (report.settleStep st) := by sorry

theorem Still.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : Still s t r st) (hq : Quiet f) : Still s t r (emit st f).2 := by sorry

open Lean Elab Tactic Meta in
/-- One step of `Still` by the head of the stepping the goal names; a goal of `Pre` goes to `reach_at_step`. -/
elab "still_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  unless tgt.getAppFn.constName? == some ``_root_.ProgressLine.Workflow.ProgressReport.Still do
    evalTactic (← `(tactic| reach_at_step))
    return
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let ctor ← (match n with
    | some ``ite => `(tactic| apply Still.ite)
    | some ``Prod.snd => do
      let inner := match x with
        | .proj _ _ e => e
        | _ => x.appArg!
      let f ← Term.exprToSyntax inner.appArg!
      `(tactic| refine Still.plain' (f := $f) ?_ (quiet_of rfl))
    | some ``Workflow.moveOn => throwError "still_step: a move"
    | some ``Workflow.returnWork => throwError "still_step: a move"
    | some ``Workflow.settleRound => throwError "still_step: a move"
    | _ => `(tactic| apply Still.pre) : TacticM (TSyntax `tactic))
  evalTactic ctor

/-- A task that does not run at a step, and has not passed, stands at no phase a report moves. -/
theorem standing_still {T : Task} (hp : T.state ≠ TaskPassed)
    (hm : ¬ (T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true)) :
    (standing T == Planning) = false ∧ (standing T == Retro) = false ∧ (standing T == Implementing) = false ∧
      (standing T == Testing) = false ∧ (standing T == StepPhase) = false ∧ (standing T == Reviewing) = false := by sorry

set_option maxHeartbeats 1000000 in
/-- A taken report that is not of its task's current run moves no task. -/
theorem report_still_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    FinishesStill s t r (report s t r) := by sorry

set_option maxHeartbeats 1000000 in
/-- A taken report of its task's current run, its task running at no step, moves no task. -/
theorem report_still_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r)
    (hM : ¬ Moves s r) : FinishesStill s t r (report s t r) := by sorry

/-- **A taken report that is not of its task's current run, or whose task runs at no step, moves no task.** -/
theorem report_still {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hm : ¬ (Current s r ∧ Moves s r)) :
    FinishesStill s t r (report s t r) := by sorry

end Workflow.ProgressReport

end ProgressLine
