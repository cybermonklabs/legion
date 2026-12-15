import Cores.Workflow.Rows.ReturnRule

/-!
# The other-family review's mutants of row 5, refused by `ReturnRule`

The review (origin/infra-6532/review-model 4622d4209aa1) built four step functions that meet row 5's first
contracts, `FailedFixRule` and `NonFixUncounted`, while getting the return wrong: `endOnly` keeps only the
last effect (F1), `countNamed` counts a named return the caller did not count (F2), `ignoreNonFix` does
nothing for a failed step that is no fix (F3), and `noOp` does nothing at all. Its theorems are kept below
as they were written, as controls. The `*_refused` theorems at the end show that `ReturnRule`, the
strengthened statement `return_rule` proves of the copy, refuses each of them.
-/

namespace Workflow.Faults.ReviewModelSol

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.ReturnRule

/-- Keep only the last effect: emit neither an owed task nor a round-cap notification. -/
def endOnly : ReturnFn := fun st ti rt c reason round ended worked =>
  let out := returnWork st ti rt c reason round ended worked
  { out with effects := out.effects.getLast?.toList }

theorem endOnly_satisfies_failed_fix_rule : FailedFixRule endOnly := by
  intro st ti rt c reason round ended worked hti hfirst hfix hN
  obtain ⟨hdest, hpass, hround, e, hlast, hkind, hresult, hreturn⟩ :=
    failed_fix_returns st ti rt c reason round ended worked hti hfirst hfix hN
  refine ⟨hdest, hpass, hround, e, ?_, hkind, hresult, hreturn⟩
  change ((returnWork st ti rt c reason round ended worked).effects.getLast?.toList).getLast? = some e
  rw [hlast]
  rfl

theorem endOnly_satisfies_non_fix_uncounted : NonFixUncounted endOnly := by
  exact non_fix_uncounted

def capped : Stepping := { s := { refixing with roundCap := 1 }, effects := [], «at» := 200 }

theorem endOnly_has_no_return_or_cap_effects :
    let out := endOnly capped 0 0 default "" false default default
    (out.s.tasks.getD 0 default).rounds = 1 ∧
    out.effects.any (fun e => e.kind == EffectOweTask) = false ∧
    out.effects.any (fun e => e.kind == EffectPost) = false ∧
    out.effects.any (fun e => e.kind == EffectNotice) = false ∧
    out.effects.any (fun e => e.kind == EffectTell) = false := by
  decide

theorem copy_emits_return_and_cap_effects :
    let out := returnWork capped 0 0 default "" false default default
    out.effects.any (fun e => e.kind == EffectOweTask) = true ∧
    out.effects.any (fun e => e.kind == EffectPost) = true ∧
    out.effects.any (fun e => e.kind == EffectNotice) = true ∧
    out.effects.any (fun e => e.kind == EffectTell) = true := by
  decide

/-- Wrong: count a named return even when the caller explicitly supplies false. -/
def countNamed : ReturnFn := fun st ti rt c reason round ended worked =>
  returnWork st ti rt c reason (if 0 < rt then true else round) ended worked

theorem countNamed_satisfies_failed_fix_rule : FailedFixRule countNamed := by
  intro st ti rt c reason round ended worked hti hfirst hfix hN
  exact failed_fix_returns st ti rt c reason (if 0 < rt then true else round) ended worked hti hfirst hfix hN

theorem countNamed_satisfies_non_fix_uncounted : NonFixUncounted countNamed := by
  intro st ti rt c reason ended worked hti hfirst hok hnot himp hN hex hr
  simp only [countNamed, hr, ↓reduceIte]
  exact non_fix_uncounted st ti rt c reason ended worked hti hfirst hok hnot himp hN hex hr

def failing : Stepping := { s := refixing, effects := [], «at» := 200 }

theorem countNamed_changes_named_return :
    ((returnWork failing 0 1 default "" false default default).s.tasks.getD 0 default).rounds = 0 ∧
    ((countNamed failing 0 1 default "" false default default).s.tasks.getD 0 default).rounds = 1 := by
  decide

/-- The other-side contract alone also admits doing absolutely nothing. -/
def noOp : ReturnFn := fun st _ _ _ _ _ _ _ => st

theorem noOp_satisfies_non_fix_uncounted : NonFixUncounted noOp := by
  unfold NonFixUncounted
  intros
  rfl

/-- Control: the main contract is not wholly vacuous; the same no-op is rejected on a real fix. -/
theorem noOp_fails_failed_fix_rule : ¬ FailedFixRule noOp := by
  intro h
  have hp := (h failing 0 0 default "" false default default (by decide) (by decide)
    (by unfold FixAt; decide) (by decide)).2.1
  exact absurd hp (by decide)

/-- Wrong: do nothing for a failing non-fix, but keep the real behavior on fixes. -/
def ignoreNonFix : ReturnFn := fun st ti rt c reason round ended worked =>
  if (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.implements then
    returnWork st ti rt c reason round ended worked
  else st

theorem ignoreNonFix_satisfies_failed_fix_rule : FailedFixRule ignoreNonFix := by
  intro st ti rt c reason round ended worked hti hfirst hfix hN
  simpa only [ignoreNonFix, hfix.2, ↓reduceIte] using
    failed_fix_returns st ti rt c reason round ended worked hti hfirst hfix hN

theorem ignoreNonFix_satisfies_non_fix_uncounted : NonFixUncounted ignoreNonFix := by
  intro st ti rt c reason ended worked hti hfirst hok hnot himp hN hex hr
  simp only [ignoreNonFix, hnot, Bool.false_eq_true, ↓reduceIte]

theorem ignoreNonFix_leaves_tester_unreturned :
    let st : Stepping := { s := testing, effects := [], «at» := 200 }
    ((ignoreNonFix st 0 0 default "" false default default).s.tasks.getD 0 default).«at» = 2 ∧
    ((ignoreNonFix st 0 0 default "" false default default).s.tasks.getD 0 default).pass = 0 ∧
    (ignoreNonFix st 0 0 default "" false default default).effects = [] ∧
    ((returnWork st 0 0 default "" false default default).s.tasks.getD 0 default).«at» = 1 := by
  decide

/-! ## The strengthened statement refuses each mutant -/

def testerFailing : Stepping := { s := testing, effects := [], «at» := 200 }

/-- F1: `endOnly` owes no start at the destination. -/
theorem endOnly_refused : ¬ ReturnRule endOnly := by
  intro h
  have := (h capped 0 0 default "" false default default (by decide) (by decide) (by decide) (by decide) (by decide)
    (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))).2.2.2.2.1
  exact absurd this (by decide)

/-- F2: `countNamed` counts a round for a named return the caller did not count. -/
theorem countNamed_refused : ¬ ReturnRule countNamed := by
  intro h
  have hnc : ¬ Counts (failing.s.tasks.getD 0 default) 1 false := by
    rintro (h | ⟨h, -⟩)
    · exact absurd h (by decide)
    · exact h (by decide)
  have := (h failing 0 1 default "" false default default (by decide) (by decide) (by decide) (by decide) (by decide)
    (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun _ => by unfold Working; decide)).2.2.2.1 hnc
  exact absurd this (by decide)

/-- F3: `ignoreNonFix` does not return a failed tester. -/
theorem ignoreNonFix_refused : ¬ ReturnRule ignoreNonFix := by
  intro h
  have := (h testerFailing 0 0 default "" false default default (by decide) (by decide) (by decide) (by decide)
    (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))).2.1
  exact absurd this (by decide)

/-- `noOp` returns nothing. -/
theorem noOp_refused : ¬ ReturnRule noOp := by
  intro h
  have := (h failing 0 0 default "" false default default (by decide) (by decide) (by decide) (by decide) (by decide)
    (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))).2.1
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.ReviewModelSol.endOnly_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endOnly_refused
/-- info: 'Workflow.Faults.ReviewModelSol.countNamed_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms countNamed_refused
/-- info: 'Workflow.Faults.ReviewModelSol.ignoreNonFix_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ignoreNonFix_refused
/-- info: 'Workflow.Faults.ReviewModelSol.noOp_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noOp_refused

end Workflow.Faults.ReviewModelSol
