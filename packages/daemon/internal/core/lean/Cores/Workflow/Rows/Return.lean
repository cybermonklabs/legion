import Cores.Workflow.Rows.Frame

/-!
# The return of a failed step, read from the copy

`returnWork` (`step.go`), past its return of attested inputs, stamps the early failed row before
routing. It either goes on without counting a return, goes back to the last implementation after
a failed rerun, or goes back to `returnPlace`. `returnWork_goesOn_eq` and `returnWork_eq` give the
entry and failed end for these routes; `tailOf_spec` describes the counted return.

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
  | [], _ => rfl
  | step :: rest, p => by
    rw [List.forIn_cons]
    by_cases h1 : (!decide (p < t.«at»)) = true
    · simp only [targetBody, firstImpl, h1, ↓reduceIte]
      rfl
    · by_cases h2 : (step.implements && isStepPlace t p) = true
      · simp only [targetBody, firstImpl, h1, h2, ↓reduceIte, Bool.false_eq_true]
        rfl
      · simp only [targetBody, firstImpl, h1, h2, ↓reduceIte, Bool.false_eq_true]
        exact targetLoop t rest (p + 1)

theorem returnTarget_eq (t : Task) : returnTarget t = (firstImpl t t.line 1).getD 0 := by
  have e : ∀ f, f = targetBody t →
      (forIn t.line ((none : Option Int64), (1 : Int64)) f : Id (Option Int64 × Int64)).run.1 = firstImpl t t.line 1 := by
    rintro f rfl
    exact targetLoop t t.line 1
  unfold returnTarget
  simp only [Id.run_bind]
  rw [e]
  · cases firstImpl t t.line 1 <;> rfl
  · rfl

/-! ## Places as numbers -/

theorem ofNat_toInt {k : Nat} (h : k < 2 ^ 63) : (Int64.ofNat k).toInt = (k : Int) := by
  rw [Int64.toInt_ofNat_of_lt h]

theorem ofNat_succ (k : Nat) : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
  rw [Int64.ofNat_add (k + 1) 1]
  rfl

theorem ofNat_succ_sub (k : Nat) : Int64.ofNat (k + 1) - 1 = Int64.ofNat k := by
  rw [Int64.ofNat_add]
  simp

theorem ofNat_ne_zero {k : Nat} (h : k + 1 < 2 ^ 63) : Int64.ofNat (k + 1) ≠ 0 := by
  intro h0
  have := congrArg Int64.toInt h0
  rw [ofNat_toInt h] at this
  simp at this
  omega

/-- Place `j + 1` of a line of fewer than `2 ^ 62` steps is step `j`. -/
theorem stepAt_place (t : Task) {j : Nat} (hj : j < t.line.length) (hN : t.line.length < 2 ^ 62) :
    stepAt t (Int64.ofNat (j + 1)) = (t.line.getD j default, true) := by
  unfold stepAt
  have h1 : ¬ Int64.ofNat (j + 1) < 1 := by
    rw [Int64.lt_iff_toInt_lt, ofNat_toInt (by omega), Int64.toInt_one]
    omega
  have h2 : ¬ Int64.ofNat (j + 1) > Int64.ofNat t.line.length := by
    show ¬ Int64.ofNat t.line.length < Int64.ofNat (j + 1)
    rw [Int64.lt_iff_toInt_lt, ofNat_toInt (by omega), ofNat_toInt (by omega)]
    omega
  simp only [h1, h2, decide_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, ofNat_succ_sub,
    Int64.toNatClampNeg_ofNat_of_lt (show j < 2 ^ 63 by omega)]

/-- An element `getD` reads whose flag is set is an element of the list. -/
theorem mem_of_getD_implements {l : List LineStep} {i : Nat} (h : (l.getD i default).implements = true) :
    l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD] at h ⊢
  cases hi : l[i]? with
  | none => rw [hi] at h; exact absurd h (by decide)
  | some x => simpa using List.mem_of_getElem? hi

/-- A task whose step at its own place is of the type implementation implements. -/
theorem implements_of_stepAt {t : Task} (h : (stepAt t t.«at»).1.implements = true) : implements t = true := by
  unfold implements
  rw [List.any_eq_true]
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · exact ⟨_, mem_of_getD_implements h, h⟩

/-- A step place of a task stands at place 1 or later. -/
theorem at_ne_zero_of_stepAt {t : Task} (h : (stepAt t t.«at»).2 = true) : t.«at» ≠ 0 := by
  intro h0
  unfold stepAt at h
  rw [h0] at h
  simp at h

/-- What `firstImpl` finds from step `k` on, read as the rule: the first `ImplBefore` from `k` on,
or none where no step from `k` on is one. -/
theorem firstImpl_spec (t : Task) (hN : t.line.length < 2 ^ 62) : ∀ m k, t.line.length - k = m →
    (∀ q, firstImpl t (t.line.drop k) (Int64.ofNat (k + 1)) = some q →
      ∃ j, k ≤ j ∧ q = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧ ∀ i, k ≤ i → i < j → ¬ ImplBefore t i) ∧
    (firstImpl t (t.line.drop k) (Int64.ofNat (k + 1)) = none → ∀ j, k ≤ j → ¬ ImplBefore t j)
  | m, k, hm => by
    by_cases hk : k < t.line.length
    · have hdrop : t.line.drop k = t.line.getD k default :: t.line.drop (k + 1) := by
        rw [List.drop_eq_getElem_cons hk]
        simp [List.getD_eq_getElem?_getD, hk]
      rw [hdrop]
      have hp : (Int64.ofNat (k + 1)).toInt = (k : Int) + 1 := by rw [ofNat_toInt (by omega)]; push_cast; rfl
      have hstep := stepAt_place t hk hN
      by_cases hP : Int64.ofNat (k + 1) < t.«at»
      · have hlt : (k : Int) + 1 < t.«at».toInt := by
          rw [Int64.lt_iff_toInt_lt, hp] at hP
          exact hP
        by_cases h2 : ((t.line.getD k default).implements && isStepPlace t (Int64.ofNat (k + 1))) = true
        · have hk' : ImplBefore t k := by
            simp only [Bool.and_eq_true, isStepPlace, hstep, Bool.true_and, bne_iff_ne, ne_eq] at h2
            exact ⟨hk, hlt, h2.1, h2.2.1, h2.2.2⟩
          have hf : firstImpl t (t.line.getD k default :: t.line.drop (k + 1)) (Int64.ofNat (k + 1)) =
              some (Int64.ofNat (k + 1)) := by
            simp only [firstImpl, hP, decide_true, Bool.not_true, Bool.false_eq_true, ↓reduceIte, h2]
          rw [hf]
          refine ⟨fun q hq => ?_, fun hn => by cases hn⟩
          cases hq
          exact ⟨k, Nat.le_refl k, rfl, hk', fun i hi hij => absurd hij (by omega)⟩
        · have hk' : ¬ ImplBefore t k := by
            intro hb
            apply h2
            simp only [Bool.and_eq_true, isStepPlace, hstep, Bool.true_and, bne_iff_ne, ne_eq]
            exact ⟨hb.2.2.1, hb.2.2.2.1, hb.2.2.2.2⟩
          have hf : firstImpl t (t.line.getD k default :: t.line.drop (k + 1)) (Int64.ofNat (k + 1)) =
              firstImpl t (t.line.drop (k + 1)) (Int64.ofNat (k + 1 + 1)) := by
            simp only [firstImpl, hP, decide_true, Bool.not_true, Bool.false_eq_true, ↓reduceIte, h2]
            rw [ofNat_succ]
          rw [hf]
          obtain ⟨ih1, ih2⟩ := firstImpl_spec t hN (m - 1) (k + 1) (by omega)
          refine ⟨fun q hq => ?_, fun hn j hj => ?_⟩
          · obtain ⟨j, hj, hq, hjb, hfirst⟩ := ih1 q hq
            refine ⟨j, by omega, hq, hjb, fun i hi hij => ?_⟩
            by_cases hik : i = k
            · subst hik; exact hk'
            · exact hfirst i (by omega) hij
          · by_cases hjk : j = k
            · subst hjk; exact hk'
            · exact ih2 hn j (by omega)
      · have hf : firstImpl t (t.line.getD k default :: t.line.drop (k + 1)) (Int64.ofNat (k + 1)) = none := by
          simp only [firstImpl, hP, decide_false, Bool.not_false, ↓reduceIte]
        rw [hf]
        refine ⟨fun q hq => (by cases hq), fun _ j hj hb => ?_⟩
        have hjb := hb.2.1
        apply hP
        rw [Int64.lt_iff_toInt_lt, hp]
        omega
    · have : t.line.drop k = [] := List.drop_eq_nil_of_le (by omega)
      rw [this]
      refine ⟨fun q hq => (by simp [firstImpl] at hq), fun _ j hj hb => ?_⟩
      have := hb.1
      omega

/-- `returnTarget` read as the rule: the first step before the task's place of the type
implementation, where one stands there, and 0 where none does. -/
theorem returnTarget_spec (t : Task) (hN : t.line.length < 2 ^ 62) :
    ((∃ j, ImplBefore t j) →
      ∃ j, returnTarget t = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧ ∀ i < j, ¬ ImplBefore t i) ∧
    ((¬ ∃ j, ImplBefore t j) → returnTarget t = 0) := by
  obtain ⟨h1, h2⟩ := firstImpl_spec t hN _ 0 rfl
  simp only [List.drop_zero, Nat.zero_add] at h1 h2
  rw [returnTarget_eq]
  have hone : Int64.ofNat 1 = 1 := rfl
  rw [hone] at h1 h2
  cases hf : firstImpl t t.line 1 with
  | none =>
    refine ⟨fun ⟨j, hj⟩ => absurd hj (h2 hf j (Nat.zero_le j)), fun _ => rfl⟩
  | some q =>
    obtain ⟨j, -, hq, hjb, hfirst⟩ := h1 q hf
    exact ⟨fun _ => ⟨j, by simp [hq], hjb, fun i hij => hfirst i (Nat.zero_le i) hij⟩, fun h => absurd ⟨j, hjb⟩ h⟩

/-- A failure that goes on has an implementation step strictly after it. An earlier implementation
would be a return target, and the current attesting step is not implementation. -/
theorem goesOn_next_ok {s : State} {t : Task} {rt : Int64}
    (hsteps : ∀ step ∈ t.line, step.implements = true →
      step.phase ≠ Accepting ∧ step.phase ≠ Retro ∧ step.phase ≠ Merging ∧ step.attests = false)
    (hN : t.line.length < 2 ^ 62) (hgo : goesOn s t rt (returnPlace t rt) = true) :
    (stepAt t (t.«at» + 1)).2 = true := by
  simp only [goesOn, Bool.and_eq_true, beq_iff_eq] at hgo
  obtain ⟨⟨⟨⟨⟨-, hrt⟩, hown⟩, hi⟩, hp⟩, ha⟩ := hgo
  have hok : (stepAt t t.«at»).2 = true := by
    cases he : stepAt t t.«at» with
    | mk step ok =>
      simp only [isStepPlace, he, Bool.and_eq_true] at hp
      exact hp.1.1
  have hpos : 1 ≤ t.«at».toInt := by
    unfold stepAt at hok
    split at hok
    · contradiction
    · rename_i hc
      simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Int64.not_lt] at hc
      simpa only [Int64.le_iff_toInt_le, Int64.toInt_one] using hc.1
  have hi' : t.line.any (·.implements) = true := hi
  obtain ⟨step, hmem, himp⟩ := List.any_eq_true.mp hi'
  obtain ⟨j, hj, hs⟩ := List.getElem_of_mem hmem
  obtain ⟨-, hretro, hmerge, hatt⟩ := hsteps step hmem himp
  have hget : t.line.getD j default = step := by
    simpa [List.getD_eq_getElem?_getD, hj] using hs
  have hn : ¬ (j : Int) + 1 < t.«at».toInt := by
    intro hb
    have hbefore : ImplBefore t j := ⟨hj, hb, by rw [hget]; exact himp,
      by rw [hget]; exact hretro, by rw [hget]; exact hmerge⟩
    obtain ⟨q, hq, hbq, -⟩ := (returnTarget_spec t hN).1 ⟨j, hbefore⟩
    have hnz : (returnTarget t != 0) = true := by
      rw [hq]
      simpa using ofNat_ne_zero (k := q) (by have := hbq.1; omega)
    have htarget : returnPlace t rt = returnTarget t := by
      rw [hrt]
      simp [returnPlace, hnz]
    have hqAt : Int64.ofNat (q + 1) = t.«at» := hq.symm.trans (htarget.symm.trans hown)
    have hInt := congrArg Int64.toInt hqAt
    rw [ofNat_toInt (by have := hbq.1; omega)] at hInt
    have := hbq.2.1
    omega
  have hne : t.«at».toInt ≠ (j : Int) + 1 := by
    intro he
    have hpj : t.«at» = Int64.ofNat (j + 1) := by
      apply Int64.toInt_inj.mp
      rw [ofNat_toInt (by omega)]
      omega
    rw [hpj, stepAt_place t hj hN, hget, hatt] at ha
    contradiction
  let k := (t.«at».toInt - 1).toNat
  have hk : (k : Int) + 1 = t.«at».toInt := by dsimp [k]; omega
  have hnext : k + 1 < t.line.length := by omega
  have hcur : t.«at» = Int64.ofNat (k + 1) := by
    apply Int64.toInt_inj.mp
    rw [ofNat_toInt (by omega)]
    omega
  rw [hcur, ofNat_succ, stepAt_place t hnext hN]

/-! ## The tail of a return -/

/-- `returnWork` from where it has its place: it writes `t` at `ti`, enters it moved back, and ends the failed
run as `worked` says. -/
def tailOf (st : Stepping) (ti : Nat) (t : Task) (carried : Handoff) (reason : String) (ended : Notice)
    (worked : StepRecord) : Stepping :=
  (emit (enter { st with s.tasks := putTask st.s.tasks ti t } t true carried reason ended)
    { (default : Effect) with kind := EffectEndStep, step := worked }).2

theorem leftFrom_tasks (st : Stepping) (T : Task) (P : Int64) : (leftFrom st T P).s.tasks = st.s.tasks := by
  unfold leftFrom
  split
  · exact mootOwed_tasks _ _ _
  · rfl

/-- The early-step failure is recorded before entry or route selection and changes only rows. -/
def earlyFailureBase (st : Stepping) (T : Task) : Stepping :=
  let row := rowAt st.s.rows T.id T.«at» (stepAt T T.«at»).1.role
  if earlyAttesting st.s T T.«at» && row.verdict != VerdictFail then
    { st with s.rows := putRow st.s.rows { row with verdict := VerdictFail } }
  else st

theorem earlyFailureBase_eq (st : Stepping) (T : Task) :
    ∃ rows, earlyFailureBase st T = { st with s.rows := rows } := by
  unfold earlyFailureBase
  dsimp only
  split <;> exact ⟨_, rfl⟩

@[simp] theorem earlyFailureBase_tasks (st : Stepping) (T : Task) :
    (earlyFailureBase st T).s.tasks = st.s.tasks := by
  obtain ⟨_, h⟩ := earlyFailureBase_eq st T
  rw [h]

@[simp] theorem earlyFailureBase_effects (st : Stepping) (T : Task) :
    (earlyFailureBase st T).effects = st.effects := by
  obtain ⟨_, h⟩ := earlyFailureBase_eq st T
  rw [h]

/-- Only a failure with no explicit target can take the rerun route. -/
def returnAgain (st : Stepping) (T : Task) (rt : Int64) : Bool :=
  rt == 0 && rerunning (earlyFailureBase st T).s T

/-- Forward routing is the ordinary go-on test, unless this is a counted rerun failure. -/
def returnGoesOn (st : Stepping) (T : Task) (rt : Int64) : Bool :=
  !returnAgain st T rt && goesOn st.s T rt (returnPlace T rt)

/-- The destination of a counted failure, whether an ordinary return or a rerun failure. -/
def returnDestination (st : Stepping) (T : Task) (rt : Int64) : Int64 :=
  if returnAgain st T rt then lastImplementation T else returnPlace T rt

theorem goesOn_earlyFailureBase (st : Stepping) (T : Task) (rt : Int64) :
    goesOn (earlyFailureBase st T).s T rt (returnPlace T rt) =
      goesOn st.s T rt (returnPlace T rt) := by
  obtain ⟨_, h⟩ := earlyFailureBase_eq st T
  rw [h]
  rfl

/-- A failure that goes on leaves its old place, enters the next one without counting a return,
and ends the failed run without writing a return place. -/
def goOnTail (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) (ended : Notice)
    (worked : StepRecord) : Stepping :=
  let T := st.s.tasks.getD ti default
  let L := leftFrom st T (T.«at» + 1)
  let U := { T with wait := "", «at» := T.«at» + 1 }
  (emit (enter { L with s.tasks := putTask L.s.tasks ti U } U false c reason ended)
    { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }).2

/-- A counted return enters from the stamped base and records its destination on the failed end. -/
def backTail (B : Stepping) (ti : Nat) (T : Task) (P : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Stepping :=
  tailOf (leftFrom B T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
    { worked with result := ResultFailed, returnedTo := P }

/-- The normal return routes from the stamped base, retaining the entry and failed end of each route. -/
theorem returnWork_moves (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord)
    (hret : returnAttested st ti c = (false, st))
    (hne : returnPlace (st.s.tasks.getD ti default) rt ≠ 0) :
    let T := st.s.tasks.getD ti default
    let B := earlyFailureBase st T
    returnWork st ti rt c reason ended worked =
      (if returnGoesOn st T rt then goOnTail B ti c reason ended worked else
        let P := returnDestination st T rt
        tailOf (leftFrom B T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
          { worked with result := ResultFailed, returnedTo := P }) := by
  dsimp only
  let T := st.s.tasks.getD ti default
  let row := rowAt st.s.rows T.id T.«at» (stepAt T T.«at»).1.role
  have hzero : (returnPlace (st.s.tasks.getD ti default) rt == 0) = false := by simpa using hne
  let drive (B : Stepping) (again go : Bool) : Stepping := Id.run do
    let mut target := returnPlace T rt
    let back := again || !go
    if again then
      target := lastImplementation T
    else if !back then
      target := T.«at» + 1
    let base := leftFrom B T target
    let mut task := { T with wait := "" }
    let mut failed := { worked with result := ResultFailed }
    if back then
      failed := { failed with returnedTo := target }
      task := { task with pass := task.pass + 1 }
    task := { task with «at» := target }
    let entered := enter { base with s.tasks := putTask base.s.tasks ti task }
      task back c reason ended
    return (emit entered { (default : Effect) with kind := EffectEndStep, step := failed }).2
  have route (B : Stepping) (again go : Bool) (ht : B.s.tasks.getD ti default = T) :
      drive B again go =
        if !again && go then goOnTail B ti c reason ended worked else
          let P := if again then lastImplementation T else returnPlace T rt
          tailOf (leftFrom B T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
            { worked with result := ResultFailed, returnedTo := P } := by
    cases again <;> cases go <;>
      simp only [Bool.not_false, Bool.not_true, Bool.true_and, Bool.false_and,
        Bool.false_eq_true, ↓reduceIte, goOnTail, tailOf, ht] <;> rfl
  have runEq : returnWork st ti rt c reason ended worked =
      drive (earlyFailureBase st T) (returnAgain st T rt)
        (goesOn (earlyFailureBase st T).s T rt (returnPlace T rt)) := by
    unfold returnWork returnAgain earlyFailureBase
    rw [hret]
    simp only [Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, hzero]
    cases he : earlyAttesting st.s T T.«at» <;>
      cases hv : (row.verdict != VerdictFail) <;>
      simp only [T, row, he, hv, Bool.false_eq_true, Bool.true_and, Bool.false_and, ↓reduceIte] <;> rfl
  rw [runEq, goesOn_earlyFailureBase]
  exact route (earlyFailureBase st T) (returnAgain st T rt)
    (goesOn st.s T rt (returnPlace T rt)) (by rw [earlyFailureBase_tasks])

theorem returnWork_goesOn_eq (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord)
    (hret : returnAttested st ti c = (false, st))
    (hne : returnPlace (st.s.tasks.getD ti default) rt ≠ 0)
    (hgo : returnGoesOn st (st.s.tasks.getD ti default) rt = true) :
    returnWork st ti rt c reason ended worked =
      goOnTail (earlyFailureBase st (st.s.tasks.getD ti default)) ti c reason ended worked := by
  have h := returnWork_moves st ti rt c reason ended worked hret hne
  simpa only [hgo, ↓reduceIte] using h

theorem returnWork_eq (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord)
    (hret : returnAttested st ti c = (false, st))
    (hne : returnPlace (st.s.tasks.getD ti default) rt ≠ 0)
    (hgo : returnGoesOn st (st.s.tasks.getD ti default) rt = false) :
    returnWork st ti rt c reason ended worked =
      let T := st.s.tasks.getD ti default
      let P := returnDestination st T rt
      tailOf (leftFrom (earlyFailureBase st T) T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
        { worked with result := ResultFailed, returnedTo := P } := by
  have h := returnWork_moves st ti rt c reason ended worked hret hne
  simpa only [hgo, Bool.false_eq_true, ↓reduceIte] using h

theorem ids_put {a : List Task} {k : Nat} {u : Task} (h : (a.getD k default).id = u.id) :
    (putTask a k u).map (·.id) = a.map (·.id) := by
  unfold putTask
  rw [List.map_set]
  by_cases hk : k < a.length
  · apply List.ext_getElem (by simp)
    intro n h1 h2
    simp only [List.getElem_set, List.getElem_map]
    split
    · subst_vars
      simp [← h, List.getD_eq_getElem?_getD, hk]
    · rfl
  · simp only [List.length_map, Nat.not_lt] at hk ⊢
    exact List.set_eq_of_length_le (by simpa using hk)

/-- What `tailOf` leaves: the task at `ti` keeps the place, count of returns and line it was written with,
and the last effect is the run's `end_step`. -/
theorem tailOf_spec (st : Stepping) (ti : Nat) (t : Task) (c : Handoff) (reason : String) (ended : Notice)
    (w : StepRecord) (hti : ti < st.s.tasks.length) (hid : (st.s.tasks.getD ti default).id = t.id)
    (hfirst : (taskIndex st.s.tasks t.id).1 = ti) :
    key ((tailOf st ti t c reason ended w).s.tasks.getD ti default) = key t ∧
      ∃ i, (tailOf st ti t c reason ended w).effects.getLast? =
        some { (default : Effect) with id := i, kind := EffectEndStep, step := w } := by
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks ti t }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put hid
  have hidx : (taskIndex st1.s.tasks t.id).1 = ti := by rw [taskIndex_of_ids t.id hids, hfirst]
  have hget : st1.s.tasks.getD ti default = t := by
    show (putTask st.s.tasks ti t).getD ti default = t
    simp [putTask, List.getD_eq_getElem?_getD, hti]
  have hframe := enter_frame st1 t true c reason ended (by rw [hidx, hget])
  rw [hidx] at hframe
  unfold tailOf
  refine ⟨?_, (enter st1 t true c reason ended).s.lastEffect + 1, ?_⟩
  · show key ((emit (enter st1 t true c reason ended) _).2.s.tasks.getD ti default) = key t
    rw [emit_tasks, hframe.key_eq ti, hget]
  · simp [emit]
    rfl

end Workflow.Rows
