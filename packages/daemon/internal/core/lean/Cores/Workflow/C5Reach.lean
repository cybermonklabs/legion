import Cores.Workflow.ProofsBase

namespace Workflow.C5Reach

set_option linter.unusedSimpArgs false

def completedRow (s : State) (at_ : Core.Time) (r : Report) : Row :=
  let row := Case.row s r
  let row := { row with reviews := reviewHistory s (Case.task s r) row r.role }
  let row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  let row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  let row := { row with completed := at_, failedTasks := r.failedTasks }
  let row := if Case.current s r && Case.stands s r == Retro then { row with rating := r.rating, reason := r.reason } else row
  if Case.current s r && technicalReadOwed s (Case.task s r) row then
    { row with decision.deferred := deferredStuck s.pullRequest row }
  else row

def kept (s : State) (r : Report) : List Attestation :=
  (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).1

def ReportPlain (f : Effect) : Prop :=
  f.kind = EffectReportStep ∨ f.kind = EffectRateRetro ∨ f.kind = EffectReadMergeState

inductive ReportReach (s : State) (at_ : Core.Time) (r : Report) : Bool → Stepping → Prop
  | base {row : Row} (hrow : row = completedRow s at_ r) : ReportReach s at_ r false (takenWith s at_ r row)
  | keep {used : Bool} {st : Stepping} (evidence : List Attestation) (hevidence : evidence = kept s r) :
      ReportReach s at_ r used st →
      ReportReach s at_ r used (keepAttestations st (Case.index s r) r evidence)
  | merger {used : Bool} {st : Stepping} : ReportReach s at_ r used st →
      ReportReach s at_ r used (mergerCompleted { st with s.mergerOwed := false } r (Case.entry s r))
  | plain {used : Bool} {st : Stepping} (f : Effect) : ReportPlain f → ReportReach s at_ r used st →
      ReportReach s at_ r used (emit st f).2
  | rows {used : Bool} {st : Stepping} : ReportReach s at_ r used st →
      ReportReach s at_ r used { st with s.rows := putRow st.s.rows (reviewedHead s (completedRow s at_ r) (Case.entry s r) r) }
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : ReportReach s at_ r false st →
      ReportReach s at_ r true (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (n : Notice)
      (w : StepRecord) : ReportReach s at_ r false st →
      ReportReach s at_ r true (returnWork st (Case.index s r) rt c reason round n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : ReportReach s at_ r false st →
      ReportReach s at_ r true (settleRound st (Case.index s r) row before at' c n w)
  | lateReview {used : Bool} {st : Stepping} (entry : Int64) (c : Handoff) (row : Row) : ReportReach s at_ r used st →
      ReportReach s at_ r used (tellLateReview st (Case.index s r) entry c row)
  | pullRequest {used : Bool} {st : Stepping} (T : Task) (commit : String) (pr : PullRequest) : ReportReach s at_ r used st →
      ReportReach s at_ r used (tellPullRequestAtAnotherHead st T commit pr)
  | promote {st : Stepping} : ReportReach s at_ r false st → ReportReach s at_ r true st
  | ite {used : Bool} {a b : Stepping} {p : Prop} [Decidable p] :
      ReportReach s at_ r used a → ReportReach s at_ r used b → ReportReach s at_ r used (if p then a else b)

def ReportFinishes (s : State) (at_ : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, ReportReach s at_ r true st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem finishes_ite {s : State} {at_ : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : ReportFinishes s at_ r a.run) (hb : ReportFinishes s at_ r b.run) :
    ReportFinishes s at_ r (if p then a else b).run := by
  split
  · exact ha
  · exact hb

theorem finishes_settle {s : State} {at_ : Core.Time} {r : Report} {st : Stepping}
    (h : ReportReach s at_ r true st) : ReportFinishes s at_ r (report.settleStep st) := ⟨st, h, rfl⟩

theorem finishes_settle_pure {s : State} {at_ : Core.Time} {r : Report} {st : Stepping}
    (h : ReportReach s at_ r true st) :
    ReportFinishes s at_ r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem ReportReach.plain' {s : State} {at_ : Core.Time} {r : Report} {used : Bool} {st : Stepping} {f : Effect}
    (h : ReportReach s at_ r used st) (hf : ReportPlain f) :
    ReportReach s at_ r used (emit st f).2 := ReportReach.plain f hf h

theorem ReportReach.keep' {s : State} {at_ : Core.Time} {r : Report} {used : Bool} {st : Stepping}
    {evidence : List Attestation} (h : ReportReach s at_ r used st) (hevidence : evidence = kept s r) :
    ReportReach s at_ r used (keepAttestations st (Case.index s r) r evidence) :=
  ReportReach.keep evidence hevidence h

open Lean Elab Tactic Meta in
elab "report_reach_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let ctor ← (match n with
    | some ``Workflow.moveOn => `(tactic| apply ReportReach.moveOn)
    | some ``Workflow.returnWork => `(tactic| apply ReportReach.returnWork)
    | some ``Workflow.settleRound => `(tactic| apply ReportReach.settleRound)
    | some ``Workflow.tellLateReview => `(tactic| apply ReportReach.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead => `(tactic| apply ReportReach.pullRequest)
    | some ``Workflow.keepAttestations =>
      `(tactic| apply ReportReach.keep')
    | some ``Workflow.mergerCompleted => `(tactic| apply ReportReach.merger)
    | some ``ite => `(tactic| apply ReportReach.ite)
    | some ``Prod.snd => do
      let inner := match x with
        | .proj _ _ e => e
        | _ => x.appArg!
      let f ← Term.exprToSyntax inner.appArg!
      `(tactic| refine ReportReach.plain' (f := $f) ?_ (by first | exact Or.inl rfl | exact Or.inr (Or.inl rfl) | exact Or.inr (Or.inr rfl)))
    | some ``Workflow.Stepping.mk => `(tactic| apply ReportReach.rows)
    | _ => throwError "report_reach_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

private theorem kept_current {s : State} {r : Report} (fc : Case.current s r = true) :
    kept s r = (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true (Case.late s r)).1 := by
  simp only [kept, fc]

private theorem kept_noncurrent {s : State} {r : Report} (fc : Case.current s r = false) :
    kept s r = (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false (Case.late s r)).1 := by
  simp only [kept, fc]

attribute [local irreducible] kept completedRow

set_option maxHeartbeats 800000 in
private theorem report_taken_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r)
    (hC : Current s r) : ReportFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  obtain ⟨f0, f1, f2, f3⟩ := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hk := kept_current fc
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Id.run_pure, f0, f1, f2, f3, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
  repeat' (with_reducible apply finishes_ite)
  all_goals first | with_reducible apply finishes_settle_pure | with_reducible apply finishes_settle
  all_goals repeat' report_reach_step
  all_goals first
    | (apply ReportReach.base; simp only [completedRow, fc, Bool.true_and, Bool.false_and, Bool.false_eq_true, ↓reduceIte])
    | (apply ReportReach.promote; apply ReportReach.base; simp only [completedRow, fc, Bool.true_and, Bool.false_and, Bool.false_eq_true, ↓reduceIte])
    | rw [hk]

attribute [local irreducible] kept completedRow

set_option maxHeartbeats 800000 in
private theorem report_taken_noncurrent {s : State} {t : Core.Time} {r : Report} (h : Taken s r)
    (hC : ¬ Current s r) : ReportFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  obtain ⟨f0, f1, f2, f3⟩ := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hk := kept_noncurrent fc
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Id.run_pure, f0, f1, f2, f3, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk, hlf]
  repeat' (with_reducible apply finishes_ite)
  all_goals first | with_reducible apply finishes_settle_pure | with_reducible apply finishes_settle
  all_goals repeat' report_reach_step
  all_goals first
    | (apply ReportReach.base; simp only [completedRow, fc, Bool.true_and, Bool.false_and, Bool.false_eq_true, ↓reduceIte])
    | (apply ReportReach.promote; apply ReportReach.base; simp only [completedRow, fc, Bool.true_and, Bool.false_and, Bool.false_eq_true, ↓reduceIte])
    | rw [hk]

theorem report_taken {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    ReportFinishes s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_taken_current h hC
  · exact report_taken_noncurrent h hC

/-- info: 'Workflow.C5Reach.report_taken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_taken
end Workflow.C5Reach
