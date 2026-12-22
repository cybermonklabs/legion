import Cores.Workflow.Rows.Frame

/-!
# The return of a failed step, read from the copy

`returnWork` (`step.go`), past its return of attested inputs, puts the task at the place
`returnPlace` answers, its count of returns raised, enters that place and ends the failed run.
`returnWork_eq` writes that part as `tailOf`, and `tailOf_spec` says what it leaves: the task at its
index keeps its place, count of returns and line as written, and the last effect is the run's
`end_step`.

`returnTarget_spec` reads the return rule: an attesting step returns to the last preceding
implementation step, an ordinary step to the first, and both use 0 when no such step stands.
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

def PreferredImplementation (last : Bool) (i j : Nat) : Prop :=
  if last then j < i else i < j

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

/-- The selector finds the preferred implementation in the suffix, or finds none exactly when the
suffix has no implementation before the reporting place. -/
theorem implementationBefore_spec (t : Task) (last : Bool) (hN : t.line.length < 2 ^ 62) :
    ∀ m k, t.line.length - k = m →
    (∀ q, implementationBefore t last (t.line.drop k) (Int64.ofNat (k + 1)) = some q →
      ∃ j, k ≤ j ∧ q = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧
        ∀ i, k ≤ i → PreferredImplementation last i j → ¬ ImplBefore t i) ∧
    (implementationBefore t last (t.line.drop k) (Int64.ofNat (k + 1)) = none →
      ∀ j, k ≤ j → ¬ ImplBefore t j)
  | m, k, hm => by
    by_cases hk : k < t.line.length
    · have hdrop : t.line.drop k = t.line.getD k default :: t.line.drop (k + 1) := by
        rw [List.drop_eq_getElem_cons hk]
        simp [List.getD_eq_getElem?_getD, hk]
      rw [hdrop]
      have hp : (Int64.ofNat (k + 1)).toInt = (k : Int) + 1 := by
        rw [ofNat_toInt (by omega)]
        push_cast
        rfl
      by_cases hP : Int64.ofNat (k + 1) < t.«at»
      · have hlt : (k : Int) + 1 < t.«at».toInt := by
          simpa only [Int64.lt_iff_toInt_lt, hp] using hP
        let tail := implementationBefore t last (t.line.drop (k + 1)) (Int64.ofNat (k + 1 + 1))
        obtain ⟨ihSome, ihNone⟩ := implementationBefore_spec t last hN (m - 1) (k + 1) (by omega)
        change (∀ q, tail = some q → _) at ihSome
        change (tail = none → _) at ihNone
        let good := (t.line.getD k default).implements && isStepPlace t (Int64.ofNat (k + 1))
        have hg : good = true ↔ ImplBefore t k := by
          simp only [good, ImplBefore, hk, hlt, isStepPlace, stepAt_place t hk hN,
            Bool.and_eq_true, Bool.true_and, bne_iff_ne, ne_eq, true_and, and_assoc]
        have hsel :
            implementationBefore t last (t.line.getD k default :: t.line.drop (k + 1)) (Int64.ofNat (k + 1)) =
              if last then tail.or (if good then some (Int64.ofNat (k + 1)) else none)
              else (if good then some (Int64.ofNat (k + 1)) else none).or tail := by
          simp only [implementationBefore, hP, ↓reduceIte, ofNat_succ, good, tail]
        rw [hsel]
        have skipHead : ∀ q, tail = some q → (last = true ∨ good = false) →
            ∃ j, k ≤ j ∧ q = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧
              ∀ i, k ≤ i → PreferredImplementation last i j → ¬ ImplBefore t i := by
          intro q hq hskip
          obtain ⟨j, hj, eq, himpl, hbest⟩ := ihSome q hq
          refine ⟨j, by omega, eq, himpl, fun i hi hpref => ?_⟩
          by_cases he : i = k
          · subst i
            rcases hskip with hlast | hbad
            · simp [PreferredImplementation, hlast] at hpref
              omega
            · exact fun h => Bool.noConfusion (hbad.symm.trans (hg.mpr h))
          · exact hbest i (by omega) hpref
        have takeHead : good = true → (last = false ∨ tail = none) →
            ∀ q, some (Int64.ofNat (k + 1)) = some q →
              ∃ j, k ≤ j ∧ q = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧
                ∀ i, k ≤ i → PreferredImplementation last i j → ¬ ImplBefore t i := by
          intro hgood htake q hq
          cases hq
          refine ⟨k, Nat.le_refl _, rfl, hg.mp hgood, fun i hi hpref => ?_⟩
          rcases htake with hfirst | hnone
          · simp [PreferredImplementation, hfirst] at hpref
            omega
          · apply ihNone hnone i
            cases last <;> simp [PreferredImplementation] at hpref <;> omega
        have noHead : good = false → tail = none → ∀ i, k ≤ i → ¬ ImplBefore t i := by
          intro hbad hnone i hi hiImpl
          by_cases he : i = k
          · subst i
            exact Bool.noConfusion (hbad.symm.trans (hg.mpr hiImpl))
          · exact ihNone hnone i (by omega) hiImpl
        cases last
        · cases hg' : good
          · simp only [hg', Bool.false_eq_true, ↓reduceIte, Option.none_or]
            exact ⟨fun q hq => skipHead q hq (Or.inr hg'), noHead hg'⟩
          · exact ⟨fun q hq => takeHead hg' (Or.inl rfl) q (by simpa [hg'] using hq),
              fun h => by simp [hg'] at h⟩
        · cases ht : tail with
          | some v =>
            exact ⟨fun q hq => skipHead q (by simpa [ht] using hq) (Or.inl rfl), fun h => by simp [ht] at h⟩
          | none =>
            cases hg' : good
            · exact ⟨fun q hq => by simp [ht, hg'] at hq, fun _ => noHead hg' ht⟩
            · exact ⟨fun q hq => takeHead hg' (Or.inr ht) q (by simpa [ht, hg'] using hq),
                fun h => by simp [ht, hg'] at h⟩
      · simp only [implementationBefore, hP, ↓reduceIte]
        refine ⟨(fun _ h => by cases h), fun _ j hj hb => ?_⟩
        apply hP
        rw [Int64.lt_iff_toInt_lt, hp]
        have := hb.2.1
        omega
    · rw [List.drop_eq_nil_of_le (show t.line.length ≤ k by omega)]
      refine ⟨(fun _ h => by cases h), fun _ j hj hb => ?_⟩
      have := hb.1
      omega

theorem returnTarget_eq (t : Task) :
    returnTarget t = (implementationBefore t (stepAt t t.«at»).1.attests t.line 1).getD 0 := rfl

/-- The destination is the last prior implementation for attesting work, and the first otherwise. -/
theorem returnTarget_spec (t : Task) (hN : t.line.length < 2 ^ 62) :
    ((∃ j, ImplBefore t j) →
      ∃ j, returnTarget t = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧
        ∀ i, PreferredImplementation (stepAt t t.«at»).1.attests i j → ¬ ImplBefore t i) ∧
    ((¬ ∃ j, ImplBefore t j) → returnTarget t = 0) := by
  obtain ⟨h1, h2⟩ := implementationBefore_spec t (stepAt t t.«at»).1.attests hN _ 0 rfl
  simp only [List.drop_zero, Nat.zero_add] at h1 h2
  have hone : Int64.ofNat 1 = 1 := rfl
  rw [hone] at h1 h2
  unfold returnTarget
  cases hf : implementationBefore t (stepAt t t.«at»).1.attests t.line 1 with
  | none =>
    exact ⟨fun ⟨j, hj⟩ => absurd hj (h2 hf j (Nat.zero_le j)), fun _ => rfl⟩
  | some q =>
    obtain ⟨j, -, hq, hjb, hbest⟩ := h1 q hf
    exact ⟨fun _ => ⟨j, hq, hjb, fun i => hbest i (Nat.zero_le i)⟩, fun h => absurd ⟨j, hjb⟩ h⟩

theorem returnTarget_zero_iff (t : Task) (hN : t.line.length < 2 ^ 62) :
    returnTarget t = 0 ↔ ¬ ∃ j, ImplBefore t j := by
  obtain ⟨hsome, hnone⟩ := returnTarget_spec t hN
  refine ⟨?_, hnone⟩
  intro hzero hex
  obtain ⟨j, hj, hb, -⟩ := hsome hex
  have hjBound : j + 1 < 2 ^ 63 := by have := hb.1; omega
  exact ofNat_ne_zero hjBound (hj.symm.trans hzero)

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

/-- The listed-only failure has no own-return suffix. Its failed run ends only on entry to the wait. -/
theorem returnWork_held {st prefix : Stepping} (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) (hret : returnAttested st ti c = (true, prefix)) :
    returnWork st ti rt c reason ended worked =
      if (st.s.tasks.getD ti default).wait = WaitAttestation then prefix
      else (emit prefix { (default : Effect) with kind := EffectEndStep,
        step := { worked with result := ResultFailed } }).2 := by
  by_cases hw : (st.s.tasks.getD ti default).wait = WaitAttestation
  · simp [returnWork, hret, hw]
  · have hb := beq_eq_false_iff_ne.mpr hw
    simp [returnWork, hret, hw, hb]

/-- An own return adds its suffix after any listed inputs that have already returned or waited. -/
theorem returnWork_after_inputs {st prefix : Stepping} (ti : Nat) (rt : Int64) (c : Handoff)
    (reason : String) (ended : Notice) (worked : StepRecord)
    (hret : returnAttested st ti c = (false, prefix))
    (hne : returnPlace (prefix.s.tasks.getD ti default) rt ≠ 0) :
    returnWork st ti rt c reason ended worked =
      let T := prefix.s.tasks.getD ti default
      let P := returnPlace T rt
      tailOf (leftFrom prefix T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
        { worked with result := ResultFailed, returnedTo := P } := by
  have hne' : (returnPlace (prefix.s.tasks.getD ti default) rt == 0) = false := by simpa using hne
  unfold returnWork tailOf
  simp only [Id.run_bind, hret, hne', id_pure, id_run, id_bind, Bool.false_eq_true, ↓reduceIte]

/-- `returnWork` past a return of inputs that does not apply, with a place to return to. -/
theorem returnWork_eq (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord)
    (hret : returnAttested st ti c = (false, st))
    (hne : returnPlace (st.s.tasks.getD ti default) rt ≠ 0) :
    returnWork st ti rt c reason ended worked =
      let T := st.s.tasks.getD ti default
      let P := returnPlace T rt
      tailOf (leftFrom st T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
        { worked with result := ResultFailed, returnedTo := P } := by
  have hne' : (returnPlace (st.s.tasks.getD ti default) rt == 0) = false := by simpa using hne
  unfold returnWork tailOf
  simp only [Id.run_bind, hret, hne', id_pure, id_run, id_bind, Bool.false_eq_true, ↓reduceIte]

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
