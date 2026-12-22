import Cores.Workflow.C5Reach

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
    FinishesStill s t r (if p then a else b).run := by
  split
  · exact ha
  · exact hb

theorem finishesStill_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Still s t r st) :
    FinishesStill s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem finishesStill_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Still s t r st) :
    FinishesStill s t r (report.settleStep st) := ⟨st, h, rfl⟩

/-- `report`'s tail since S3's Go c2101c3a where its completion answered no round episode (Go
`core/workflow/step.go:293-299`): the settle, inlined, once the close of an answered episode 0 is read away. -/
theorem finishesStill_settled {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Still s t r st) :
    FinishesStill s t r
      (pure ((settleAttestations st).s, (settleAttestations st).effects) : Id (State × List Effect)).run :=
  ⟨st, h, rfl⟩

theorem Still.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : Still s t r st) (hq : Quiet f) : Still s t r (emit st f).2 := Still.plain f hq h

open Lean Elab Tactic Meta in
/-- One step of `Still` by the head of the stepping the goal names; a goal of `Pre` goes to `reach_at_step`. -/
elab "still_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  unless tgt.getAppFn.constName? == some ``Workflow.ProgressReport.Still do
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

/-- A task that does not run at a step, and has not passed, stands at no phase a report moves; nor at its merge, so a
report of it is no rerun's (`Case.rerun`, S3), which would pass the rerun (`rerunPassed`). -/
theorem standing_still {T : Task} (hp : T.state ≠ TaskPassed)
    (hm : ¬ (T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true)) :
    (standing T == Planning) = false ∧ (standing T == Retro) = false ∧ (standing T == Implementing) = false ∧
      (standing T == Testing) = false ∧ (standing T == StepPhase) = false ∧ (standing T == Reviewing) = false ∧
      (standing T == Merging) = false := by
  have h : standing T = Admitted ∨ standing T = Held ∨ standing T = AwaitingChildren ∨ standing T = Verifying ∨
      standing T = Done := by
    unfold standing
    by_cases hr : T.state = TaskRunning
    · have hok : (stepAt T T.«at»).2 = false := by simpa [hr] using hm
      have hc : (T.state == TaskRunning || T.state == TaskPassed) = true := by simp [hr]
      simp only [hc, ↓reduceIte]
      rcases hs : stepAt T T.«at» with ⟨step, ok⟩
      rw [hs] at hok
      simp only at hok
      subst hok
      simp
    · have hc : (T.state == TaskRunning || T.state == TaskPassed) = false := by simp [hr, hp]
      simp only [hc, Bool.false_eq_true, ↓reduceIte]
      repeat' split
      all_goals simp
  rcases h with h | h | h | h | h <;> rw [h] <;> decide

set_option maxHeartbeats 1000000 in
/-- A taken report that is not of its task's current run moves no task. -/
theorem report_still_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    FinishesStill s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Id.run_pure, f0, g1, g2, g3, fc, l1,
    l3, l4, l5, l6, l8, fwk, hlf]
  repeat' (with_reducible apply finishesStill_ite)
  all_goals first | with_reducible apply finishesStill_settle | with_reducible apply finishesStill_settle'
  all_goals repeat' still_step
  all_goals (apply Pre.base'; rfl)

set_option maxHeartbeats 1000000 in
/-- A taken report of its task's current run, its task running at no step, moves no task. -/
theorem report_still_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r)
    (hM : ¬ Moves s r) : FinishesStill s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  obtain ⟨m1, m2, m3, m4, m5, m6, m7⟩ := standing_still hJ.1.1.2.2.2 hM
  have fc : Case.current s r = true := hC
  -- The task does not stand at its merge (`m7`), so the report is no rerun's; `↓fc` reads `current` before `m7` takes
  -- the rerun out of it.
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp only [m2, Bool.not_false, Bool.true_and] at l8
  have l8' : (r.rating != 0) = false := l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, ↓fc, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.true_and, Bool.false_and, Bool.and_false, Bool.false_or, Bool.or_false, f0,
    g1, g2, g3, l1,
    l3, l4, l5, l6, l7, l8', fwk, m1, m2, m3, m4, m5, m6, m7]
  -- Since c2101c3a the report ends with the `answered` close of the round episode a reviewer's completion cleared; off
  -- the review step that episode is 0 (`answeredRound`), so the close reads away.
  try simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]
  repeat' (with_reducible apply finishesStill_ite)
  all_goals first
    | with_reducible apply finishesStill_settle
    | with_reducible apply finishesStill_settle'
    | with_reducible apply finishesStill_settled
  all_goals repeat' still_step
  all_goals (apply Pre.base'; rfl)

/-- **A taken report that is not of its task's current run, or whose task runs at no step, moves no task.** -/
theorem report_still {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hm : ¬ (Current s r ∧ Moves s r)) :
    FinishesStill s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_still_current h hC fun hM => hm ⟨hC, hM⟩
  · exact report_still_left h hC

/-- info: 'Workflow.ProgressReport.report_still' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_still

end Workflow.ProgressReport
