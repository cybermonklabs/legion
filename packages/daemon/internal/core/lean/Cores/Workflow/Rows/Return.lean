import Cores.Workflow.Rows.Frame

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

/-- `returnWork` past a return of inputs that does not apply, of a task whose work is not on main, with a place to
return to. -/
theorem returnWork_eq (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord)
    (hret : returnAttested st ti c = (false, st))
    (hm : onMain (st.s.tasks.getD ti default) = false)
    (hne : returnPlace (st.s.tasks.getD ti default) rt ≠ 0) :
    returnWork st ti rt c reason ended worked =
      let T := st.s.tasks.getD ti default
      let P := returnPlace T rt
      tailOf (leftFrom st T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
        { worked with result := ResultFailed, returnedTo := P } := by
  have hne' : (returnPlace (st.s.tasks.getD ti default) rt == 0) = false := by simpa using hne
  unfold returnWork tailOf
  simp only [Id.run_bind, hret, hm, hne', id_pure, id_run, id_bind, Bool.false_eq_true, ↓reduceIte]

/-- The on-main branch of `returnWork` before its move on: the task's own defect recorded, under its row's report key,
as a failure all on main (`allOnMain`), its row marked as `recordMergedDefects` marks one (the run, or no run, and the
join attempt of the failure), so no settle rejoins it for that failure, and the step's agent told once that its fail
stands (`tellFailStands`). -/
def ownMarked (st : Stepping) (T : Task) (c : Handoff) (worked : StepRecord) : Stepping :=
  let row := rowAt st.s.rows T.id T.«at» worked.role
  let er := entryRun st.s.runs T.id T.«at» worked.role
  let st := recordDefect st T T worked.role c.head c.summary worked.record row.reportKey true
  let st := { st with s.rows := putRow st.s.rows { row with
      mainFailureRecorded := true, mainFailureNoRun := !er.2, mainFailureEntry := er.1.entry,
      mainFailureAttempt := T.joinAttempt } }
  tellFailStands st T worked.role c.head worked.claim [T.id]

/-- `returnWork` past a return of inputs that does not apply, of a task whose work is on main: its own defect recorded
and its row marked (`ownMarked`), it goes on as after a pass (`goesOnFailed`). -/
theorem returnWork_onMain (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord)
    (hret : returnAttested st ti c = (false, st))
    (hm : onMain (st.s.tasks.getD ti default) = true) :
    returnWork st ti rt c reason ended worked =
      goesOnFailed (ownMarked st (st.s.tasks.getD ti default) c worked) ti c ended worked := by
  unfold returnWork ownMarked
  simp only [Id.run_bind, hret, hm, id_pure, id_run, id_bind, Bool.false_eq_true, ↓reduceIte]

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
