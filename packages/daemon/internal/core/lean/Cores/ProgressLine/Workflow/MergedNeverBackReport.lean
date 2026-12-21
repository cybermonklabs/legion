import Cores.ProgressLine.Workflow.MergedNeverBack
import Cores.ProgressLine.Workflow.MergedNeverBackWalk

namespace ProgressLine
open _root_.Workflow

/-!
# The walk from each event's input

Every event of the copy's `step` but the hand-off of a start (`awaitAgent`, `MergedNeverBackStep.lean`, whose case
split reads `Proofs.lean`): its output is a stepping the walk (`MergedNeverBackWalk.lean`) reached from the input
(`MOut`). A taken report reaches its move through `MReach`, which keeps the branch it takes.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open MergedNeverBack

namespace MergedNeverBack

/-- What the statement reads of a step's output: a stepping whose state it is, which the walk reached from the
input with each task on main that the step's settle rejoined rejoined in the reference (`RejoinRef`, LEGION 2026-12-18
20:16Z). -/
def MOut (s : State) (out : State × List Effect) : Prop :=
  ∃ x : Stepping, ∃ r : List Task, out.1 = x.s ∧ RejoinRef s.tasks r ∧
    KeepsMerged { s := { s with tasks := r }, effects := [], «at» := 0 } x

theorem mout_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) : MOut s (s, E) := by sorry

theorem mout_keeps {s : State} {t : Core.Time} {X : Stepping} (h : KeepsMerged { s, effects := [], «at» := t } X) :
    MOut s (X.s, X.effects) := by sorry

/-- An output the walk reached from a reference with some tasks on main rejoined. -/
theorem mout_keepsR {s : State} {t : Core.Time} {X : Stepping} {r : List Task} (hr : RejoinRef s.tasks r)
    (h : KeepsMerged (withTasks { s, effects := [], «at» := t } r) X) : MOut s (X.s, X.effects) := by sorry

/-- An output whose state keeps the input's tasks. -/
theorem mout_state {s : State} (hN : (s.tasks.map (·.id)).Nodup) (S : State) (E : List Effect)
    (hS : S.tasks = s.tasks) : MOut s (S, E) := by sorry

/-- The task an agent's wait readies runs. -/
theorem agentWaitReady_running {s : State} {i : Nat} (h : agentWaitReady s i = true) :
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).state = TaskRunning := by sorry

theorem ready_of_guard {b c : Bool} (h : ¬ (b || !c) = true) : c = true := by sorry

/-- The reference does not hold the task an agent's wait readies on main and passed. -/
theorem low_of_ready {a y : Stepping} (hy : KeepsMerged a y) {i : Nat} (h : agentWaitReady y.s i = true) :
    Low a.s (taskIndex a.s.tasks (y.s.agentWaiters.getD i default).task).1 := by sorry

end MergedNeverBack

/-! ## The events that start or hold a running task, end runs, or close owed tasks -/

theorem mout_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : MOut s (agentAvailable s at_ g point) := by sorry

theorem mout_delivered (s : State) (e : Core.EffectID) (hN : (s.tasks.map (·.id)).Nodup) :
    MOut s ((closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).s,
      (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).effects) := by sorry

theorem mout_settleStart (s : State) (at_ : Core.Time) (starting : StartPlace) (hN : (s.tasks.map (·.id)).Nodup) :
    MOut s (settleStart s at_ starting) := by sorry

/-! ## A taken report: rule 17's writes, then at most one move of its own task, which runs at a step of its line -/

namespace MergedNeverBack

/-- A task that stands at a phase of a step stands at a place of its line (`Proofs.stepAt_ok_of_standing`, which this
module does not import). -/
theorem stepAt_ok_of_standing {T : Task} {X : Phase} (h : standing T = X) (hX : X ≠ Admitted) (hH : X ≠ Held)
    (hA : X ≠ AwaitingChildren) (hV : X ≠ Verifying) (hD : X ≠ Done) : (stepAt T T.«at»).2 = true := by sorry

/-- The report's task runs at a step of its line: what a move of it needs (`KeepsMerged.moveOn`). -/
def Moves (s : State) (r : Report) : Prop :=
  (Case.task s r).state = TaskRunning ∧ (stepAt (Case.task s r) (Case.task s r).«at»).2 = true

/-- `C5Reach.ReachAt` with what each move needs: the task runs at a step of its line, and a return names a task not on
main. -/
inductive MReach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : C5Reach.Pre s t r st → MReach s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : Moves s r → C5Reach.Pre s t r st →
      MReach s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) : Moves s r →
      onMain (Case.task s r) = false → C5Reach.Pre s t r st →
      MReach s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : Moves s r → C5Reach.Pre s t r st →
      MReach s t r (settleRound st (Case.index s r) row before at' c n w)
  | plain {st : Stepping} (f : Effect) : Quiet f → MReach s t r st → MReach s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : MReach s t r a → MReach s t r b →
      MReach s t r (if p then a else b)

/-- The output of a taken report: an `MReach` stepping, after the attestations settle. -/
def MFinishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, MReach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem mfinishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : p → MFinishes s t r a.run) (hb : ¬ p → MFinishes s t r b.run) :
    MFinishes s t r (if p then a else b).run := by sorry

theorem mfinishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : MReach s t r st) :
    MFinishes s t r (pure (report.settleStep st) : Id (State × List Effect)).run := by sorry

theorem mfinishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : MReach s t r st) :
    MFinishes s t r (report.settleStep st) := by sorry

theorem MReach.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : MReach s t r st) (hq : Quiet f) : MReach s t r (emit st f).2 := by sorry

/-- A task that stands at the phase of a step, and has not passed, runs at a step of its line. -/
theorem moves_of_standing {s : State} {r : Report} (hp : ((Case.task s r).state == TaskPassed) = false)
    (h : standing (Case.task s r) = Planning ∨ standing (Case.task s r) = Retro ∨
      standing (Case.task s r) = Implementing ∨ standing (Case.task s r) = Testing ∨
      standing (Case.task s r) = StepPhase ∨ standing (Case.task s r) = Reviewing) : Moves s r := by sorry

theorem mreach_ite {s : State} {t : Core.Time} {r : Report} {a b : Stepping} {p : Prop} [Decidable p]
    (ha : p → MReach s t r a) (hb : ¬ p → MReach s t r b) : MReach s t r (if p then a else b) := by sorry

open Lean Elab Tactic Meta in
/-- One step of `MReach` or `C5Reach.Pre` by the head of the stepping the goal names: `C5Reach.reach_at_step` with
`MReach`'s moves. -/
elab "mreach_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``_root_.ProgressLine.Workflow.C5Reach.Pre
  unless pre || tgt.getAppFn.constName? == some ``_root_.ProgressLine.Workflow.MergedNeverBack.MReach do
    throwError "mreach_step: no step for {tgt}"
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let plainStep : TacticM (TSyntax `tactic) := do
    let inner := match x with
      | .proj _ _ e => e
      | _ => x.appArg!
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine C5Reach.Pre.plain' (f := $f) ?_ (_root_.ProgressLine.Workflow.quiet_of rfl))
    else `(tactic| refine MReach.plain' (f := $f) ?_ (_root_.ProgressLine.Workflow.quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply C5Reach.Pre.ite)
    | some ``ite, false => `(tactic| refine mreach_ite (fun _ => ?_) (fun _ => ?_))
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply MReach.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply MReach.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply MReach.settleRound)
    | _, false => `(tactic| apply MReach.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply C5Reach.Pre.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply C5Reach.Pre.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply C5Reach.Pre.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply C5Reach.Pre.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply C5Reach.Pre.rows)
    | _, true => throwError "mreach_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

/-- The steps' phases a move reads. -/
def StepPhaseOf (p : Phase) : Prop :=
  p = Planning ∨ p = Retro ∨ p = Implementing ∨ p = Testing ∨ p = StepPhase ∨ p = Reviewing

instance (p : Phase) : Decidable (StepPhaseOf p) := by unfold StepPhaseOf; infer_instance

theorem moves_of_one {s : State} {r : Report} (hg : ((Case.task s r).state == TaskPassed) = false) {p : Phase}
    (h : (standing (Case.task s r) == p) = true) (hp : StepPhaseOf p) : Moves s r := by sorry

theorem moves_of_two {s : State} {r : Report} (hg : ((Case.task s r).state == TaskPassed) = false) {p q : Phase}
    (h : (standing (Case.task s r) == p || standing (Case.task s r) == q) = true) (hp : StepPhaseOf p)
    (hq : StepPhaseOf q) : Moves s r := by sorry

/-- A current failure of a task's own test or step that the copy takes names a task not on main: the fixed copy
refuses it otherwise (`ownOnMainFailure`, LEGION's rules of 2026-12-17 22:52Z and 2026-12-18 00:51Z). -/
theorem notMerged_of_fail {s : State} {r : Report} (hR : ¬ RefusedLater s r) (hC : Case.current s r = true)
    (hs : (standing (Case.task s r) == Testing || standing (Case.task s r) == StepPhase) = true)
    (hv : (r.verdict == VerdictFail) = true) : onMain (Case.task s r) = false := by sorry

set_option maxHeartbeats 1000000 in
/-- A taken report of the task's current run: an `MReach` stepping, settled. -/
theorem report_mfinishes_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    MFinishes s t r (report s t r) := by sorry

set_option maxHeartbeats 1000000 in
/-- A taken report that is not of the task's current run: rule 17's writes alone, settled. -/
theorem report_mfinishes_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    MFinishes s t r (report s t r) := by sorry

theorem report_mfinishes {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : MFinishes s t r (report s t r) := by sorry

/-- Rule 17's writes keep every task's place, line, state and merge: the walk holds of them. -/
theorem pre_keeps {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) : KeepsMerged { s, effects := [], «at» := t } st := by sorry

/-- A move of the report's task, from rule 17's writes: what `KeepsMerged.moveOn` reads of it. -/
theorem move_facts {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hc : Rows.Contract s)
    (hO : (taskIndex s.tasks (scopeTask s r)).2 = true) (hm : Moves s r) (hp : C5Reach.Pre s t r st) :
    Case.index s r < st.s.tasks.length ∧ Low s (Case.index s r) ∧
      (stepAt (st.s.tasks.getD (Case.index s r) default) (st.s.tasks.getD (Case.index s r) default).«at»).2 = true ∧
      (st.s.tasks.getD (Case.index s r) default).line.length < 2 ^ 62 := by sorry

/-- An `MReach` stepping is one the walk reached from the report's input. -/
theorem mreach_keeps {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hc : Rows.Contract s)
    (hO : (taskIndex s.tasks (scopeTask s r)).2 = true) (h : MReach s t r st) :
    KeepsMerged { s, effects := [], «at» := t } st := by sorry

theorem mout_refuse {s : State} {t : Core.Time} {X : Stepping} {status : Int64} {code w : String}
    (h : KeepsMerged { s, effects := [], «at» := t } X) : MOut s (refuse X status code w) := by sorry

theorem mout_refuseSpent {s : State} {t : Core.Time} {X : Stepping} {r : Report} {code w : String}
    (h : KeepsMerged { s, effects := [], «at» := t } X) : MOut s (refuseSpent X r code w) := by sorry

/-- Every report, from a state whose tasks meet the rows' contract. -/
theorem mout_report (s : State) (t : Core.Time) (r : Report) (hc : Rows.Contract s) : MOut s (report s t r) := by sorry

/-- A `Settle`, from a state whose tasks meet the rows' contract: the attestations settle, the runs over end, each
retro held for children is released or held again, the carried joins are asked, and the last pass returns. -/
theorem mout_settle (s : State) (at_ : Core.Time) (hc : Rows.Contract s) : MOut s (settle s at_) := by sorry

theorem low_of_merged_guard {T : Task} (h : ¬ (onMain T && stepsPassed T) = true) :
    onMain T = true → stepsPassed T = false := by sorry

/-- What a move of the task an own pull request's event names reads: it stands in the list at its implementation step,
so at a step of its line, and the reference does not hold it on main and passed. -/
theorem pr_facts {s : State} (hc : Rows.Contract s) {id : String}
    (h1 : ¬(!(taskIndex s.tasks id).snd || standing (s.tasks.getD (taskIndex s.tasks id).fst default) != Implementing) =
      true)
    (h2 : ¬(onMain (s.tasks.getD (taskIndex s.tasks id).fst default) &&
        stepsPassed (s.tasks.getD (taskIndex s.tasks id).fst default)) = true) :
    (taskIndex s.tasks id).1 < s.tasks.length ∧ Low s (taskIndex s.tasks id).1 ∧
      (stepAt (s.tasks.getD (taskIndex s.tasks id).1 default)
        (s.tasks.getD (taskIndex s.tasks id).1 default).«at»).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks id).1 default).line.length < 2 ^ 62 := by sorry

/-- What rule 2's start of a merger reads (LEGION 2026-12-18 23:44Z, `atMergePull`): the task the event names, found,
running: the reference holds it as it is (`TaskOK`), and not passed, so not on main and passed (`Low`). -/
theorem merge_start_ok {s : State} (hc : Rows.Contract s) {id : String} {t : Core.Time}
    (h1 : ((taskIndex s.tasks id).2 && standing (s.tasks.getD (taskIndex s.tasks id).1 default) == Merging) = true)
    (hr : (s.tasks.getD (taskIndex s.tasks id).1 default).state = TaskRunning) :
    StartOK { s, effects := [], «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) := by sorry

/-- An event of the task's own pull request, from a state whose tasks meet the rows' contract: it moves on a task that
stands at its implementation step, and not a passed task on main (LEGION's rules of 2026-12-17 22:52Z and 2026-12-18
00:51Z). -/
theorem mout_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s) :
    MOut s (pullRequestEvent s t p) := by sorry

/-- R7's refusal in the copy: a current report it judges, which is not a late review, whose failure names only tasks on
main, is refused (the fixed `attestationOf`: `onMainFailure` on the names `attestationReport` settles on, LEGION
2026-12-17 22:48Z, narrowed to a report that is not late on 2026-12-18 17:14Z). -/
theorem report_refuses_main {s : State} {t : Core.Time} {r : Report} (hJ : _root_.ProgressLine.Workflow.Judged s r)
    (hC : _root_.ProgressLine.Workflow.Current s r) (hl : Case.late s r = false) (hn : failureNames s r ≠ [])
    (hall : ∀ id ∈ failureNames s r, onMain (taskOf s.tasks id).1 = true) :
    Refusal s r (report s t r) := by sorry

end MergedNeverBack

end Workflow

end ProgressLine
