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
theorem stepAt_ok_of_merging {t : Task} (h : phaseAt t = Merging) : (stepAt t t.«at»).2 = true := by
  unfold phaseAt stepAt at h
  unfold stepAt
  split
  · rename_i hc; rw [ite_eq_left hc] at h; exact absurd h (by decide)
  · rfl

/-- A task running at its merge stands and stood at the merge. -/
theorem standing_of_merging {t : Task} (hst : t.state = TaskRunning) (h : phaseAt t = Merging) :
    standing t = Merging ∧ stoodAt t = Merging := by
  have hok := stepAt_ok_of_merging h
  unfold phaseAt at h
  have hs : standing t = Merging := by
    unfold standing
    rcases hp : stepAt t t.«at» with ⟨step, ok⟩
    rw [hp] at hok h
    dsimp only at hok h
    subst hok
    simp [hst, h]
  refine ⟨hs, ?_⟩
  unfold stoodAt
  rcases hp : stepAt t t.«at» with ⟨step, ok⟩
  have hne : (t.state == TaskHeldForChildren) = false := by rw [hst]; decide
  simp only [hne, Bool.and_false, Bool.false_eq_true, ↓reduceIte]
  exact hs

/-- The merger works at a merge a task runs at, whose step is the merger's. -/
theorem worksAt_of_merging {tasks : List Task} {t : Task} (ht : t ∈ tasks) (hst : t.state = TaskRunning)
    (h : phaseAt t = Merging) (hr : (stepAt t t.«at»).1.role = Merger) :
    CaseRules.WorksAt tasks Merging Merger := by
  have hok := stepAt_ok_of_merging h
  refine ⟨t, ht, Or.inl hst, ?_⟩
  have he := CaseRules.stepAt_rule t t.«at»
  unfold phaseAt at h
  rw [he] at hok h hr
  dsimp only at hok h hr
  rcases hs : CaseRules.stepOf t t.«at» with _ | step
  · rw [hs] at hok; exact absurd hok (by decide)
  · rw [hs] at h hr
    simp only [Option.getD_some] at h hr
    simp [h, hr]

/-- **A merger's report of a task running at its merge is current**: the task stands and stood at the merge, where the
merger works, so the report did not leave its phase (`leftItsPhase`), and a taken report is current or left. -/
theorem merger_taken_current {s : State} {r : Report} (hT : Taken s r) (hr : r.role = Merger)
    (hmem : Case.task s r ∈ s.tasks) (hst : (Case.task s r).state = TaskRunning)
    (hph : phaseAt (Case.task s r) = Merging)
    (hrole : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = Merger) : Current s r := by
  obtain ⟨-, hstood⟩ := standing_of_merging hst hph
  have hW := worksAt_of_merging hmem hst hph hrole
  have hL : ¬ Left s r := by
    intro hL
    unfold Left at hL
    rw [CaseRules.leftItsPhase_rule, decide_eq_true_iff] at hL
    unfold CaseRules.LeftItsPhase at hL
    rw [← CaseRules.stoodAt_rule, hstood] at hL
    rcases hL with ⟨⟨-, hv, -⟩ | ⟨-, -, hn⟩, -⟩
    · exact absurd hv (by decide)
    · rw [hr] at hn; exact hn hW
  exact Classical.byContradiction fun hC => hT.2 (Or.inl ⟨hC, hL⟩)

/-- The row a report reads is of its role. -/
theorem Case.row_role (s : State) (r : Report) : (Case.row s r).role = r.role := by
  unfold Case.row
  split
  · exact (rowAt_key _ _ _ _).2.2
  · exact (rowAt_key _ _ _ _).2.2

/-- The row a report reads is of its task: by its place, or, where its role gives its task no place, through the
role's entry run (`ReportOwnRun`). -/
theorem Case.row_task {s : State} {r : Report} (hO : ReportOwnRun s r) : (Case.row s r).task = (Case.task s r).id := by
  unfold Case.row
  split
  · rename_i hc
    rw [(rowAt_key _ _ _ _).1]
    simp only [Bool.and_eq_true, beq_iff_eq] at hc
    have he : (Case.entryOf s r) = roleEntryRun s.runs r.role := by
      unfold Case.entryOf; rw [ite_eq_left (by simp [hc.1])]
    rw [he] at hc
    show (Case.entryOf s r).1.task = _
    rw [he]
    exact hO hc.1 hc.2
  · exact (rowAt_key _ _ _ _).1

/-- **The row a taken merger's report writes, with no pull request recorded, is of no task running at its merge**: its
task (`Case.row_task`) runs at its merge only where the report is current (`merger_taken_current`), which rule 16a
refuses (`NoPullMerge`). -/
theorem taken_row_safe {s : State} {r : Report} (hT : Taken s r) (hp : s.pullRequest.state = "")
    (hO : ReportOwnRun s r) (hM : MergeRoles s) (hN : (s.tasks.map (·.id)).Nodup) (hr : r.role = Merger) :
    ∀ u ∈ s.tasks, u.id = (Case.row s r).task → ¬ (u.state = TaskRunning ∧ phaseAt u = Merging) := by
  rintro u hu hid ⟨hst, hph⟩
  have hfound := (OfTask.bools hT.1.1.1).2.1
  have hmem : Case.task s r ∈ s.tasks := (C5Frames.taskIndex_found hfound).2.1
  rw [Case.row_task hO] at hid
  have hu' : u = Case.task s r := C5Frames.eq_of_ids_nodup hN hu hmem hid
  subst hu'
  obtain ⟨h1, -, hNl⟩ := hM _ hmem
  have hok := stepAt_ok_of_merging hph
  have hrole : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = Merger :=
    (h1 _ (Heads.stepAt_mem hNl hok) (by unfold phaseAt at hph; exact hph)).1
  have hC := merger_taken_current hT hr hmem hst hph hrole
  apply hT.2
  unfold RefusedLater
  right; right; right; right; right; right; right; right
  exact Or.inl ⟨hC, (standing_of_merging hst hph).1, hr, hp⟩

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

theorem PreQ.toPre {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : PreQ s t r st) : Pre s t r st := by
  induction h with
  | base row h _ => exact Pre.base row h
  | keep ti kept _ ih => exact Pre.keep ti kept ih
  | merger entry _ ih => exact Pre.merger entry ih
  | plain f hq _ ih => exact Pre.plain f hq ih
  | rows w _ _ ih => exact Pre.rows _ ih
  | lateReview ti entry c row _ ih => exact Pre.lateReview ti entry c row ih
  | pullRequest T commit pr _ ih => exact Pre.pullRequest T commit pr ih
  | ite _ _ iha ihb => exact Pre.ite iha ihb

theorem PreQ.base' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (row : Row)
    (h : st = takenWith s t r row) (hk : CaseKey s r row) : PreQ s t r st := PreQ.base row h hk

theorem PreQ.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect} (h : PreQ s t r st)
    (hq : Quiet f) : PreQ s t r (emit st f).2 := PreQ.plain f hq h

theorem ReachQ.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : ReachQ s t r st) (hq : Quiet f) : ReachQ s t r (emit st f).2 := ReachQ.plain f hq h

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
    FinishesQ s t r (if p then a else b).run := by
  split
  · exact ha
  · exact hb

theorem finishesQ_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachQ s t r st) :
    FinishesQ s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem finishesQ_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachQ s t r st) :
    FinishesQ s t r (report.settleStep st) := ⟨st, h, rfl⟩

theorem CaseKey.ite {s : State} {r : Report} {c : Prop} [Decidable c] {a b : Row} (ha : CaseKey s r a)
    (hb : CaseKey s r b) : CaseKey s r (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- `reviewedHead` writes only the row's reviewed head. -/
theorem CaseKey.reviewedHead {s s' : State} {r r' : Report} {w : Row} {e : Run} (h : CaseKey s r w) :
    CaseKey s r (reviewedHead s' w e r') := by
  unfold Workflow.reviewedHead
  repeat' split
  all_goals exact h

theorem reviewedHead_task {s : State} {r : Report} {w : Row} {e : Run} : (reviewedHead s w e r).task = w.task := by
  unfold Workflow.reviewedHead
  repeat' split
  all_goals rfl

theorem reviewedHead_role {s : State} {r : Report} {w : Row} {e : Run} : (reviewedHead s w e r).role = w.role := by
  unfold Workflow.reviewedHead
  repeat' split
  all_goals rfl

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
    FinishesQ s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8, l9⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8 l9
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
    Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false, Bool.and_self, bne_self_eq_false,
    Id.run_pure, f0, hJ.2.2.2, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, l9, fwk]
  repeat' (with_reducible apply finishesQ_ite)
  all_goals first | with_reducible apply finishesQ_settle | with_reducible apply finishesQ_settle'
  all_goals repeat' reach_q_step
  all_goals first | (refine PreQ.base' _ rfl ?_; case_key) | case_key

set_option maxHeartbeats 1000000 in
/-- `report_takenQ` where the report is not of the task's current run. -/
theorem report_takenQ_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    FinishesQ s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8, -⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
    Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false, Bool.and_self, bne_self_eq_false,
    Id.run_pure, f0, hJ.2.2.2, g1, g2, g3, fc, l1, l3, l4, l5, l6, l8, fwk, hlf]
  repeat' (with_reducible apply finishesQ_ite)
  all_goals first | with_reducible apply finishesQ_settle | with_reducible apply finishesQ_settle'
  all_goals repeat' reach_q_step
  all_goals first | (refine PreQ.base' _ rfl ?_; case_key) | case_key

/-- A taken report's output is a `ReachQ` stepping, settled. -/
theorem report_takenQ {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : FinishesQ s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_takenQ_current h hC
  · exact report_takenQ_left h hC

end PullKeptReport

end Workflow

/--
info: 'ProgressLine.Workflow.taken_row_safe' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.taken_row_safe

/--
info: 'ProgressLine.Workflow.PullKeptReport.report_takenQ' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.PullKeptReport.report_takenQ

end ProgressLine
