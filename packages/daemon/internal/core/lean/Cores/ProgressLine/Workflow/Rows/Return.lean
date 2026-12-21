import Cores.ProgressLine.Workflow.Rows.Frame

namespace ProgressLine
open _root_.Workflow

/-!
# The return of a failed step, read from the copy

`returnWork` (`step.go`), past its return of attested inputs, puts the task at the place
`returnPlace` answers, its count of returns raised, enters that place and ends the failed run.
`returnWork_eq` writes that part as `tailOf`, and `tailOf_spec` says what it leaves: the task at its
index keeps its place, count of returns and line as written, and the last effect is the run's
`end_step`.

`returnTarget_spec` reads `returnTarget` (`Stepping.lean`) as the rule's words: the first step place
before the task's of the type implementation, by `ImplBefore`, else 0.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The steps of the type implementation before a task's place -/

/-- Step `j` of `t`'s line (from 0; its place is `j + 1`) stands before `t`'s place and is of the type
implementation: neither the retro nor the merge. -/
def ImplBefore (t : Task) (j : Nat) : Prop :=
  j < t.line.length ∧ (j : Int) + 1 < t.«at».toInt ∧ (t.line.getD j default).implements = true ∧
    (t.line.getD j default).phase ≠ Retro ∧ (t.line.getD j default).phase ≠ Merging

/-- `returnTarget`'s loop from place `p`, over the steps `l` from there on: the first place before
`t`'s whose step is of the type implementation and is a step place. -/
def firstImpl (t : Task) : List LineStep → Int64 → Option Int64
  | [], _ => none
  | step :: rest, p =>
    if (!decide (p < t.«at»)) = true then none
    else if (step.implements && isStepPlace t p) = true then some p
    else firstImpl t rest (p + 1)

/-- One pass of `returnTarget`'s loop, as Lean compiles it. -/
def targetBody (t : Task) (step : LineStep) (s : Option Int64 × Int64) : Id (ForInStep (Option Int64 × Int64)) :=
  if (!decide (s.2 < t.«at»)) = true then pure (ForInStep.done (none, s.2))
  else if (step.implements && isStepPlace t s.2) = true then pure (ForInStep.done (some s.2, s.2))
  else pure (ForInStep.yield (none, s.2 + 1))

theorem targetLoop (t : Task) : ∀ (l : List LineStep) (p : Int64),
    (forIn l ((none : Option Int64), p) (targetBody t) : Id (Option Int64 × Int64)).1 = firstImpl t l p
  := by sorry

theorem returnTarget_eq (t : Task) : returnTarget t = (firstImpl t t.line 1).getD 0 := by sorry

/-! ## Places as numbers -/

theorem ofNat_toInt {k : Nat} (h : k < 2 ^ 63) : (Int64.ofNat k).toInt = (k : Int) := by sorry

theorem ofNat_succ (k : Nat) : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by sorry

theorem ofNat_succ_sub (k : Nat) : Int64.ofNat (k + 1) - 1 = Int64.ofNat k := by sorry

theorem ofNat_ne_zero {k : Nat} (h : k + 1 < 2 ^ 63) : Int64.ofNat (k + 1) ≠ 0 := by sorry

/-- Place `j + 1` of a line of fewer than `2 ^ 62` steps is step `j`. -/
theorem stepAt_place (t : Task) {j : Nat} (hj : j < t.line.length) (hN : t.line.length < 2 ^ 62) :
    stepAt t (Int64.ofNat (j + 1)) = (t.line.getD j default, true) := by sorry

/-- An element `getD` reads whose flag is set is an element of the list. -/
theorem mem_of_getD_implements {l : List LineStep} {i : Nat} (h : (l.getD i default).implements = true) :
    l.getD i default ∈ l := by sorry

/-- A task whose step at its own place is of the type implementation implements. -/
theorem implements_of_stepAt {t : Task} (h : (stepAt t t.«at»).1.implements = true) : implements t = true := by sorry

/-- A step place of a task stands at place 1 or later. -/
theorem at_ne_zero_of_stepAt {t : Task} (h : (stepAt t t.«at»).2 = true) : t.«at» ≠ 0 := by sorry

/-- What `firstImpl` finds from step `k` on, read as the rule: the first `ImplBefore` from `k` on,
or none where no step from `k` on is one. -/
theorem firstImpl_spec (t : Task) (hN : t.line.length < 2 ^ 62) : ∀ m k, t.line.length - k = m →
    (∀ q, firstImpl t (t.line.drop k) (Int64.ofNat (k + 1)) = some q →
      ∃ j, k ≤ j ∧ q = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧ ∀ i, k ≤ i → i < j → ¬ ImplBefore t i) ∧
    (firstImpl t (t.line.drop k) (Int64.ofNat (k + 1)) = none → ∀ j, k ≤ j → ¬ ImplBefore t j)
  := by sorry

/-- `returnTarget` read as the rule: the first step before the task's place of the type
implementation, where one stands there, and 0 where none does. -/
theorem returnTarget_spec (t : Task) (hN : t.line.length < 2 ^ 62) :
    ((∃ j, ImplBefore t j) →
      ∃ j, returnTarget t = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧ ∀ i < j, ¬ ImplBefore t i) ∧
    ((¬ ∃ j, ImplBefore t j) → returnTarget t = 0) := by sorry

/-! ## The tail of a return -/

/-- `returnWork` from where it has its place: it writes `t` at `ti`, enters it moved back, and ends the failed
run as `worked` says. -/
def tailOf (st : Stepping) (ti : Nat) (t : Task) (carried : Handoff) (reason : String) (ended : Notice)
    (worked : StepRecord) : Stepping :=
  (emit (enter { st with s.tasks := putTask st.s.tasks ti t } t true carried reason ended)
    { (default : Effect) with kind := EffectEndStep, step := worked }).2

theorem leftFrom_tasks (st : Stepping) (T : Task) (P : Int64) : (leftFrom st T P).s.tasks = st.s.tasks := by sorry

/-- `returnWork` past a return of inputs that does not apply, with a place to return to. -/
theorem returnWork_eq (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord)
    (hret : returnAttested st ti c = (false, st))
    (hne : returnPlace (st.s.tasks.getD ti default) rt ≠ 0) :
    returnWork st ti rt c reason ended worked =
      let T := st.s.tasks.getD ti default
      let P := returnPlace T rt
      tailOf (leftFrom st T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
        { worked with result := ResultFailed, returnedTo := P } := by sorry

theorem ids_put {a : List Task} {k : Nat} {u : Task} (h : (a.getD k default).id = u.id) :
    (putTask a k u).map (·.id) = a.map (·.id) := by sorry

/-- What `tailOf` leaves: the task at `ti` keeps the place, count of returns and line it was written with,
and the last effect is the run's `end_step`. -/
theorem tailOf_spec (st : Stepping) (ti : Nat) (t : Task) (c : Handoff) (reason : String) (ended : Notice)
    (w : StepRecord) (hti : ti < st.s.tasks.length) (hid : (st.s.tasks.getD ti default).id = t.id)
    (hfirst : (taskIndex st.s.tasks t.id).1 = ti) :
    key ((tailOf st ti t c reason ended w).s.tasks.getD ti default) = key t ∧
      ∃ i, (tailOf st ti t c reason ended w).effects.getLast? =
        some { (default : Effect) with id := i, kind := EffectEndStep, step := w } := by sorry

end Workflow.Rows

end ProgressLine
