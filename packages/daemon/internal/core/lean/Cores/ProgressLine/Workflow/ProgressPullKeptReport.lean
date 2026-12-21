import Cores.ProgressLine.Workflow.ProgressPullKeptWalk
import Cores.ProgressLine.Workflow.CaseRules

namespace ProgressLine
open _root_.Workflow

/-!
# A taken report's rows, for `PullKept` (INFRA-6532)

A merger's completion of a merge its task runs at is current: its task stands and stood at the merge, where the merger
works, so the report did not leave its phase (`merger_taken_current`). So rule 16a refuses it while the record holds no
pull request of the task (`NoPullMerge`), and the row a taken merger's report writes, with no pull request recorded,
is of no task running at its merge (`taken_row_safe`); the row is of the report's task where its role gives its task no
place (`ReportOwnRun`).

`PreQ` and `ReachQ`: `C5Reach.Pre` and `C5Reach.ReachAt` with each row the report writes of the report's case key
(`CaseKey`). `report_takenQ`: a taken report's output is a `ReachQ` stepping, settled, by `C5Reach.report_takenAt`'s
walk.
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress

/-! ## The report's taken row -/

/-- A task whose step at its place is a merge steps there. -/
theorem stepAt_ok_of_merging {t : Task} (h : phaseAt t = Merging) : (stepAt t t.«at»).2 = true := by sorry

/-- A task running at its merge stands and stood at the merge. -/
theorem standing_of_merging {t : Task} (hst : t.state = TaskRunning) (h : phaseAt t = Merging) :
    standing t = Merging ∧ stoodAt t = Merging := by sorry

/-- The merger works at a merge a task runs at, whose step is the merger's. -/
theorem worksAt_of_merging {tasks : List Task} {t : Task} (ht : t ∈ tasks) (hst : t.state = TaskRunning)
    (h : phaseAt t = Merging) (hr : (stepAt t t.«at»).1.role = Merger) :
    CaseRules.WorksAt tasks Merging Merger := by sorry

/-- **A merger's report of a task running at its merge is current**: the task stands and stood at the merge, where the
merger works, so the report did not leave its phase (`leftItsPhase`), and a taken report is current or left. -/
theorem merger_taken_current {s : State} {r : Report} (hT : Taken s r) (hr : r.role = Merger)
    (hmem : Case.task s r ∈ s.tasks) (hst : (Case.task s r).state = TaskRunning)
    (hph : phaseAt (Case.task s r) = Merging)
    (hrole : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = Merger) : Current s r := by sorry

/-- The row a report reads is of its role. -/
theorem Case.row_role (s : State) (r : Report) : (Case.row s r).role = r.role := by sorry

/-- The row a report reads is of its task: by its place, or, where its role gives its task no place, through the
role's entry run (`ReportOwnRun`). -/
theorem Case.row_task {s : State} {r : Report} (hO : ReportOwnRun s r) : (Case.row s r).task = (Case.task s r).id := by sorry

/-- **The row a taken merger's report writes, with no pull request recorded, is of no task running at its merge**: its
task (`Case.row_task`) runs at its merge only where the report is current (`merger_taken_current`), which rule 16a
refuses (`NoPullMerge`). -/
theorem taken_row_safe {s : State} {r : Report} (hT : Taken s r) (hp : s.pullRequest.state = "")
    (hO : ReportOwnRun s r) (hM : MergeRoles s) (hN : (s.tasks.map (·.id)).Nodup) (hr : r.role = Merger) :
    ∀ u ∈ s.tasks, u.id = (Case.row s r).task → ¬ (u.state = TaskRunning ∧ phaseAt u = Merging) := by sorry

/-! ## A taken report's stepping, with the rows it writes (`PreQ`, `ReachQ`)

`C5Reach.Pre` and `C5Reach.ReachAt` with the row each write of the report writes named: each is of the report's case
key (`CaseKey`: its row's task, its role). -/

namespace PullKeptReport

open C5Reach

/-- A row of the report's case key: of the task and the role of the row it reads (`Case.row`). -/
def CaseKey (s : State) (r : Report) (w : Row) : Prop :=
  w.task = (Case.row s r).task ∧ w.role = (Case.row s r).role

/-- What rule 17 does with a taken report before it moves a task, each row it writes of the case key. -/
inductive PreQ (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | base {st : Stepping} (row : Row) : st = takenWith s t r row → CaseKey s r row → PreQ s t r st
  | keep {st : Stepping} (ti : Nat) (kept : List Attestation) : PreQ s t r st →
      PreQ s t r (keepAttestations st ti r kept)
  | merger {st : Stepping} (entry : Run) : PreQ s t r st →
      PreQ s t r (mergerCompleted { st with s.mergerOwed := false } r entry)
  | plain {st : Stepping} (f : Effect) : Quiet f → PreQ s t r st → PreQ s t r (emit st f).2
  | rows {st : Stepping} (w : Row) : PreQ s t r st → CaseKey s r w →
      PreQ s t r { st with s.rows := putRow st.s.rows w }
  | lateReview {st : Stepping} (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) : PreQ s t r st →
      PreQ s t r (tellLateReview st ti entry c row)
  | pullRequest {st : Stepping} (T : Task) (commit : String) (pr : PullRequest) : PreQ s t r st →
      PreQ s t r (tellPullRequestAtAnotherHead st T commit pr)
  | ite {a b : Stepping} {p : Prop} [Decidable p] : PreQ s t r a → PreQ s t r b → PreQ s t r (if p then a else b)

/-- What rule 17 does with a taken report: at most one move, of the report's own task; a round's row of the case key. -/
inductive ReachQ (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : PreQ s t r st → ReachQ s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : PreQ s t r st →
      ReachQ s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      PreQ s t r st → ReachQ s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : PreQ s t r st → CaseKey s r row →
      ReachQ s t r (settleRound st (Case.index s r) row before at' c n w)
  | plain {st : Stepping} (f : Effect) : Quiet f → ReachQ s t r st → ReachQ s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : ReachQ s t r a → ReachQ s t r b →
      ReachQ s t r (if p then a else b)

theorem PreQ.toPre {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : PreQ s t r st) : Pre s t r st := by sorry

theorem PreQ.base' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (row : Row)
    (h : st = takenWith s t r row) (hk : CaseKey s r row) : PreQ s t r st := by sorry

theorem PreQ.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect} (h : PreQ s t r st)
    (hq : Quiet f) : PreQ s t r (emit st f).2 := by sorry

theorem ReachQ.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : ReachQ s t r st) (hq : Quiet f) : ReachQ s t r (emit st f).2 := by sorry

open Lean Elab Tactic Meta in
/-- One step of `ReachQ` or `PreQ` by the head of the stepping the goal names (`reach_at_step`'s dispatch). -/
elab "reach_q_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``_root_.ProgressLine.Workflow.PullKeptReport.PreQ
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let plainStep : TacticM (TSyntax `tactic) := do
    let inner := match x with
      | .proj _ _ e => e
      | _ => x.appArg!
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine PreQ.plain' (f := $f) ?_ (quiet_of rfl))
    else `(tactic| refine ReachQ.plain' (f := $f) ?_ (quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply PreQ.ite)
    | some ``ite, false => `(tactic| apply ReachQ.ite)
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply ReachQ.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply ReachQ.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply ReachQ.settleRound)
    | _, false => `(tactic| apply ReachQ.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply PreQ.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply PreQ.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply PreQ.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply PreQ.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply PreQ.rows)
    | _, true => throwError "reach_q_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

/-- The output of a taken report: some stepping `ReachQ` reaches, after the attestations settle. -/
def FinishesQ (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, ReachQ s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem finishesQ_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : FinishesQ s t r a.run) (hb : FinishesQ s t r b.run) :
    FinishesQ s t r (if p then a else b).run := by sorry

theorem finishesQ_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachQ s t r st) :
    FinishesQ s t r (pure (report.settleStep st) : Id (State × List Effect)).run := by sorry

theorem finishesQ_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachQ s t r st) :
    FinishesQ s t r (report.settleStep st) := by sorry

theorem CaseKey.ite {s : State} {r : Report} {c : Prop} [Decidable c] {a b : Row} (ha : CaseKey s r a)
    (hb : CaseKey s r b) : CaseKey s r (if c then a else b) := by sorry

/-- `reviewedHead` writes only the row's reviewed head. -/
theorem CaseKey.reviewedHead {s s' : State} {r r' : Report} {w : Row} {e : Run} (h : CaseKey s r w) :
    CaseKey s r (reviewedHead s' w e r') := by sorry

theorem reviewedHead_task {s : State} {r : Report} {w : Row} {e : Run} : (reviewedHead s w e r).task = w.task := by sorry

theorem reviewedHead_role {s : State} {r : Report} {w : Row} {e : Run} : (reviewedHead s w e r).role = w.role := by sorry

/-- Closes a `CaseKey` goal of a row the report writes: its key fields are the row's it read. The projections go
through the row's `if`s (`apply_ite`), the branches that agree merge (`ite_self`), and what is left is the read row's
projection at reducible transparency (`Case.row` is an abbreviation), so no test the row's `if` reads is evaluated. -/
macro "case_key" : tactic => `(tactic| first
  | (apply And.intro <;> with_reducible rfl)
  | (apply And.intro <;>
      ((try simp only [apply_ite Row.task, apply_ite Row.role, ite_self, Case.row, reviewedHead_task,
          reviewedHead_role]) <;> with_reducible rfl)))

set_option maxHeartbeats 1000000 in
/-- `report_takenQ` where the report is of the task's current run (`C5Reach.report_takenAt_current`'s walk). -/
theorem report_takenQ_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    FinishesQ s t r (report s t r) := by sorry

set_option maxHeartbeats 1000000 in
/-- `report_takenQ` where the report is not of the task's current run. -/
theorem report_takenQ_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    FinishesQ s t r (report s t r) := by sorry

/-- A taken report's output is a `ReachQ` stepping, settled. -/
theorem report_takenQ {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : FinishesQ s t r (report s t r) := by sorry

end PullKeptReport

end Workflow



end ProgressLine
