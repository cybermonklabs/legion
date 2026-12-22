import Cores.Workflow.SupersedingRules

/-!
# Where a report stands, read from doc.go

doc.go's "Where a task stands" (lines 409-420), the scope of a report (402-407), the worker of rule 7 (444-448), the
phase a report is of (rule 9, 458-462), a report that left its phase (rule 10, 463-469) and the late review (rule 14b,
490-494), each stated from those words as our own definition, so the case predicates of `valid_report_advances` can
read the rule rather than the copy.

- `<copyFn>_rule`: our definition equals the copy's function that `report` reads, for every input: `stepAt_rule`,
  `isStepPlace_rule`, `standing_rule`, `stoodAt_rule`, `runsAt_rule`, `rolePlace_rule`, `stepOfRole_rule`,
  `entryRun_rule`, `ownRunOn_rule`, `roleEntryRun_rule`, `rowAt_rule`, `taskIndex_rule`, `claimOf_rule`,
  `reportedRun_rule`, `reportedPhase_rule`, `scopeTask_rule`, `ranUnreported_rule`, `leftItsPhase_rule`; and `report`'s
  own lines for `current`, `(entry, ran)`, `checked`, `row` and `worker` (`current_rule`, `entry_rule`, `checked_rule`,
  `row_rule`, `worker_rule`).
- Rule 14b (doc.go:490-494): the late review reads T's own run and row. The copy follows it since LEGION's ruling of
  2026-12-15 (`lateReviewReport_rule`, `other_task_never_late`); `Faults/LateReviewAnyTask.lean` plants the reading it
  had before, which let another task's reviewer row decide a report on T.
- Rule 12 (doc.go:471-472): no task stops, so no report is late to a stopped step. The copy has no such reading at this
  base, and the `lateRest` of `ProofsBase.lean` (its `TaskStopped` and `TASK_STOPPED`) has no counterpart to prove;
  its parts that rules 10 and 13 still read (`stoodAt`, `stepOfRole`, `isStepPlace`, `ranUnreported`) are here.
- Where doc.go names no value, the readings take the copy's and say so in their docstrings: phase(T) of a running task
  at no place of its line is admitted, a task state doc.go does not name is done, and of runs of equal entries the
  first in Runs' order is taken.
- Each definition reaches a case other than its default on a concrete state (the `example`s by `decide +kernel`).
-/

namespace Workflow.CaseRules

set_option linter.unusedSimpArgs false

/-! ## The loops the copy writes, as list functions -/

section Loops

variable {α β γ : Type}

theorem forIn_congr (l : List α) (init : β) {f g : α → β → Id (ForInStep β)} (h : ∀ a b, f a b = g a b) :
    forIn l init f = forIn l init g := by
  rw [funext fun a => funext fun b => h a b]

/-- A loop that returns at the first element `c` holds of. -/
theorem forIn_find (c : α → Bool) (f : α → γ) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option γ), ()) fun a _ =>
      if c a = true then pure (ForInStep.done (some (f a), ())) else pure (ForInStep.yield (none, ()))) =
      ((l.find? c).map f, ())
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp [h]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, List.find?_cons]
      exact forIn_find c f l

/-- A loop that keeps the first element `c` holds of, from no element. -/
theorem forIn_first (c : α → Bool) : ∀ l : List α,
    (forIn (m := Id) l (none : Option α) fun a s =>
      if c a = true then pure (ForInStep.done (some a)) else pure (ForInStep.yield s)) = l.find? c
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp [h]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, List.find?_cons]
      exact forIn_first c l

/-- A loop that appends what each element gives. -/
theorem forIn_filterMap (g : α → Option γ) : ∀ (l : List α) (acc : List γ),
    (forIn (m := Id) l acc fun a acc => pure (ForInStep.yield (acc ++ (g a).toList))) = acc ++ l.filterMap g
  | [], acc => by simp; rfl
  | a :: l, acc => by
    rw [List.forIn_cons]
    cases h : g a with
    | none =>
      simp only [h, List.filterMap_cons, Option.toList_none, List.append_nil, pure_bind]
      exact forIn_filterMap g l acc
    | some x =>
      simp only [h, List.filterMap_cons, Option.toList_some, pure_bind]
      exact (forIn_filterMap g l (acc ++ [x])).trans (by simp)

theorem id_run {α : Type} (x : α) : Id.run x = x := rfl

theorem id_bind {α β : Type} (x : α) (f : α → Id β) : (x >>= f : Id β) = f x := rfl

/-- A loop that counts each element it passes and returns the count at the first `c` holds of. -/
theorem forIn_findIdx (c : α → Bool) : ∀ (l : List α) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if c t = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? c).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : c a = true
    · simp [ha, List.findIdx?_cons]
    · have := forIn_findIdx c l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem find?_congr {p q : α → Bool} : ∀ {l : List α}, (∀ a ∈ l, p a = q a) → l.find? p = l.find? q
  | [], _ => rfl
  | a :: l, h => by
    rw [List.find?_cons, List.find?_cons, h a List.mem_cons_self,
      find?_congr fun b hb => h b (List.mem_cons_of_mem a hb)]

end Loops

/-! ## The first element no other is above -/

section Top

variable {α : Type} (q : α → Bool) (gt : α → α → Bool)

/-- The first element of `l` that `q` holds of and that no element `q` holds of is above (`gt`). -/
def topOf (l : List α) : Option α :=
  l.find? fun v => q v && l.all fun u => !(q u && gt u v)

variable {q gt}

/-- `gt` is a strict weak order: irreflexive, transitive, and what is above `c` is above `b` or `b` is above `c`. -/
structure Weak (gt : α → α → Bool) : Prop where
  irrefl : ∀ a, gt a a = false
  trans : ∀ a b c, gt a b = true → gt b c = true → gt a c = true
  split : ∀ a b c, gt a c = true → gt a b = true ∨ gt b c = true

theorem topOf_skip {x : α} {l : List α} (hx : q x = false) : topOf q gt (x :: l) = topOf q gt l := by
  unfold topOf
  rw [List.find?_cons]
  simp only [hx, Bool.false_and, List.all_cons, Bool.not_false, Bool.true_and]

theorem topOf_above (w : Weak gt) {f x : α} {l : List α} (hf : q f = true) (hx : q x = true)
    (hxf : gt x f = true) : topOf q gt (f :: x :: l) = topOf q gt (x :: l) := by
  unfold topOf
  rw [List.find?_cons]
  have hn : (q f && (f :: x :: l).all fun u => !(q u && gt u f)) = false := by
    simp only [List.all_cons, hx, hxf, Bool.and_self, Bool.not_true, Bool.false_and, Bool.and_false]
  rw [hn]
  apply find?_congr
  intro v _
  simp only [List.all_cons]
  cases hv : q v <;> simp only [Bool.false_and, Bool.true_and]
  cases hl : (List.all l fun u => !(q u && gt u v)) <;> simp only [Bool.and_false, Bool.and_true]
  cases hxv : gt x v
  · have : gt f v = false := by
      cases hfv : gt f v
      · rfl
      · rw [w.trans x f v hxf hfv] at hxv; cases hxv
    simp [hf, this, hx]
  · simp [hx]

theorem topOf_below (w : Weak gt) {f x : α} {l : List α} (hf : q f = true) (hxf : (q x && gt x f) = false) :
    topOf q gt (f :: x :: l) = topOf q gt (f :: l) := by
  unfold topOf
  have hff := w.irrefl f
  by_cases hmax : (l.all fun u => !(q u && gt u f)) = true
  · have h1 : (q f && (f :: x :: l).all fun u => !(q u && gt u f)) = true := by
      simp only [List.all_cons, hf, hff, hxf, hmax, Bool.and_false, Bool.not_false, Bool.and_self]
    have h2 : (q f && (f :: l).all fun u => !(q u && gt u f)) = true := by
      simp only [List.all_cons, hf, hff, hmax, Bool.and_false, Bool.not_false, Bool.and_self]
    simp only [List.find?_cons, h1, h2]
  · obtain ⟨u, hu, hqu⟩ : ∃ u ∈ l, (q u && gt u f) = true := by
      simpa [List.all_eq_true] using hmax
    have hnot : ∀ m : List α, u ∈ m → (m.all fun u => !(q u && gt u f)) = false := by
      intro m hm
      rw [Bool.eq_false_iff]
      intro hall
      have := List.all_eq_true.1 hall u hm
      rw [hqu] at this; cases this
    have h1 : (q f && (f :: x :: l).all fun u => !(q u && gt u f)) = false := by
      rw [hnot _ (by simp [hu]), Bool.and_false]
    have h2 : (q f && (f :: l).all fun u => !(q u && gt u f)) = false := by
      rw [hnot _ (by simp [hu]), Bool.and_false]
    simp only [List.find?_cons, h1, h2]
    have hx : (q x && (f :: x :: l).all fun u => !(q u && gt u x)) = false := by
      cases hqx : q x
      · rfl
      · have hxf' : gt x f = false := by simpa [hqx] using hxf
        simp only [Bool.and_eq_true] at hqu
        have hux : gt u x = true := by
          rcases w.split u x f hqu.2 with h | h
          · exact h
          · rw [hxf'] at h; cases h
        simp only [Bool.true_and]
        rw [Bool.eq_false_iff]
        intro hall
        have := List.all_eq_true.1 hall u (by simp [hu])
        simp [hqu.1, hux] at this
    simp only [hx]
    apply find?_congr
    intro v _
    simp only [List.all_cons]
    cases hv : q v
    · rfl
    · cases hfv : gt f v
      · have hxv : (q x && gt x v) = false := by
          cases hqx : q x
          · rfl
          · have hxf' : gt x f = false := by simpa [hqx] using hxf
            cases hxv : gt x v
            · rfl
            · rcases w.split x f v hxv with h | h
              · rw [hxf'] at h; cases h
              · rw [hfv] at h; cases h
        simp only [hxv, Bool.not_false, Bool.true_and]
      · simp only [hf, Bool.true_and, Bool.not_true, Bool.false_and]

theorem topOf_single (w : Weak gt) {f : α} (hf : q f = true) : topOf q gt [f] = some f := by
  unfold topOf
  simp [hf, w.irrefl f]

/-- The copy's loop over a candidate that keeps the first element above every one before it. -/
theorem forIn_top (w : Weak gt) : ∀ (l : List α) (o : Option α), o.all q = true →
    (forIn (m := Id) l o fun x o =>
      if (q x && o.all (gt x)) = true then pure (ForInStep.yield (some x)) else pure (ForInStep.yield o)) =
      topOf q gt (o.toList ++ l)
  | [], none, _ => rfl
  | [], some f, hf => (topOf_single w (by simpa using hf)).symm
  | x :: l, none, _ => by
    rw [List.forIn_cons]
    cases hx : q x
    · simp only [Option.all_none, Bool.and_true, Bool.false_eq_true, ↓reduceIte, pure_bind]
      rw [forIn_top w l none rfl]
      simp only [Option.toList_none, List.nil_append]
      exact (topOf_skip hx).symm
    · simp only [Option.all_none, Bool.and_true, ↓reduceIte, pure_bind]
      rw [forIn_top w l (some x) (by simpa using hx)]
      rfl
  | x :: l, some f, hf => by
    have hf' : q f = true := by simpa using hf
    rw [List.forIn_cons]
    by_cases hxf : (q x && gt x f) = true
    · simp only [Option.all_some, hxf, ↓reduceIte, pure_bind]
      rw [forIn_top w l (some x) (by simp at hxf ⊢; exact hxf.1)]
      simp only [Option.toList_some, List.singleton_append]
      simp only [Bool.and_eq_true] at hxf
      exact (topOf_above w hf' hxf.1 hxf.2).symm
    · have hxf' : (q x && gt x f) = false := by simpa using hxf
      simp only [Option.all_some, hxf', Bool.false_eq_true, ↓reduceIte, pure_bind]
      rw [forIn_top w l (some f) hf]
      simp only [Option.toList_some, List.singleton_append]
      exact (topOf_below w hf' hxf').symm

/-- The same loop where the candidate is a value and a flag that one was found. -/
theorem forIn_pair [Inhabited α] : ∀ (l : List α) (o : Option α),
    (forIn (m := Id) l (o.getD default, o.isSome) fun x (s : α × Bool) =>
      if (q x && (!s.2 || gt x s.1)) = true then pure (ForInStep.yield (x, true))
      else pure (ForInStep.yield (s.1, s.2))) =
      (((forIn (m := Id) l o fun x o =>
        if (q x && o.all (gt x)) = true then pure (ForInStep.yield (some x)) else pure (ForInStep.yield o)) : Option α).getD
          default,
       ((forIn (m := Id) l o fun x o =>
        if (q x && o.all (gt x)) = true then pure (ForInStep.yield (some x)) else pure (ForInStep.yield o)) : Option α).isSome)
  | [], none => rfl
  | [], some _ => rfl
  | x :: l, none => by
    rw [List.forIn_cons, List.forIn_cons]
    cases hx : q x
    · simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte, pure_bind]
      exact forIn_pair l none
    · simp only [Option.getD_none, Option.isSome_none, Bool.not_false, Bool.true_or, Bool.and_self, ↓reduceIte,
        Option.all_none, pure_bind]
      exact forIn_pair l (some x)
  | x :: l, some f => by
    rw [List.forIn_cons, List.forIn_cons]
    simp only [Option.getD_some, Option.isSome_some, Bool.not_true, Bool.false_or, Option.all_some, pure_bind]
    by_cases h : (q x && gt x f) = true
    · simp only [h, ↓reduceIte]
      exact forIn_pair l (some x)
    · simp only [h, Bool.false_eq_true, ↓reduceIte]
      exact forIn_pair l (some f)

end Top

/-! ## A task's line (doc.go:67-91) -/

/-- doc.go:67 and 12: the steps of a line in order, each with its place, place 1 the first and each next place one
above the one before, every number an int64. -/
def placed : List LineStep → Int64 → List (LineStep × Int64)
  | [], _ => []
  | step :: l, p => (step, p) :: placed l (p + 1)

/-- The steps of `t`'s line with their places. -/
def places (t : Task) : List (LineStep × Int64) := placed t.line 1

/-- doc.go:67 and 12: the step at place `p` of `t`'s line, place 1 the first; none where `p` is below 1 or past the
line's length, an int64. -/
def stepOf (t : Task) (p : Int64) : Option LineStep :=
  if 1 ≤ p ∧ p ≤ Int64.ofNat t.line.length then t.line[(p - 1).toNatClampNeg]? else none

/-- doc.go:89-90: a place whose phase is neither retro nor merging is a step place (a place of the line). -/
def IsStepPlace (t : Task) (p : Int64) : Prop :=
  (stepOf t p).any (fun step => step.phase != Retro && step.phase != Merging) = true

instance (t : Task) (p : Int64) : Decidable (IsStepPlace t p) := by
  unfold IsStepPlace; infer_instance

theorem ite_t {α : Type} {c : Prop} [Decidable c] {a b : α} (h : c) : (if c then a else b) = a := by
  simp [h]

theorem ite_f {α : Type} {c : Prop} [Decidable c] {a b : α} (h : ¬ c) : (if c then a else b) = b := by
  simp [h]

theorem index_lt {p : Int64} {n : Nat} (h1 : 1 ≤ p) (h2 : p ≤ Int64.ofNat n) : (p - 1).toNatClampNeg < n := by
  rw [Int64.le_iff_toInt_le] at h1 h2
  rw [Int64.toInt_ofNat'] at h2
  have hmax := Int64.toInt_le p
  have hm : Int64.maxValue.toInt = 2 ^ 63 - 1 := by decide
  have h1' : (1 : Int64).toInt = 1 := by decide
  rw [h1'] at h1
  have e1 : (p - 1).toInt = p.toInt - 1 := by
    rw [Int64.toInt_sub, h1']
    apply Int.bmod_eq_of_le <;> omega
  rw [← Int64.toNat_toInt, e1]
  have hb : (n : Int).bmod Int64.size ≤ n := by
    have hs : Int64.size = 2 ^ 64 := by decide
    rw [hs]
    unfold Int.bmod
    dsimp only
    split <;> omega
  omega

/-- The copy's `stepAt` is the step at the place. -/
theorem stepAt_rule (t : Task) (p : Int64) : stepAt t p = ((stepOf t p).getD default, (stepOf t p).isSome) := by
  unfold stepAt stepOf
  by_cases h : 1 ≤ p ∧ p ≤ Int64.ofNat t.line.length
  · have hi := index_lt h.1 h.2
    have hc : (decide (p < 1) || decide (p > Int64.ofNat t.line.length)) = false := by
      simp only [Bool.or_eq_false_iff, decide_eq_false_iff_not]
      exact ⟨Int64.not_lt.2 h.1, Int64.not_lt.2 h.2⟩
    rw [ite_t h, List.getElem?_eq_getElem hi]
    simp only [hc, Bool.false_eq_true, ↓reduceIte, Option.getD_some, Option.isSome_some,
      List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
  · have hc : (decide (p < 1) || decide (p > Int64.ofNat t.line.length)) = true := by
      simp only [Bool.or_eq_true, decide_eq_true_eq]
      by_cases h1 : 1 ≤ p
      · exact Or.inr (Int64.not_le.1 fun h2 => h ⟨h1, h2⟩)
      · exact Or.inl (Int64.not_le.1 h1)
    rw [ite_f h]
    simp only [hc, ↓reduceIte, Option.getD_none, Option.isSome_none]

theorem isStepPlace_rule (t : Task) (p : Int64) : isStepPlace t p = decide (IsStepPlace t p) := by
  rw [Bool.eq_iff_iff, decide_eq_true_iff]
  unfold isStepPlace IsStepPlace
  rw [stepAt_rule]
  cases stepOf t p <;> simp

/-! ## Where a task stands (doc.go:409-420) -/

/-- doc.go:409-411, phase(T): while `t` runs or waits for attestation (passed), the phase of its place, admitted where
it stands at no place of its line (place 0, before its first); awaiting_children while the wait holds it; held while
held, for its children or another cause; verifying; else done. -/
def phaseOf (t : Task) : Phase :=
  if t.state = TaskRunning ∨ t.state = TaskPassed then
    match stepOf t t.«at» with
    | some step => step.phase
    | none => Admitted
  else if t.state = TaskAwaitingChildren then AwaitingChildren
  else if t.state = TaskHeld ∨ t.state = TaskHeldForChildren then Held
  else if t.state = TaskVerifying then Verifying
  else Done

theorem standing_rule (t : Task) : standing t = phaseOf t := by
  unfold standing phaseOf
  rw [stepAt_rule]
  have a1 : TaskAwaitingChildren ≠ TaskHeldForChildren := by decide
  have a2 : TaskAwaitingChildren ≠ TaskHeld := by decide
  by_cases h1 : t.state = TaskRunning ∨ t.state = TaskPassed
  · have h1' : (t.state == TaskRunning || t.state == TaskPassed) = true := by simpa using h1
    rw [ite_t h1]
    cases stepOf t t.«at» <;> simp [h1']
  · have h1' : (t.state == TaskRunning || t.state == TaskPassed) = false := by simpa using h1
    rw [ite_f h1]
    simp only [h1', Bool.false_eq_true, ↓reduceIte, Bool.or_eq_true, beq_iff_eq]
    by_cases h2 : t.state = TaskAwaitingChildren
    · simp [h2, a1, a2]
    · simp only [h2, ↓reduceIte]
      by_cases h3 : t.state = TaskHeldForChildren ∨ t.state = TaskHeld
      · rw [ite_t h3, ite_t h3.symm]
      · rw [ite_f h3, ite_f (show ¬ (t.state = TaskHeld ∨ t.state = TaskHeldForChildren) from fun h => h3 h.symm)]

/-- doc.go:411-413, stoodAt(T): the phase of its place while held for its children, and phase(T) otherwise (and where
it stands at no place of its line). -/
def stoodPhase (t : Task) : Phase :=
  match stepOf t t.«at» with
  | some step => if t.state = TaskHeldForChildren then step.phase else phaseOf t
  | none => phaseOf t

theorem stoodAt_rule (t : Task) : stoodAt t = stoodPhase t := by
  unfold stoodAt stoodPhase
  rw [stepAt_rule, standing_rule]
  cases stepOf t t.«at» <;> simp

/-- doc.go:414-415, rolePlace(T, role): T's place where `role` works it, else the first place of T whose role is
`role`, else 0. -/
def rolePlaceOf (t : Task) (role : String) : Int64 :=
  if (stepOf t t.«at»).any (fun step => step.role == role) = true then t.«at»
  else (((places t).find? fun sp => sp.1.role == role).map (·.2)).getD 0

/-- doc.go:415-416, stepOfRole(T, role): the first step place of T whose role is `role`, else 0. -/
def stepPlaceOf (t : Task) (role : String) : Int64 :=
  (((places t).find? fun sp => sp.1.role == role && decide (IsStepPlace t sp.2)).map (·.2)).getD 0

theorem forIn_placed (c : LineStep → Int64 → Bool) : ∀ (l : List LineStep) (p : Int64),
    (forIn (m := Id) l ((none : Option Int64), p) fun step (s : Option Int64 × Int64) =>
      if c step s.2 = true then pure (ForInStep.done (some s.2, s.2)) else pure (ForInStep.yield (none, s.2 + 1))).1 =
      ((placed l p).find? fun sp => c sp.1 sp.2).map (·.2)
  | [], _ => rfl
  | step :: l, p => by
    rw [List.forIn_cons]
    by_cases h : c step p = true
    · simp [h, placed, List.find?_cons]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, pure_bind, placed, List.find?_cons]
      exact forIn_placed c l (p + 1)

theorem rolePlace_rule (t : Task) (role : String) : rolePlace t role = rolePlaceOf t role := by
  have hl := forIn_placed (fun step _ => step.role == role) t.line 1
  unfold rolePlace rolePlaceOf places
  rw [← hl]
  simp only [Id.run, stepAt_rule]
  generalize (forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) fun step (s : Option Int64 × Int64) =>
      if (step.role == role) = true then pure (ForInStep.done (some s.2, s.2))
      else pure (ForInStep.yield (none, s.2 + 1))) = F
  obtain ⟨a, b⟩ := F
  cases stepOf t t.«at» <;> cases a <;> simp <;> first | rfl | (split <;> rfl)

theorem stepOfRole_rule (t : Task) (role : String) : stepOfRole t role = stepPlaceOf t role := by
  have hl := forIn_placed (fun step p => step.role == role && decide (IsStepPlace t p)) t.line 1
  unfold stepOfRole stepPlaceOf places
  rw [← hl]
  simp only [Id.run, isStepPlace_rule]
  generalize (forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) fun step (s : Option Int64 × Int64) =>
      if (step.role == role && decide (IsStepPlace t s.2)) = true then pure (ForInStep.done (some s.2, s.2))
      else pure (ForInStep.yield (none, s.2 + 1))) = F
  obtain ⟨a, b⟩ := F
  cases a <;> rfl

/-! ## Runs, rows, tasks and claims (doc.go:92-101, 416-420) -/

/-- doc.go:416-417 (and the scope's and rule 9's "run of the highest entry"): the first run of `runs`, in Runs' order,
that `q` holds of and whose Entry no run that `q` holds of exceeds. -/
def highest (runs : List Run) (q : Run → Prop) [DecidablePred q] : Option Run :=
  runs.find? fun v => decide (q v ∧ ∀ u ∈ runs, q u → u.entry ≤ v.entry)

/-- The ordinary run at (`task`, `place`) of `role` with the highest entry, if any. -/
def runThere (runs : List Run) (task : String) (place : Int64) (role : String) : Option Run :=
  highest runs fun v => v.auxiliaryRead.isNone = true ∧ v.task = task ∧ v.place = place ∧ v.role = role

theorem weak_entry : Weak (fun a b : Run => decide (a.entry > b.entry)) where
  irrefl a := by simp [Int64.lt_iff_toInt_lt]
  trans a b c h1 h2 := by
    simp only [decide_eq_true_eq, gt_iff_lt, Int64.lt_iff_toInt_lt] at *
    omega
  split a b c h := by
    simp only [decide_eq_true_eq, gt_iff_lt, Int64.lt_iff_toInt_lt] at *
    omega

theorem highest_eq (runs : List Run) (q : Run → Prop) [DecidablePred q] :
    highest runs q = topOf (fun v => decide (q v)) (fun a b => decide (a.entry > b.entry)) runs := by
  unfold highest topOf
  apply find?_congr
  intro v _
  rw [Bool.eq_iff_iff]
  simp [List.all_eq_true, Int64.not_lt]
  intro _
  exact ⟨fun h x hx => if hp : q x then Or.inr (h x hx hp) else Or.inl hp,
    fun h u hu hq => (h u hu).resolve_left fun hn => hn hq⟩

theorem entryRun_rule (runs : List Run) (task : String) (place : Int64) (role : String) :
    entryRun runs task place role =
      ((runThere runs task place role).getD default, (runThere runs task place role).isSome) := by
  have hq : runThere runs task place role =
      topOf (fun v : Run => v.auxiliaryRead.isNone && v.task == task && v.place == place && v.role == role)
        (fun a b => decide (a.entry > b.entry)) runs := by
    unfold runThere
    rw [highest_eq]
    congr 1
    funext v
    rw [Bool.eq_iff_iff]
    simp [and_assoc]
  have ht := forIn_top (q := fun v : Run => v.auxiliaryRead.isNone && v.task == task &&
    v.place == place && v.role == role) weak_entry runs none rfl
  simp only [Option.toList_none, List.nil_append] at ht
  rw [hq, ← ht]
  unfold entryRun
  exact forIn_pair (q := fun v : Run => v.auxiliaryRead.isNone && v.task == task &&
    v.place == place && v.role == role)
    (gt := fun a b : Run => decide (a.entry > b.entry)) runs none

/-- doc.go:438, a running task runs its step at `place`, of `role` (LEGION's decision of 2026-12-19, #10082 design
row 3, option (iii)): it does not wait for its agent (a held start raises no run while its agent is busy), and `Owed`
holds no start of it at that place and role above the Entry of its run of the highest Entry there, 0 where it has none
(a refused start, whose run the record does not hold). A task with no run there and nothing owed there runs its step. -/
def RunsItsStep (s : State) (u : Task) (place : Int64) (role : String) : Prop :=
  u.wait ≠ WaitAgent ∧ ∀ o ∈ s.owed, o.auxiliary = false → o.task = u.id → o.place = place → o.role = role →
    o.entry ≤ ((runThere s.runs u.id place role).getD default).entry

instance (s : State) (u : Task) (place : Int64) (role : String) : Decidable (RunsItsStep s u place role) := by
  unfold RunsItsStep; infer_instance

/-- doc.go:438, runsAt(p, role): some running task stands at `p` with `role` on its place and runs that step. -/
def RunsAt (s : State) (p : Phase) (role : String) : Prop :=
  ∃ u ∈ s.tasks, u.state = TaskRunning ∧
    (stepOf u u.«at»).any (fun step => step.phase == p && step.role == role) = true ∧ RunsItsStep s u u.«at» role

instance (s : State) (p : Phase) (role : String) : Decidable (RunsAt s p role) := by
  unfold RunsAt; infer_instance

/-- doc.go:413 before the decision: some running task stands at `p` with `role` on its place. -/
def RunsAtBefore (tasks : List Task) (p : Phase) (role : String) : Prop :=
  ∃ u ∈ tasks, u.state = TaskRunning ∧ (stepOf u u.«at»).any (fun step => step.phase == p && step.role == role) = true

/-- The restatement takes nothing from a task that runs its step: `runsAt(p, role)` holds where it held before and a
task that made it hold runs its step, and it holds only where it held before. The answer differs from the one before
only where every running task at `p` of `role` waits for its agent or has its owed start above its run. -/
theorem runsAt_before (s : State) (p : Phase) (role : String) :
    (RunsAt s p role → RunsAtBefore s.tasks p role) ∧
      (∀ u ∈ s.tasks, u.state = TaskRunning →
        (stepOf u u.«at»).any (fun step => step.phase == p && step.role == role) = true → RunsItsStep s u u.«at» role →
        RunsAt s p role) :=
  ⟨fun ⟨u, hu, h1, h2, _⟩ => ⟨u, hu, h1, h2⟩, fun u hu h1 h2 h3 => ⟨u, hu, h1, h2, h3⟩⟩

theorem find?_isSome_any {α : Type} (c : α → Bool) : ∀ l : List α, (l.find? c).isSome = l.any c
  | [] => rfl
  | a :: l => by
    rw [List.find?_cons, List.any_cons]
    cases c a
    · exact find?_isSome_any c l
    · rfl

/-- The copy's `runsStep` is `RunsItsStep` of the step's role, at the same place. -/
theorem runsStep_rule (s : State) (u : Task) (place : Int64) (step : LineStep) :
    runsStep s u place step = decide (RunsItsStep s u place step.role) := by
  rw [Bool.eq_iff_iff, runsStep_iff, decide_eq_true_iff, entryRun_rule]
  rfl

theorem runsCond (s : State) (u : Task) (o : Option LineStep) (p : Phase) (role : String) :
    (o.isSome && u.state == TaskRunning && (o.getD default).phase == p && (o.getD default).role == role &&
        runsStep s u u.«at» (o.getD default)) =
      (u.state == TaskRunning && (o.any fun step => step.phase == p && step.role == role) &&
        decide (RunsItsStep s u u.«at» role)) := by
  cases o with
  | none => simp
  | some step =>
    rw [runsStep_rule]
    by_cases hr : step.role = role
    · subst hr; simp [Bool.and_assoc]
    · have hb : (step.role == role) = false := beq_eq_false_iff_ne.mpr hr
      simp only [Option.isSome_some, Option.getD_some, Option.any_some, hb, Bool.and_false, Bool.false_and,
        Bool.true_and]

theorem runsAt_rule (s : State) (p : Phase) (role : String) :
    runsAt s p role = decide (RunsAt s p role) := by
  unfold runsAt
  rw [forIn_congr _ _ (g := fun u _ =>
      if (u.state == TaskRunning && ((stepOf u u.«at»).any fun step => step.phase == p && step.role == role) &&
        decide (RunsItsStep s u u.«at» role)) = true
      then pure (ForInStep.done (some true, ())) else pure (ForInStep.yield (none, ()))) ?_,
    forIn_find _ (fun _ => true)]
  · have h : decide (RunsAt s p role) =
        s.tasks.any fun u => u.state == TaskRunning &&
          ((stepOf u u.«at»).any fun step => step.phase == p && step.role == role) &&
            decide (RunsItsStep s u u.«at» role) := by
      unfold RunsAt
      rw [Bool.eq_iff_iff]
      simp [List.any_eq_true, and_assoc]
    rw [h, ← find?_isSome_any]
    cases s.tasks.find? _ <;> rfl
  · intro u b
    simp only [stepAt_rule]
    rw [runsCond]

/-- doc.go:452-453, checked at place 0: `u` is a later run than `v`: a higher Entry, else an equal Entry of a later
task, else of the same task at a later place. -/
def Later (u v : Run) : Prop :=
  v.entry < u.entry ∨ u.entry = v.entry ∧ (v.task < u.task ∨ u.task = v.task ∧ v.place < u.place)

instance (u v : Run) : Decidable (Later u v) := by unfold Later; infer_instance

/-- doc.go:452-453, checked at place 0: `role`'s newest run on the issue, of any task: its run of the highest Entry, of
the later task and then the later place where entries are equal: the first run of `role` that no run of `role` is
later than. -/
def latestOfRole (runs : List Run) (role : String) : Option Run :=
  runs.find? fun v => decide ((v.auxiliaryRead.isNone = true ∧ v.role = role) ∧
    ∀ u ∈ runs, (u.auxiliaryRead.isNone = true ∧ u.role = role) → ¬ Later u v)

/-- The order the copy's `roleEntryRun` compares runs by: entry, then task, then place. -/
def runCmp (a b : Run) : Ordering :=
  (compare a.entry b.entry).then ((compare a.task b.task).then (compare a.place b.place))

instance : Std.TransCmp runCmp :=
  inferInstanceAs (Std.TransCmp (compareLex (compareOn fun r : Run => r.entry)
    (compareLex (compareOn fun r : Run => r.task) (compareOn fun r : Run => r.place))))

theorem weak_runCmp : Weak (fun a b : Run => runCmp a b == .gt) where
  irrefl a := by simp [Std.ReflCmp.compare_self]
  trans a b c h1 h2 := by
    simp only [beq_iff_eq] at *
    exact Std.TransCmp.gt_trans h1 h2
  split a b c h := by
    simp only [beq_iff_eq] at *
    cases hab : runCmp a b
    · cases hbc : runCmp b c
      · have := Std.TransCmp.isLE_trans (cmp := runCmp) (a := a) (b := b) (c := c) (by rw [hab]; rfl) (by rw [hbc]; rfl)
        rw [h] at this; cases this
      · have := Std.TransCmp.isLE_trans (cmp := runCmp) (a := a) (b := b) (c := c) (by rw [hab]; rfl) (by rw [hbc]; rfl)
        rw [h] at this; cases this
      · exact Or.inr rfl
    · cases hbc : runCmp b c
      · have := Std.TransCmp.isLE_trans (cmp := runCmp) (a := a) (b := b) (c := c) (by rw [hab]; rfl) (by rw [hbc]; rfl)
        rw [h] at this; cases this
      · have := Std.TransCmp.isLE_trans (cmp := runCmp) (a := a) (b := b) (c := c) (by rw [hab]; rfl) (by rw [hbc]; rfl)
        rw [h] at this; cases this
      · exact Or.inr rfl
    · exact Or.inl rfl

theorem string_gt (a b : String) : compare a b = .gt ↔ b < a := by
  rw [Std.OrientedCmp.gt_iff_lt]
  exact compareOfLessAndEq_eq_lt

theorem runCmp_gt (u v : Run) : (runCmp u v == .gt) = decide (Later u v) := by
  rw [Bool.eq_iff_iff, beq_iff_eq, decide_eq_true_iff]
  unfold runCmp Later
  rw [Ordering.then_eq_gt, Ordering.then_eq_gt, Std.compare_eq_gt, Std.compare_eq_eq_iff_eq, string_gt,
    Std.compare_eq_eq_iff_eq, Std.compare_eq_gt]

theorem roleEntryRun_rule (runs : List Run) (role : String) :
    roleEntryRun runs role = ((latestOfRole runs role).getD default, (latestOfRole runs role).isSome) := by
  let q := fun v : Run => v.auxiliaryRead.isNone && v.role == role
  have hq : latestOfRole runs role = topOf q (fun a b => runCmp a b == .gt) runs := by
    unfold latestOfRole topOf
    apply find?_congr
    intro v _
    simp only [runCmp_gt]
    rw [Bool.eq_iff_iff]
    simp [q, List.all_eq_true]
    intro _ _
    constructor
    · intro h x hx
      by_cases ha : x.auxiliaryRead = none
      · by_cases hr : x.role = role
        · exact Or.inr (h x hx ha hr)
        · exact Or.inl (Or.inr hr)
      · exact Or.inl (Or.inl (by cases h : x.auxiliaryRead <;> simp_all))
    · intro h u hu ha hr
      simpa [ha, hr] using h u hu
  have ht := forIn_top (q := q) weak_runCmp runs none rfl
  simp only [Option.toList_none, List.nil_append] at ht
  rw [hq, ← ht]
  unfold roleEntryRun
  exact forIn_pair (q := q) (gt := fun a b : Run => runCmp a b == .gt) runs none

/-- doc.go:97 and 416: `role`'s row at (`task`, `place`) that Rows keeps, the first of that key. -/
def keptRow (rows : List Row) (task : String) (place : Int64) (role : String) : Option Row :=
  rows.find? fun row => decide (row.task = task ∧ row.place = place ∧ row.role = role)

/-- doc.go:416: `role`'s row at (`task`, `place`), the zero row where none is kept: the row of that key that holds
nothing else (doc.go:13-14, the zero value of every field is its empty value). -/
def rowThere (rows : List Row) (task : String) (place : Int64) (role : String) : Row :=
  (keptRow rows task place role).getD { (default : Row) with task, place, role }

/-- The row of a key is a row of that task. -/
theorem rowThere_task (rows : List Row) (task : String) (place : Int64) (role : String) :
    (rowThere rows task place role).task = task := by
  unfold rowThere
  cases h : keptRow rows task place role with
  | none => rfl
  | some row =>
    unfold keptRow at h
    have := List.find?_some h
    simp only [decide_eq_true_eq] at this
    exact this.1

theorem rowAt_rule (rows : List Row) (task : String) (place : Int64) (role : String) :
    rowAt rows task place role = rowThere rows task place role := by
  have hk : keptRow rows task place role =
      rows.find? fun row : Row => row.task == task && row.place == place && row.role == role := by
    unfold keptRow
    apply find?_congr
    intro row _
    rw [Bool.eq_iff_iff]
    simp [and_assoc]
  unfold rowAt rowOf rowThere
  rw [hk, forIn_find (fun row : Row => row.task == task && row.place == place && row.role == role)
    (fun row : Row => (row, true))]
  cases rows.find? fun row : Row => row.task == task && row.place == place && row.role == role <;> rfl

/-- doc.go:67 and 402: the task of ID `id`, Tasks being by ID: the first of that ID. -/
def taskNamed (tasks : List Task) (id : String) : Option Task :=
  tasks.find? fun t => decide (t.id = id)

theorem find?_findIdx? {α : Type} [Inhabited α] (c : α → Bool) : ∀ l : List α,
    l.find? c = (l.findIdx? c).map (fun j => l.getD j default)
  | [] => rfl
  | a :: l => by
    by_cases ha : c a = true
    · simp [List.findIdx?_cons, ha]
    · simp only [List.find?_cons, List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      rw [find?_findIdx? c l]
      congr 1

/-- The task the copy's `taskIndex` finds is the task of that ID. -/
theorem taskIndex_rule (tasks : List Task) (id : String) :
    (if (taskIndex tasks id).2 = true then some (tasks.getD (taskIndex tasks id).1 default) else none) =
      taskNamed tasks id := by
  have h := forIn_findIdx (fun t : Task => t.id == id) tasks 0
  have hi : taskIndex tasks id = match tasks.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
    unfold taskIndex
    simp only [Id.run_bind] at h ⊢
    rw [h]
    cases tasks.findIdx? (fun t => t.id == id) <;> simp
  have hn : taskNamed tasks id = tasks.find? fun t => t.id == id := by
    unfold taskNamed
    apply find?_congr
    intro t _
    rw [Bool.eq_iff_iff]
    simp
  rw [hn, find?_findIdx?, hi]
  cases tasks.findIdx? (fun t => t.id == id) <;> simp

/-- doc.go:81, 444-446 and 615-617: the claim of the step at place `p` of `t`, the claim its start runs under, or the
issue's own architect (OwnArchitect) at the retro of a task whose owner does it (OwnersRetro); none where `p` is no
place of `t`'s line. -/
def stepClaim (s : State) (t : Task) (p : Int64) : String :=
  match stepOf t p with
  | some step => if step.phase = Retro ∧ t.ownersRetro = true then s.ownArchitect else step.claim
  | none => ""

theorem claimOf_rule (s : State) (t : Task) (p : Int64) : claimOf s t p = stepClaim s t p := by
  unfold claimOf stepClaim
  rw [stepAt_rule]
  have hd : ((default : LineStep).phase == Retro) = false := by decide
  have hc : (default : LineStep).claim = "" := rfl
  cases stepOf t p <;> simp [hd, hc]

/-! ## The phase a report is of (doc.go:458-462) -/

/-- Prefer the first exact match if it is ordinary; otherwise find the newest ordinary run
of the claim. A report naming no claim selects nothing. -/
def ownRun (s : State) (r : Report) : Option Run :=
  if r.claim = "" then none
  else
    let candidate := if 0 < r.entry then
        s.runs.find? fun run => decide (run.claim = r.claim ∧ run.role = r.role ∧ run.entry = r.entry)
      else none
    (candidate.filter fun run => run.auxiliaryRead.isNone).orElse fun _ =>
      highest s.runs fun run => run.auxiliaryRead.isNone = true ∧ run.claim = r.claim

theorem reportedRun_rule (s : State) (r : Report) :
    reportedRun s r = ((ownRun s r).getD default, (ownRun s r).isSome) := by
  let q := fun run : Run => run.auxiliaryRead.isNone && run.claim == r.claim
  have hh : highest s.runs (fun run => run.auxiliaryRead.isNone = true ∧ run.claim = r.claim) =
      topOf q (fun a b => decide (a.entry > b.entry)) s.runs := by
    rw [highest_eq]
    congr 1
  have htop := forIn_top (q := q) weak_entry s.runs none rfl
  simp only [Option.toList_none, List.nil_append] at htop
  unfold reportedRun ownRun
  by_cases hc : r.claim = ""
  · simp [hc]
  have he : exactReportRun s.runs r =
      (if 0 < r.entry then
        s.runs.find? fun run => decide (run.claim = r.claim ∧ run.role = r.role ∧ run.entry = r.entry)
      else none) := by
    by_cases hp : 0 < r.entry
    · simp [exactReportRun, hc, hp, Int64.not_le.mpr hp, and_assoc]
      apply find?_congr
      intro run _
      rw [Bool.eq_iff_iff]
      simp [and_assoc]
    · simp [exactReportRun, hc, hp, Int64.not_lt.mp hp]
  rw [if_neg hc, ← he, hh]
  have hc' : (r.claim == "") = false := by simpa using hc
  simp only [hc', Bool.false_eq_true, ↓reduceIte]
  cases exactReportRun s.runs r with
  | none =>
    simp only [Option.filter, Option.orElse, Id.run_bind, id_run, id_bind]
    rw [htop]
    cases topOf q (fun a b => decide (a.entry > b.entry)) s.runs <;> rfl
  | some run =>
    cases ordinary : run.auxiliaryRead.isNone
    · simp only [Option.filter, Option.orElse, ordinary, Bool.false_eq_true, ↓reduceIte,
        Id.run_bind, id_run, id_bind]
      rw [htop]
      cases topOf q (fun a b => decide (a.entry > b.entry)) s.runs <;> rfl
    · simp [Option.filter, Option.orElse, ordinary]
/-- An auxiliary report is dispatched separately; it cannot supersede an ordinary run. -/
example :
    let ordinary : Run :=
      { (default : Run) with task := "t", place := 1, role := Tester, claim := "tester", entry := 1 }
    let extra := { ordinary with entry := 2, auxiliaryRead := some ⟨"ht", none, by decide⟩ }
    let s := { (default : State) with runs := [ordinary, extra] }
    let r : Report := { (default : Report) with role := Tester, claim := "tester", entry := 2 }
    (entryRun s.runs "t" 1 Tester).1.entry = 1 ∧
      (roleEntryRun s.runs Tester).1.entry = 1 ∧
      (reportedRun s r).1.entry = 1 ∧
      (reportedRun { s with runs := [ordinary, { extra with auxiliaryRead := none }] } r).1.entry = 2 := by
  decide +kernel


/-- Each run `ownRun` finds is a run of the state. -/
theorem ownRun_mem {s : State} {r : Report} {v : Run} (h : ownRun s r = some v) : v ∈ s.runs := by
  unfold ownRun at h
  split at h
  · exact absurd h (by simp)
  · split at h
    · rename_i run hrun
      cases h
      by_cases he : 0 < r.entry
      · rw [ite_t he] at hrun
        exact List.mem_of_find?_eq_some hrun
      · rw [ite_f he] at hrun
        exact absurd hrun (by simp)
    · unfold highest at h
      exact List.mem_of_find?_eq_some h

/-- doc.go:446-448, entry where T gives r.Role no place: r's run (rule 9, `ownRun`) where it is a run of T and of
r.Role; none else, so no run of another task is read. -/
def ownRunOf (s : State) (r : Report) (t : Task) : Option Run :=
  (ownRun s r).filter fun run => decide (run.task = t.id ∧ run.role = r.role)

/-- `ownRunOn`, its one read of `reportedRun` spelled out at each use. -/
theorem ownRunOn_eq (s : State) (r : Report) (task : String) :
    ownRunOn s r task =
      if ((reportedRun s r).2 && (reportedRun s r).1.task == task && (reportedRun s r).1.role == r.role) = true then
        ((reportedRun s r).1, true)
      else (default, false) := rfl

theorem ownRunOn_rule (s : State) (r : Report) (t : Task) :
    ownRunOn s r t.id = ((ownRunOf s r t).getD default, (ownRunOf s r t).isSome) := by
  rw [ownRunOn_eq]
  unfold ownRunOf
  rw [reportedRun_rule]
  cases ownRun s r with
  | none => simp
  | some run =>
    by_cases h : run.task = t.id ∧ run.role = r.role
    · simp [Option.filter, h.1, h.2]
    · have h' : (run.task == t.id && run.role == r.role) = false := by
        simpa [Bool.and_eq_true, beq_iff_eq] using h
      simp [Option.filter, h, h']

/-- A run `ownRunOf` finds is a run of the state, of T and of r.Role. -/
theorem ownRunOf_spec {s : State} {r : Report} {t : Task} {v : Run} (h : ownRunOf s r t = some v) :
    v ∈ s.runs ∧ v.task = t.id ∧ v.role = r.role := by
  unfold ownRunOf at h
  cases hr : ownRun s r with
  | none => simp [hr, Option.filter] at h
  | some w =>
    rw [hr] at h
    by_cases hk : w.task = t.id ∧ w.role = r.role
    · simp only [Option.filter, hk, and_self, decide_true, ↓reduceIte, Option.some.injEq] at h
      subst h
      exact ⟨ownRun_mem hr, hk.1, hk.2⟩
    · simp [Option.filter, hk] at h

/-- doc.go:458-461, reported: the phase r's run's start recorded, else the phase of its place on its task's line;
`stands`, phase(T), where r.Claim is "", no run is found, or it records no phase and its place is off the line. -/
def reportedOf (s : State) (r : Report) (stands : Phase) : Phase :=
  match ownRun s r with
  | none => stands
  | some run =>
    if run.phase ≠ "" then run.phase
    else
      match (taskNamed s.tasks run.task).bind fun u => stepOf u run.place with
      | some step => step.phase
      | none => stands

theorem reportedPhase_rule (s : State) (r : Report) (stands : Phase) :
    reportedPhase s r stands = reportedOf s r stands := by
  unfold reportedPhase reportedOf
  rw [reportedRun_rule]
  cases ownRun s r with
  | none => rfl
  | some run =>
    simp only [Option.getD_some, Option.isSome_some, Bool.not_true, Bool.false_eq_true, ↓reduceIte, bne_iff_ne,
      ne_eq, decide_not]
    by_cases hp : run.phase = ""
    · simp only [hp, not_true_eq_false, decide_false, Bool.not_false, ↓reduceIte, Bool.true_eq_false]
      rw [← taskIndex_rule]
      obtain ⟨ti, ok⟩ := taskIndex s.tasks run.task
      cases ok
      · rfl
      · simp only [↓reduceIte, Option.bind_some, stepAt_rule]
        cases stepOf (s.tasks.getD ti default) run.place <;> rfl
    · simp [hp]

/-- doc.go rule 9, current: reported is phase(T). Past rule 9a the report is then of T's active place and of T's own
current run there (`Placed`). -/
def IsCurrent (s : State) (t : Task) (r : Report) : Prop :=
  reportedOf s r (phaseOf t) = phaseOf t

instance (s : State) (t : Task) (r : Report) : Decidable (IsCurrent s t r) := by unfold IsCurrent; infer_instance

/-- `report`'s `current` (Step.lean, `report`) is doc.go's. -/
theorem current_rule (s : State) (t : Task) (r : Report) :
    (reportedPhase s r (standing t) == standing t) = decide (IsCurrent s t r) := by
  rw [Bool.eq_iff_iff, decide_eq_true_iff, reportedPhase_rule, standing_rule, beq_iff_eq]
  rfl

/-- An exact report selects the run's recorded place, if its task still gives that place to its
role. Otherwise it selects the ordinary role place (the active one, then the first in the line). -/
def selectedPlace (s : State) (t : Task) (r : Report) : Int64 :=
  let p := rolePlaceOf t r.role
  let e := (runThere s.runs t.id p r.role).getD default
  if r.entry > 0 && r.claim != "" && (e.entry != r.entry || e.claim != r.claim) then
    match ownRun s r with
    | some run =>
      let step := stepAt t run.place
      if run.entry == r.entry && run.task == t.id && run.role == r.role &&
          run.place != p && step.2 && step.1.role == run.role then run.place else p
    | none => p
  else p

theorem reportPlace_rule (s : State) (t : Task) (r : Report) :
    reportPlace s t r = selectedPlace s t r := by
  unfold reportPlace selectedPlace
  simp only [rolePlace_rule, entryRun_rule, reportedRun_rule]
  cases ownRun s r <;> simp

/-! ## The place a report is of (doc.go rule 9a) -/

/-- doc.go rule 9a: the place `p` of task `task`'s line is an active place of T: today T's own place on T's own line,
never a place off its line (0). -/
def ActivePlace (t : Task) (task : String) (p : Int64) : Prop := task = t.id ∧ 1 ≤ p ∧ p = t.«at»

instance (t : Task) (task : String) (p : Int64) : Decidable (ActivePlace t task p) := by
  unfold ActivePlace
  infer_instance
/-- doc.go rule 9a: r is of an active place of T and of T's own current run there: rolePlace(T, r.Role) is one, T
runs its step there (a task that waits for its agent has no current run, whatever another task runs), and r's run,
where it is of r.Role, is at an active place of T. A task whose own place is no active place (it stands at no place of
its line) is outside rule 9a. -/
def PlacedAt (s : State) (t : Task) (r : Report) (p : Int64) : Prop :=
  ¬ ActivePlace t t.id t.«at» ∨
    (ActivePlace t t.id p ∧
      ((stepOf t p).isSome = true → RunsItsStep s t p ((stepOf t p).getD default).role) ∧
      ∀ run, ownRun s r = some run → run.role = r.role → ActivePlace t run.task run.place)

instance (s : State) (t : Task) (r : Report) (p : Int64) : Decidable (PlacedAt s t r p) := by
  unfold PlacedAt
  cases ownRun s r with
  | none =>
    exact decidable_of_iff (¬ ActivePlace t t.id t.«at» ∨
      (ActivePlace t t.id p ∧ ((stepOf t p).isSome = true →
        RunsItsStep s t p ((stepOf t p).getD default).role))) (by simp)
  | some run =>
    exact decidable_of_iff (¬ ActivePlace t t.id t.«at» ∨
      (ActivePlace t t.id p ∧ ((stepOf t p).isSome = true →
        RunsItsStep s t p ((stepOf t p).getD default).role) ∧
        (run.role = r.role → ActivePlace t run.task run.place))) (by simp)

abbrev Placed (s : State) (t : Task) (r : Report) : Prop := PlacedAt s t r (rolePlaceOf t r.role)

/-- `report`'s `reportPlaced` (Step.lean) is doc.go's rule 9a. -/
theorem reportPlacedAt_rule (s : State) (t : Task) (r : Report) (p : Int64) :
    reportPlaced s t p r = decide (PlacedAt s t r p) := by
  rw [Bool.eq_iff_iff, decide_eq_true_iff]
  unfold reportPlaced activePlace PlacedAt ActivePlace
  rw [reportedRun_rule, stepAt_rule, runsStep_rule]
  have himp : ∀ (b : Bool) (P : Prop) [Decidable P], ((!b || decide P) = true) ↔ (b = true → P) := by
    intro b P _; cases b <;> simp
  cases ownRun s r with
  | none =>
    simp only [Bool.or_eq_true, decide_eq_true_iff, Bool.and_eq_true, beq_iff_eq, himp]; simp
  | some run =>
    simp only [Bool.or_eq_true, decide_eq_true_iff, Bool.and_eq_true, beq_iff_eq, himp, Option.getD_some,
      Option.isSome_some, Bool.not_true, Bool.false_or, bne_iff_ne, ne_eq, Option.some.injEq, forall_eq']
    by_cases hr : run.role = r.role <;> simp [hr, and_assoc]

theorem reportPlaced_rule (s : State) (t : Task) (r : Report) :
    reportPlaced s t (rolePlace t r.role) r = decide (Placed s t r) := by
  rw [rolePlace_rule, reportPlacedAt_rule]

theorem active_of_reportPlaced {s : State} {t : Task} {p : Int64} {r : Report}
    (hp : reportPlaced s t p r = true) (hat : 1 ≤ t.«at») : p = t.«at» := by
  rw [reportPlacedAt_rule, decide_eq_true_iff] at hp
  rcases hp with hn | ⟨⟨-, -, hpl⟩, -, -⟩
  · exact absurd ⟨rfl, hat, rfl⟩ hn
  · exact hpl

/-- A report rule 9a places, at a step place of its task that stands at a place of its line, is of the task's own place,
where the task itself runs its step (`RunsItsStep`, and the run of rule 9a): no other task, and no task whose owed start
has no run, refused or held for its agent, places a report. -/
theorem placed_runs_its_step (s : State) (t : Task) (r : Report)
    (hp : reportPlaced s t (rolePlace t r.role) r = true) (hs : (stepAt t (rolePlace t r.role)).2 = true)
    (hat : 1 ≤ t.«at») :
    rolePlace t r.role = t.«at» ∧ RunsItsStep s t t.«at» (stepAt t (rolePlace t r.role)).1.role := by
  rw [reportPlaced_rule, decide_eq_true_iff] at hp
  rw [stepAt_rule, rolePlace_rule] at hs ⊢
  rcases hp with hn | ⟨⟨-, -, hpl⟩, hrun, -⟩
  · exact absurd ⟨rfl, hat, rfl⟩ hn
  · have hr := hrun hs
    refine ⟨hpl, ?_⟩
    rw [hpl] at hr ⊢
    exact hr

/-! ## The scope of a report (doc.go:402-407) -/

/-- doc.go:90-91: an issue with no plan rows: one task, whose ID is "". -/
def NoPlanRows (s : State) : Prop := s.tasks.length = 1 ∧ ∀ t ∈ s.tasks, t.id = ""

instance (s : State) : Decidable (NoPlanRows s) := by unfold NoPlanRows; infer_instance

/-- doc.go:402-407, r's scope (the engine's completionScope): the ID of T, the task it names, none where r's scope is
no task. On an issue with no plan rows its one task, whatever r names; else the task r.Task names; for an r that names
none, the task of r.Claim's run of the highest entry; where r.Claim is "", the first running task whose step is
r.Role's; else the first held task (held for its children too) whose step is r.Role's, and else, where OwnClaim, the
first task whose line holds the merge. -/
def scopeOf (s : State) (r : Report) : Option String :=
  if NoPlanRows s then some ""
  else if r.task ≠ "" then some r.task
  else if r.claim = "" then
    (s.tasks.find? fun t =>
      t.state == TaskRunning && (stepOf t t.«at»).any fun step : LineStep => step.role == r.role).map (·.id)
  else
    match highest s.runs fun run => run.claim = r.claim with
    | some run => some run.task
    | none =>
      match s.tasks.find? (fun t => (t.state == TaskHeld || t.state == TaskHeldForChildren) &&
          (stepOf t t.«at»).any fun step : LineStep => step.role == r.role) with
      | some t => some t.id
      | none =>
        if r.ownClaim = true then
          (s.tasks.find? fun t => t.line.any fun step : LineStep => step.phase == Merging).map (·.id)
        else none

theorem noPlanRows_eq (s : State) :
    (s.tasks.length == 1 && (s.tasks.getD 0 default).id == "") = decide (NoPlanRows s) := by
  rw [Bool.eq_iff_iff, decide_eq_true_iff]
  unfold NoPlanRows
  cases s.tasks with
  | nil => simp
  | cons a l => cases l <;> simp

theorem roleCond (o : Option LineStep) (st : Bool) (role : String) :
    (o.isSome && st && (o.getD default).role == role) = (st && o.any fun step : LineStep => step.role == role) := by
  cases o <;> simp

theorem scopeTask_rule (s : State) (r : Report) : scopeTask s r = (scopeOf s r).getD "" := by
  have hh : highest s.runs (fun run => run.claim = r.claim) =
      topOf (fun run : Run => run.claim == r.claim) (fun a b => decide (a.entry > b.entry)) s.runs := by
    rw [highest_eq]
    congr 1
  have h2 := forIn_top (q := fun run : Run => run.claim == r.claim) weak_entry s.runs none rfl
  simp only [Option.toList_none, List.nil_append] at h2
  unfold scopeTask scopeOf
  rw [hh]
  simp only [stepAt_rule, roleCond]
  by_cases h0 : NoPlanRows s
  · have h0' : (s.tasks.length == 1 && (s.tasks.getD 0 default).id == "") = true := by
      rw [noPlanRows_eq]; simpa using h0
    rw [h0', ite_t h0]
    rfl
  have h0' : (s.tasks.length == 1 && (s.tasks.getD 0 default).id == "") = false := by
    rw [noPlanRows_eq]; simpa using h0
  rw [h0', ite_f h0]
  simp only [Bool.false_eq_true, ↓reduceIte]
  by_cases h1 : r.task = ""
  · have h1' : (r.task != "") = false := by simpa using h1
    rw [h1', ite_f (show ¬ r.task ≠ "" from fun h => h h1)]
    simp only [Bool.false_eq_true, ↓reduceIte]
    by_cases h2c : r.claim = ""
    · have h2' : (r.claim == "") = true := by simpa using h2c
      rw [h2', ite_t h2c]
      simp only [↓reduceIte, Id.run_bind]
      rw [forIn_find _ (fun t : Task => t.id)]
      cases s.tasks.find? _ <;> rfl
    · have h2' : (r.claim == "") = false := by simpa using h2c
      rw [h2', ite_f h2c]
      simp only [Bool.false_eq_true, ↓reduceIte, Id.run_bind]
      rw [h2]
      cases topOf (fun run : Run => run.claim == r.claim) (fun a b => decide (a.entry > b.entry)) s.runs with
      | some run => rfl
      | none =>
        simp only [Id.run_bind]
        rw [forIn_find _ (fun t : Task => t.id)]
        cases s.tasks.find? _ with
        | some t => rfl
        | none =>
          simp only [Option.map_none]
          cases r.ownClaim
          · rfl
          · simp only [↓reduceIte, Id.run_bind]
            rw [forIn_find _ (fun t : Task => t.id)]
            cases s.tasks.find? _ <;> rfl
  · have h1' : (r.task != "") = true := by simpa using h1
    rw [h1', ite_t h1]
    rfl

/-! ## A report that left its phase (doc.go:463-469) -/

/-- doc.go:466-467: r ran unreported: r.Claim named, row not completed (its Completed time 0, doc.go:15-16), entry given
and not BeforeWait. -/
def RanUnreported (row : Row) (entry : Run) (claim : String) : Prop :=
  claim ≠ "" ∧ row.completed = 0 ∧ entry.given = true ∧ entry.beforeWait = false

instance (row : Row) (entry : Run) (claim : String) : Decidable (RanUnreported row entry claim) := by
  unfold RanUnreported; infer_instance

theorem ranUnreported_rule (row : Row) (entry : Run) (claim : String) :
    ranUnreported row entry claim = decide (RanUnreported row entry claim) := by
  rw [Bool.eq_iff_iff, decide_eq_true_iff]
  unfold ranUnreported RanUnreported
  simp [bne_iff_ne, and_assoc]

/-- doc.go:465: `role` works at phase `p`: a running task's step there, or a step held for its children there, is
`role`'s. -/
def WorksAt (tasks : List Task) (p : Phase) (role : String) : Prop :=
  ∃ u ∈ tasks, (u.state = TaskRunning ∨ u.state = TaskHeldForChildren) ∧
    (stepOf u u.«at»).any (fun step => step.phase == p && step.role == role) = true

/-- doc.go:465: some role works at phase `p`. -/
def SomeWorks (tasks : List Task) (p : Phase) : Prop :=
  ∃ u ∈ tasks, (u.state = TaskRunning ∨ u.state = TaskHeldForChildren) ∧
    (stepOf u u.«at»).any (fun step => step.phase == p) = true

instance (tasks : List Task) (p : Phase) (role : String) : Decidable (WorksAt tasks p role) := by
  unfold WorksAt; infer_instance

instance (tasks : List Task) (p : Phase) : Decidable (SomeWorks tasks p) := by
  unfold SomeWorks; infer_instance

/-- doc.go rule 10: r left its phase if r ran unreported and either r is the merger of a verifying or done
task that owes its completion, or the task does not stand at admitted and some other role (but not r.role)
works at its phase. -/
def LeftItsPhase (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : Prop :=
  (r.role = Merger ∧ (stoodPhase t = Verifying ∨ stoodPhase t = Done) ∧
    (∃ d ∈ s.mergerOwed, d.task = t.id) ∨
    stoodPhase t ≠ Admitted ∧ SomeWorks s.tasks (stoodPhase t) ∧ ¬ WorksAt s.tasks (stoodPhase t) r.role) ∧
  RanUnreported row entry r.claim

instance (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    Decidable (LeftItsPhase s t row entry r) := by
  unfold LeftItsPhase; infer_instance

/-- The role a task's step working at `p` gives (doc.go:465). -/
def workRole (p : Phase) (u : Task) : Option String :=
  match stepOf u u.«at» with
  | some step => if (u.state == TaskRunning || u.state == TaskHeldForChildren) && step.phase == p then some step.role
    else none
  | none => none

theorem workingRoles_eq (tasks : List Task) (p : Phase) : workingRoles tasks p = tasks.filterMap (workRole p) := by
  unfold workingRoles
  simp only [stepAt_rule]
  rw [forIn_congr _ _ (g := fun u acc => pure (ForInStep.yield (acc ++ (workRole p u).toList))) ?_,
    forIn_filterMap (workRole p)]
  · simp; rfl
  · intro u acc
    unfold workRole
    cases stepOf u u.«at» with
    | none => simp
    | some step =>
      simp only [Option.isSome_some, Bool.true_and, Option.getD_some]
      split <;> simp

theorem someWorks_iff (tasks : List Task) (p : Phase) :
    ((tasks.filterMap (workRole p)).length == 0) = !decide (SomeWorks tasks p) := by
  rw [Bool.eq_iff_iff]
  simp only [beq_iff_eq, List.length_eq_zero_iff, List.filterMap_eq_nil_iff, Bool.not_eq_true',
    decide_eq_false_iff_not]
  unfold SomeWorks workRole
  constructor
  · rintro h ⟨u, hu, hs, ha⟩
    have hu' := h u hu
    cases hst : stepOf u u.«at» with
    | none => rw [hst] at ha; cases ha
    | some step =>
      rw [hst] at ha hu'
      simp only [Option.any_some, beq_iff_eq] at ha
      have hc : ((u.state == TaskRunning || u.state == TaskHeldForChildren) && step.phase == p) = true := by
        rcases hs with hs | hs <;> simp [hs, ha]
      simp only [hc, ↓reduceIte] at hu'
      cases hu'
  · intro h u hu
    cases hst : stepOf u u.«at» with
    | none => rfl
    | some step =>
      simp only
      split
      · rename_i hc
        simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hc
        exact absurd ⟨u, hu, hc.1, by simp [hst, hc.2]⟩ h
      · rfl

theorem worksAt_iff (tasks : List Task) (p : Phase) (role : String) :
    (tasks.filterMap (workRole p)).contains role = decide (WorksAt tasks p role) := by
  rw [Bool.eq_iff_iff, decide_eq_true_iff, List.contains_iff_mem, List.mem_filterMap]
  unfold WorksAt workRole
  constructor
  · rintro ⟨u, hu, h⟩
    refine ⟨u, hu, ?_⟩
    revert h
    cases stepOf u u.«at» with
    | none => simp
    | some step =>
      simp only [Option.any_some]
      split
      · rename_i hc
        intro h
        simp only [Option.some.injEq] at h
        simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hc
        exact ⟨hc.1, by simp [hc.2, h]⟩
      · simp
  · rintro ⟨u, hu, hs, ha⟩
    refine ⟨u, hu, ?_⟩
    cases hst : stepOf u u.«at» with
    | none => rw [hst] at ha; cases ha
    | some step =>
      rw [hst] at ha
      simp only [Option.any_some, Bool.and_eq_true, beq_iff_eq] at ha
      have hc : ((u.state == TaskRunning || u.state == TaskHeldForChildren) && step.phase == p) = true := by
        rcases hs with hs | hs <;> simp [hs, ha.1]
      simp only [hc, ↓reduceIte, ha.2]

theorem leftItsPhase_rule (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    leftItsPhase s t row entry r = decide (LeftItsPhase s t row entry r) := by
  unfold leftItsPhase
  simp only [stoodAt_rule, workingRoles_eq, someWorks_iff, worksAt_iff, ranUnreported_rule]
  unfold LeftItsPhase
  simp only [Id.run]
  let Owes := r.role = Merger ∧ (stoodPhase t = Verifying ∨ stoodPhase t = Done) ∧
    (∃ d ∈ s.mergerOwed, d.task = t.id)
  have guard : ((r.role == Merger && (stoodPhase t == Verifying || stoodPhase t == Done)) &&
      owesMerger s t.id) = true ↔ Owes := by
    simp only [Owes, owesMerger, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, List.any_eq_true, and_assoc]
  by_cases hA : Owes
  · have hA' := guard.mpr hA
    rw [hA', ite_t rfl]
    exact decide_eq_decide.2 ⟨fun h => ⟨Or.inl hA, h⟩, fun h => h.2⟩
  · have hA' : ((r.role == Merger && (stoodPhase t == Verifying || stoodPhase t == Done)) &&
        owesMerger s t.id) = false := Bool.eq_false_iff.mpr (fun h => hA (guard.mp h))
    rw [hA', ite_f (by simp)]
    by_cases hB : stoodPhase t = Admitted
    · rw [show (stoodPhase t == Admitted) = true by simp [hB], ite_t rfl]
      refine (decide_eq_false ?_).symm
      rintro ⟨h | h, -⟩
      · exact hA h
      · exact h.1 hB
    · rw [show (stoodPhase t == Admitted) = false by simpa using hB, ite_f (by simp)]
      by_cases hSW : SomeWorks s.tasks (stoodPhase t) ∧ ¬ WorksAt s.tasks (stoodPhase t) r.role
      · rw [show (!decide (SomeWorks s.tasks (stoodPhase t)) || decide (WorksAt s.tasks (stoodPhase t) r.role)) =
          false by simp [hSW.1, hSW.2], ite_f (by simp)]
        exact decide_eq_decide.2 ⟨fun h => ⟨Or.inr ⟨hB, hSW.1, hSW.2⟩, h⟩, fun h => h.2⟩
      · rw [show (!decide (SomeWorks s.tasks (stoodPhase t)) || decide (WorksAt s.tasks (stoodPhase t) r.role)) =
          true by
            by_cases hS : SomeWorks s.tasks (stoodPhase t)
            · have hW : WorksAt s.tasks (stoodPhase t) r.role := Classical.byContradiction fun hW => hSW ⟨hS, hW⟩
              simp [hW]
            · simp [hS], ite_t rfl]
        refine (decide_eq_false ?_).symm
        rintro ⟨h | ⟨-, h1, h2⟩, -⟩
        · exact hA h
        · exact hSW ⟨h1, h2⟩

/-! ## The run, row and worker a report is read on (doc.go:416-420, 444-448)

`copyEntry`, `copyChecked`, `copyRow` and `copyWorker` are `report`'s own lines (Step.lean, `reportBy` over
`ownRunOn`: `place`, `entry`, `ran`, `checked`, `row` and `worker`), written as functions of the task and the report,
so the rules below state each against the copy. -/

/-- `report`'s `(entry, ran)`: the copy's run of `r`'s role at `t`. -/
abbrev copyEntry (s : State) (t : Task) (r : Report) : Run × Bool :=
  if (rolePlace t r.role == 0) = true then ownRunOn s r t.id
  else ((entryRun s.runs t.id (rolePlace t r.role) r.role).1, (entryRun s.runs t.id (rolePlace t r.role) r.role).2)

/-- `report`'s `row`. -/
abbrev copyRow (s : State) (t : Task) (r : Report) : Row :=
  if (rolePlace t r.role == 0 && (copyEntry s t r).2) = true then
    rowAt s.rows (copyEntry s t r).1.task (copyEntry s t r).1.place r.role
  else rowAt s.rows t.id (rolePlace t r.role) r.role

/-- `report`'s `checked`: the run rules 7 to 8 check a report of `r`'s role at `t` against. -/
abbrev copyChecked (s : State) (t : Task) (r : Report) : Run × Bool :=
  if (rolePlace t r.role == 0) = true then roleEntryRun s.runs r.role
  else ((entryRun s.runs t.id (rolePlace t r.role) r.role).1, (entryRun s.runs t.id (rolePlace t r.role) r.role).2)

/-- `report`'s `worker`. -/
abbrev copyWorker (s : State) (t : Task) (r : Report) : String :=
  if ((stepAt t (rolePlace t r.role)).2 && !(copyEntry s t r).2) = true then claimOf s t (rolePlace t r.role)
  else (copyChecked s t r).1.claim

/-- doc.go:444-448, entry: where rolePlace(T, r.Role) is a place, r.Role's run there of the highest Entry; where it is
0, T giving r.Role no place, r's run where it is a run of T and of r.Role (`ownRunOf`), never a run of another task;
none where there is no such run. -/
def entryOf (s : State) (t : Task) (r : Report) : Option Run :=
  if rolePlaceOf t r.role = 0 then ownRunOf s r t else runThere s.runs t.id (rolePlaceOf t r.role) r.role

/-- doc.go:444-448, row: r.Role's row at rolePlace(T, r.Role); where rolePlace(T, r.Role) is 0 and entry is a run,
r.Role's row at entry's place on T, the step that run ran; where it is the zero run, at (T, 0) (`row_place0_norun`). -/
def rowOn (s : State) (t : Task) (r : Report) : Row :=
  match (if rolePlaceOf t r.role = 0 then entryOf s t r else none) with
  | some e => rowThere s.rows e.task e.place r.role
  | none => rowThere s.rows t.id (rolePlaceOf t r.role) r.role

/-- doc.go:452-453, checked: where rolePlace(T, role) is a place, entry, `role`'s run there of the highest Entry; where
it is 0, `role`'s newest run on the issue, of any task: its run of the highest entry, of the later task and then the
later place where entries are equal (`latestOfRole`); none where there is no such run. -/
def checkedOf (s : State) (t : Task) (role : String) : Option Run :=
  if rolePlaceOf t role = 0 then latestOfRole s.runs role else runThere s.runs t.id (rolePlaceOf t role) role

/-- doc.go:477-481, rule 7: the step's worker: where rolePlace(T, r.Role) is 0, T giving r.Role no place, checked's
claim, of r.Role's newest run on the issue, none where r.Role has no run, though the run and row the report is read on
there are its own (`entryOf`, `rowOn`); else entry's claim, or where no run is, the claim of the step at
rolePlace(T, r.Role). -/
def workerOf (s : State) (t : Task) (r : Report) : String :=
  if rolePlaceOf t r.role = 0 then ((latestOfRole s.runs r.role).map Run.claim).getD ""
  else
    match entryOf s t r with
    | some e => e.claim
    | none => stepClaim s t (rolePlaceOf t r.role)

theorem entry_rule (s : State) (t : Task) (r : Report) :
    copyEntry s t r = ((entryOf s t r).getD default, (entryOf s t r).isSome) := by
  unfold copyEntry entryOf
  rw [rolePlace_rule]
  by_cases h : rolePlaceOf t r.role = 0
  · simp [h, ownRunOn_rule]
  · simp [h, entryRun_rule]

theorem checked_rule (s : State) (t : Task) (r : Report) :
    copyChecked s t r = ((checkedOf s t r.role).getD default, (checkedOf s t r.role).isSome) := by
  unfold copyChecked checkedOf
  rw [rolePlace_rule]
  by_cases h : rolePlaceOf t r.role = 0
  · simp [h, roleEntryRun_rule]
  · simp [h, entryRun_rule]

theorem row_rule (s : State) (t : Task) (r : Report) : copyRow s t r = rowOn s t r := by
  unfold copyRow rowOn
  rw [entry_rule, rolePlace_rule]
  by_cases h : rolePlaceOf t r.role = 0
  · rw [ite_t h]
    cases entryOf s t r <;> simp [h, rowAt_rule]
  · rw [ite_f h]
    simp [h, rowAt_rule]

/-- Where T gives r.Role no place, the row `report` reads is T's own: `rowOn`'s task is T's. -/
theorem rowOn_task_place0 (s : State) (t : Task) (r : Report) (h : rolePlaceOf t r.role = 0) :
    (rowOn s t r).task = t.id := by
  unfold rowOn entryOf ownRunOf
  rw [ite_t h, ite_t h]
  cases ownRun s r with
  | none => exact rowThere_task _ _ _ _
  | some run =>
    by_cases hk : run.task = t.id ∧ run.role = r.role
    · simp only [Option.filter, hk, and_self, decide_true, ↓reduceIte]
      rw [rowThere_task]
    · simp only [Option.filter, hk, decide_false, Bool.false_eq_true, ↓reduceIte]
      exact rowThere_task _ _ _ _

theorem worker_rule (s : State) (t : Task) (r : Report) : copyWorker s t r = workerOf s t r := by
  unfold copyWorker workerOf
  rw [entry_rule, checked_rule, rolePlace_rule, stepAt_rule, claimOf_rule]
  by_cases h : rolePlaceOf t r.role = 0
  · have hs : stepOf t (rolePlaceOf t r.role) = none := by
      rw [h]
      unfold stepOf
      exact if_neg fun hc => absurd hc.1 (by decide)
    have hc : checkedOf s t r.role = latestOfRole s.runs r.role := by
      unfold checkedOf
      rw [ite_t h]
    rw [ite_t h, hs, hc]
    cases latestOfRole s.runs r.role <;> rfl
  · have hc : checkedOf s t r.role = entryOf s t r := by
      unfold checkedOf entryOf
      rw [ite_f h, ite_f h]
    rw [ite_f h, hc]
    cases entryOf s t r with
    | some e => simp
    | none =>
      unfold stepClaim
      cases stepOf t (rolePlaceOf t r.role) <;> rfl

/-- At place zero, the report reads its own run and the row that run belongs to. -/
def entryAtPlace (s : State) (t : Task) (r : Report) (p : Int64) : Option Run :=
  if p = 0 then ownRunOf s r t else runThere s.runs t.id p r.role

def checkedAtPlace (s : State) (t : Task) (r : Report) (p : Int64) : Option Run :=
  if p = 0 then latestOfRole s.runs r.role else entryAtPlace s t r p

def rowAtPlace (s : State) (t : Task) (r : Report) (p : Int64) : Row :=
  match (if p = 0 then entryAtPlace s t r p else none) with
  | some e => rowThere s.rows e.task e.place r.role
  | none => rowThere s.rows t.id p r.role

def workerAtPlace (s : State) (t : Task) (r : Report) (p : Int64) : String :=
  if p = 0 then ((checkedAtPlace s t r p).map Run.claim).getD ""
  else match entryAtPlace s t r p with
  | some e => e.claim
  | none => stepClaim s t p

theorem entryAtPlace_rule (s : State) (t : Task) (r : Report) (p : Int64) :
    (if (p == 0) = true then ownRunOn s r t.id else entryRun s.runs t.id p r.role) =
      ((entryAtPlace s t r p).getD default, (entryAtPlace s t r p).isSome) := by
  by_cases h : p = 0 <;> simp [entryAtPlace, h, entryRun_rule, ownRunOn_rule]

theorem checkedAtPlace_rule (s : State) (t : Task) (r : Report) (p : Int64) :
    (if (p == 0) = true then roleEntryRun s.runs r.role else entryRun s.runs t.id p r.role) =
      ((checkedAtPlace s t r p).getD default, (checkedAtPlace s t r p).isSome) := by
  by_cases h : p = 0 <;> simp [checkedAtPlace, entryAtPlace, h, entryRun_rule, roleEntryRun_rule]

/-! ## The late review (doc.go:490-494)

Rule 14b judges a late review on "the reviewer's run of T's place" and T's row "of that place": the run and the row are
T's. The copy follows it since LEGION's ruling of 2026-12-15 (18:57Z): `lateReviewReport` tests the run's and the row's
task as well as their place and role, and `lateReviewReport_rule` proves it is `LateReview`. Before that ruling the copy
tested place and role only, and where T's line gives the reviewer no place `report` takes `entry` from the reviewer's
runs of every task (doc.go:417-420), so another task's reviewer run and row at the same place number made a report on T
a late review that moved nothing. `Faults/LateReviewAnyTask.lean` plants that reading, and `refutes_rule` there refutes
it at the function: on `LateCase`, `anyTaskLateReview` reads a late review where `LateReview` reads none. Since rule
9a, `report` refuses a report whose role T's line gives no place before rule 14b is read, so another task's run or row
can no longer reach rule 14b through `report`; `other_row_changes_nothing` shows the copy's answer on that case. -/

/-- doc.go:490-494, rule 14b beside `current`: Attests, T implements nothing, entry is the reviewer's run of T's place,
given, a step place, T waits for attestation, row is of that place, not completed, and its Decision is
changes_requested at the Head r.Commit, which is named. -/
def LateReview (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : Prop :=
  s.attests = true ∧ (∀ step ∈ t.line, step.implements = false) ∧
    entry.role = Reviewer ∧ entry.task = t.id ∧ entry.place = t.«at» ∧ entry.given = true ∧ IsStepPlace t t.«at» ∧
    t.wait = WaitAttestation ∧ row.task = t.id ∧ row.place = t.«at» ∧ row.completed = 0 ∧
    row.decision.state = DecisionChangesRequested ∧ row.decision.head = r.commit ∧ r.commit ≠ ""

instance (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : Decidable (LateReview s t row entry r) := by
  unfold LateReview; infer_instance

namespace LateCase

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, attests := true }
def reviewer : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer }

/-- T: one testing step, which attests, waiting for attestation; its line gives the reviewer no place. -/
def T : Task :=
  { (default : Task) with
    id := "a"
    line := [tester]
    «at» := 1
    state := TaskRunning
    wait := WaitAttestation }

/-- Another task whose reviewer step stands at the same place number. -/
def U : Task := { (default : Task) with id := "b", line := [reviewer], «at» := 1, state := TaskRunning }

/-- The reviewer's run of `U`'s place, given, under claim `c`, its start recording testing. -/
def run : Run :=
  { (default : Run) with
    task := "b"
    place := 1
    role := Reviewer
    claim := "c"
    entry := 1
    given := true
    phase := Testing }

/-- `U`'s reviewer row, its request for changes at head `h`, not completed. -/
def row : Row :=
  { (default : Row) with
    task := "b"
    place := 1
    role := Reviewer
    decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h" } }

def state : State :=
  { (default : State) with
    generation := 1
    attests := true
    tasks := [T, U]
    runs := [run]
    rows := [row] }

/-- The reviewer's pass on task `a` at head `h`, of its entry 1. -/
def pass : Report :=
  { (default : Report) with
    key := "k"
    claim := "c"
    role := Reviewer
    task := "a"
    generation := 1
    serving := 1
    entry := 1
    commit := "h"
    verdict := VerdictPass }

/-- The same state without `U`'s reviewer row. -/
def stateNoRow : State := { state with rows := [] }

end LateCase

/-- doc.go rule 14b is the copy's `lateReviewReport`, for every input. -/
theorem lateReviewReport_rule (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    lateReviewReport s t row entry r = decide (LateReview s t row entry r) := by
  have hi : implements t = false ↔ ∀ step ∈ t.line, step.implements = false := by
    simp [implements, List.any_eq_true]
  rw [Bool.eq_iff_iff, decide_eq_true_iff]
  unfold lateReviewReport LateReview
  simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq, bne_iff_ne, ne_eq, isStepPlace_rule,
    decide_eq_true_iff, hi, and_assoc]

/-- A report on T is a late review only through T's own run and row. -/
theorem late_review_reads_own {s : State} {t : Task} {row : Row} {entry : Run} {r : Report}
    (h : lateReviewReport s t row entry r = true) : entry.task = t.id ∧ row.task = t.id := by
  rw [lateReviewReport_rule, decide_eq_true_iff] at h
  exact ⟨h.2.2.2.1, h.2.2.2.2.2.2.2.2.1⟩

/-- So another task's run or row never makes a report on T a late review: a report on T is judged by T's runs and rows
alone, whatever runs and rows other tasks hold. -/
theorem other_task_never_late (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (h : entry.task ≠ t.id ∨ row.task ≠ t.id) : lateReviewReport s t row entry r = false := by
  cases hl : lateReviewReport s t row entry r
  · rfl
  · obtain ⟨he, hr⟩ := late_review_reads_own hl
    rcases h with h | h
    · exact absurd he h
    · exact absurd hr h

/-- On `LateCase`, `U`'s reviewer row changes nothing in how `report` judges the reviewer's pass on `a`: the same effects
and the same task `a` as without that row (the Go test `TestReportOnATaskIsNotJudgedByAnotherTasksReviewerRow` asks
the same). Both answers are rule 9a's one refusal, before rule 14b, and `a` stays running: the reviewer's run is
`U`'s, of no place of `a`'s line, though its start recorded `a`'s phase. Rule 14b's own reading of T's run and row is
`lateReviewReport_rule`, and `Faults/LateReviewAnyTask.refutes_rule` refutes the reading of any task's. -/
theorem other_row_changes_nothing :
    (report LateCase.state 1 LateCase.pass).2 = (report LateCase.stateNoRow 1 LateCase.pass).2 ∧
      (report LateCase.state 1 LateCase.pass).1.tasks.getD 0 default =
        (report LateCase.stateNoRow 1 LateCase.pass).1.tasks.getD 0 default ∧
      ((report LateCase.state 1 LateCase.pass).1.tasks.getD 0 default).state = TaskRunning ∧
      (report LateCase.state 1 LateCase.pass).2.map (fun f => (f.kind, f.refuse.code)) =
        [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP")] := by
  decide +kernel

/-! ## Two words of doc.go 416-420 the readings above take one way

`rowThere` reads "the zero row where none is kept" as the row of that key that holds nothing else, which the copy
writes, and which rule 17 writes the report into; `rowOn` reads role's row at rolePlace(T, role), (T, 0), where T gives
the role no place and the role has no run, since doc.go names no "entry's task and place" there. The theorems below
show, on concrete states, what the other reading of each would change. -/

/-- A literal zero row is not the copy's row of a key Rows does not keep: the copy's carries its task, place and role. -/
theorem rowAt_keeps_key : rowAt [] "a" 1 Reviewer ≠ (default : Row) := by decide +kernel

namespace NoRunCase

/-- A row of no step kept for the implementer by a run with no plan rows (task "", place 0), completed. -/
def kept : Row := { (default : Row) with role := Implementer, completed := 5 }

def state : State := { (default : State) with tasks := [LateCase.T], rows := [kept] }

/-- The implementer's report naming no claim, so no run. -/
def implementer : Report := { (default : Report) with role := Implementer }

end NoRunCase

/-- Where T gives the implementer no place and the report names no run, the copy reads the implementer's row at (T, 0),
not completed; reading "entry's task and place" of the zero run would read the kept row of task "", completed. -/
theorem row_place0_norun :
    copyRow NoRunCase.state LateCase.T NoRunCase.implementer = rowThere NoRunCase.state.rows "a" 0 Implementer ∧
      (copyRow NoRunCase.state LateCase.T NoRunCase.implementer).completed = 0 ∧
      (rowThere NoRunCase.state.rows "" 0 Implementer).completed = 5 := by
  decide +kernel

namespace Demo0

def a : Task := { (default : Task) with id := "a" }
def blank : Task := { (default : Task) with id := "" }
/-- A report that names no task and no claim, of a role no task runs. -/
def nobody : Report := { (default : Report) with role := Tester }

end Demo0

/-- `scopeTask_rule` reads the copy's "" as `scopeOf`'s none ("r's scope is no task", doc.go:407), and `report` then
looks up the ID "": the same as doc.go's T on every state doc.go describes, where only the one task of an issue with no
plan rows has ID "" (doc.go:90-91, 447). On a state beside that, with a task of ID "" among others, T would differ: -/
theorem scope_none_reads_empty_id :
    scopeOf { (default : State) with tasks := [Demo0.a, Demo0.blank] } Demo0.nobody = none ∧
      (taskIndex [Demo0.a, Demo0.blank] (scopeTask { (default : State) with tasks := [Demo0.a, Demo0.blank] }
        Demo0.nobody)).2 = true := by
  decide +kernel

/-! ## Each reading reaches a case other than its default -/

namespace Demo

def plan : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }
def impl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }
def test : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }
def retro : LineStep := { (default : LineStep) with phase := Retro, role := Implementer, claim := "i" }
def merge : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `x` runs at its testing step, place 3. -/
def x : Task :=
  { (default : Task) with id := "x", line := [plan, impl, test, retro], «at» := 3, state := TaskRunning }

/-- `y` is held for its children at its retro, place 2, which its owner does; its line holds the merge. -/
def y : Task :=
  { (default : Task) with
    id := "y"
    line := [test, retro, merge]
    «at» := 2
    state := TaskHeldForChildren
    ownersRetro := true }

def r1 : Run :=
  { (default : Run) with task := "x", place := 2, role := Implementer, claim := "i", entry := 1, given := true }
def r2 : Run := { r1 with entry := 2 }
def r4 : Run := { (default : Run) with task := "x", place := 3, role := Tester, claim := "t", entry := 4, given := true }
def r3 : Run := { (default : Run) with task := "y", place := 1, role := Tester, claim := "t", entry := 4, given := true }
def row3 : Row := { (default : Row) with task := "x", place := 3, role := Tester, completed := 7 }

def s : State :=
  { (default : State) with ownArchitect := "arch", tasks := [x, y], runs := [r1, r2, r4, r3], rows := [row3] }

/-- The tester's report of its entry 4. -/
def rT : Report := { (default : Report) with claim := "t", role := Tester, entry := 4 }
/-- The implementer's report naming no entry and no task. -/
def rI : Report := { (default : Report) with claim := "i", role := Implementer }

end Demo

example : stepOf Demo.x 3 = some Demo.test ∧ stepOf Demo.x 5 = none ∧ stepOf Demo.x 0 = none := by decide +kernel
example : IsStepPlace Demo.x 3 ∧ ¬ IsStepPlace Demo.x 4 := by decide +kernel
example : phaseOf Demo.x = Testing ∧ phaseOf Demo.y = Held ∧ phaseOf { Demo.x with «at» := 0 } = Admitted := by
  decide +kernel
example : stoodPhase Demo.y = Retro ∧ stoodPhase Demo.x = Testing := by decide +kernel
example : RunsAt Demo.s Testing Tester ∧ ¬ RunsAt Demo.s Retro Implementer := by decide +kernel
example : rolePlaceOf Demo.x Implementer = 2 ∧ rolePlaceOf Demo.x Tester = 3 ∧ rolePlaceOf Demo.x Merger = 0 := by
  decide +kernel
example : rolePlaceOf Demo.y Implementer = 2 ∧ stepPlaceOf Demo.y Implementer = 0 ∧
    stepPlaceOf Demo.x Implementer = 2 := by
  decide +kernel
example : latestOfRole Demo.s.runs Tester = some Demo.r3 := by decide +kernel
example : runThere Demo.s.runs "x" 2 Implementer = some Demo.r2 ∧ runThere Demo.s.runs "x" 1 Planner = none := by
  decide +kernel
example : rowThere Demo.s.rows "x" 3 Tester = Demo.row3 ∧ (rowThere Demo.s.rows "x" 2 Implementer).task = "x" ∧
    (rowThere Demo.s.rows "x" 2 Implementer).completed = 0 := by
  decide +kernel
example : taskNamed Demo.s.tasks "y" = some Demo.y ∧ taskNamed Demo.s.tasks "z" = none := by decide +kernel
example : stepClaim Demo.s Demo.y 2 = "arch" ∧ stepClaim Demo.s Demo.x 2 = "i" ∧ stepClaim Demo.s Demo.x 0 = "" := by
  decide +kernel
example : ownRun Demo.s Demo.rT = some Demo.r4 ∧ ownRun Demo.s Demo.rI = some Demo.r2 := by decide +kernel
example : reportedOf Demo.s Demo.rI Testing = Implementing ∧
    reportedOf Demo.s { Demo.rI with claim := "" } Testing = Testing := by
  decide +kernel
example : IsCurrent Demo.s Demo.x Demo.rT ∧ ¬ IsCurrent Demo.s Demo.x Demo.rI := by decide +kernel
example : NoPlanRows { Demo.s with tasks := [{ (default : Task) with id := "" }] } ∧ ¬ NoPlanRows Demo.s := by
  decide +kernel
example : scopeOf Demo.s Demo.rI = some "x" ∧
    scopeOf Demo.s { Demo.rI with claim := "z" } = some "y" ∧
    scopeOf Demo.s { Demo.rI with claim := "z", role := Merger, ownClaim := true } = some "y" ∧
    scopeOf Demo.s { Demo.rI with claim := "z", role := Merger } = none ∧
    scopeOf Demo.s { Demo.rT with claim := "" } = some "x" ∧
    scopeOf Demo.s { Demo.rT with task := "q" } = some "q" ∧
    scopeOf { Demo.s with tasks := [{ (default : Task) with id := "" }] } Demo.rT = some "" := by
  decide +kernel
example : RanUnreported (default : Row) Demo.r1 "i" ∧ ¬ RanUnreported Demo.row3 Demo.r4 "t" := by decide +kernel
example : WorksAt Demo.s.tasks Testing Tester ∧ WorksAt Demo.s.tasks Retro Implementer ∧
    SomeWorks Demo.s.tasks Testing ∧ ¬ SomeWorks Demo.s.tasks Merging := by
  decide +kernel
example : LeftItsPhase Demo.s Demo.x (default : Row) Demo.r1 Demo.rI ∧
    ¬ LeftItsPhase Demo.s Demo.x (default : Row) Demo.r4 Demo.rT := by
  decide +kernel
example :
    let merge : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }
    let a : Task := { (default : Task) with id := "a", «at» := 1, state := TaskVerifying, line := [merge] }
    let done : Task := { a with state := TaskDone }
    let b : Task := { done with id := "b" }
    let run := { Demo.r1 with task := "a", place := 1, role := Merger, claim := "m" }
    let r : Report := { (default : Report) with task := "a", claim := "m", role := Merger, entry := 1 }
    let s : State := { (default : State) with
      tasks := [a, b]
      runs := [run, { run with task := "b", entry := 2 }]
      mergerOwed := [{ task := "a", entry := 1 }] }
    leftItsPhase s a default run r = true ∧
    leftItsPhase { s with tasks := [done, b] } done default run r = true ∧
    leftItsPhase { s with mergerOwed := [{ task := "b", entry := 2 }] } a default run r = false ∧
    leftItsPhase s a { (default : Row) with completed := 9 } run r = false := by
  decide +kernel
example : entryOf Demo.s Demo.x Tester = some Demo.r4 ∧ entryOf Demo.s Demo.x Merger = none ∧
    entryOf Demo.s Demo.y Planner = none ∧ entryOf Demo.s { Demo.x with line := [Demo.plan] } Tester = some Demo.r3 := by
  decide +kernel
example : rowOn Demo.s Demo.x Demo.rT = Demo.row3 ∧
    (rowOn Demo.s { Demo.x with line := [Demo.plan] } Demo.rT).task = "x" ∧
    rowOn Demo.s { Demo.x with id := "z", line := [Demo.plan] } Demo.rT = rowThere Demo.s.rows "z" 0 Tester := by
  decide +kernel
example : workerOf Demo.s Demo.x { Demo.rI with role := Planner } = "p" ∧ workerOf Demo.s Demo.x Demo.rT = "t" ∧
    workerOf Demo.s Demo.y Demo.rI = "arch" ∧
    workerOf Demo.s { Demo.x with id := "z", line := [Demo.plan] } Demo.rT = "t" ∧
    workerOf Demo.s { Demo.x with id := "z", line := [Demo.plan] } { Demo.rT with role := Merger } = "" := by
  decide +kernel
example : LateReview LateCase.state LateCase.T { LateCase.row with task := "a" } { LateCase.run with task := "a" }
    LateCase.pass := by
  decide +kernel

/-! ## Axioms -/

/-- info: 'Workflow.CaseRules.forIn_congr' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_congr
/-- info: 'Workflow.CaseRules.forIn_find' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_find
/-- info: 'Workflow.CaseRules.forIn_first' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_first
/-- info: 'Workflow.CaseRules.forIn_filterMap' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_filterMap
/-- info: 'Workflow.CaseRules.id_run' does not depend on any axioms -/
#guard_msgs in #print axioms id_run
/-- info: 'Workflow.CaseRules.id_bind' does not depend on any axioms -/
#guard_msgs in #print axioms id_bind
/-- info: 'Workflow.CaseRules.forIn_findIdx' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_findIdx
/-- info: 'Workflow.CaseRules.find?_congr' does not depend on any axioms -/
#guard_msgs in #print axioms find?_congr
/-- info: 'Workflow.CaseRules.topOf_skip' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms topOf_skip
/-- info: 'Workflow.CaseRules.topOf_above' depends on axioms: [propext] -/
#guard_msgs in #print axioms topOf_above
/-- info: 'Workflow.CaseRules.topOf_below' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms topOf_below
/-- info: 'Workflow.CaseRules.topOf_single' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms topOf_single
/-- info: 'Workflow.CaseRules.forIn_top' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forIn_top
/-- info: 'Workflow.CaseRules.forIn_pair' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_pair
/-- info: 'Workflow.CaseRules.ite_t' depends on axioms: [propext] -/
#guard_msgs in #print axioms ite_t
/-- info: 'Workflow.CaseRules.ite_f' depends on axioms: [propext] -/
#guard_msgs in #print axioms ite_f
/-- info: 'Workflow.CaseRules.index_lt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms index_lt
/-- info: 'Workflow.CaseRules.stepAt_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepAt_rule
/-- info: 'Workflow.CaseRules.isStepPlace_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms isStepPlace_rule
/-- info: 'Workflow.CaseRules.standing_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms standing_rule
/-- info: 'Workflow.CaseRules.stoodAt_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stoodAt_rule
/-- info: 'Workflow.CaseRules.find?_isSome_any' does not depend on any axioms -/
#guard_msgs in #print axioms find?_isSome_any
/-- info: 'Workflow.CaseRules.runsStep_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runsStep_rule
/-- info: 'Workflow.CaseRules.runsCond' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runsCond
/-- info: 'Workflow.CaseRules.runsAt_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runsAt_rule
/-- info: 'Workflow.CaseRules.runsAt_before' depends on axioms: [propext] -/
#guard_msgs in #print axioms runsAt_before
/-- info: 'Workflow.CaseRules.placed_runs_its_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms placed_runs_its_step
/-- info: 'Workflow.CaseRules.reportPlaced_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportPlaced_rule
/-- info: 'Workflow.CaseRules.forIn_placed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_placed
/-- info: 'Workflow.CaseRules.rolePlace_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rolePlace_rule
/-- info: 'Workflow.CaseRules.stepOfRole_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepOfRole_rule
/-- info: 'Workflow.CaseRules.weak_entry' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms weak_entry
/-- info: 'Workflow.CaseRules.highest_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms highest_eq
/-- info: 'Workflow.CaseRules.entryRun_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entryRun_rule
/-- info: 'Workflow.CaseRules.weak_runCmp' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms weak_runCmp
/-- info: 'Workflow.CaseRules.string_gt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms string_gt
/-- info: 'Workflow.CaseRules.runCmp_gt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runCmp_gt
/-- info: 'Workflow.CaseRules.roleEntryRun_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roleEntryRun_rule
/-- info: 'Workflow.CaseRules.rowThere_task' depends on axioms: [propext] -/
#guard_msgs in #print axioms rowThere_task
/-- info: 'Workflow.CaseRules.rowAt_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowAt_rule
/-- info: 'Workflow.CaseRules.find?_findIdx?' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms find?_findIdx?
/-- info: 'Workflow.CaseRules.taskIndex_rule' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskIndex_rule
/-- info: 'Workflow.CaseRules.claimOf_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms claimOf_rule
/-- info: 'Workflow.CaseRules.reportedRun_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportedRun_rule
/-- info: 'Workflow.CaseRules.ownRun_mem' depends on axioms: [propext] -/
#guard_msgs in #print axioms ownRun_mem
/-- info: 'Workflow.CaseRules.ownRunOn_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ownRunOn_rule
/-- info: 'Workflow.CaseRules.reportedPhase_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportedPhase_rule
/-- info: 'Workflow.CaseRules.current_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms current_rule
/-- info: 'Workflow.CaseRules.noPlanRows_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noPlanRows_eq
/-- info: 'Workflow.CaseRules.roleCond' depends on axioms: [propext] -/
#guard_msgs in #print axioms roleCond
/-- info: 'Workflow.CaseRules.scopeTask_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms scopeTask_rule
/-- info: 'Workflow.CaseRules.ranUnreported_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ranUnreported_rule
/-- info: 'Workflow.CaseRules.workingRoles_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workingRoles_eq
/-- info: 'Workflow.CaseRules.someWorks_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms someWorks_iff
/-- info: 'Workflow.CaseRules.worksAt_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms worksAt_iff
/-- info: 'Workflow.CaseRules.leftItsPhase_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms leftItsPhase_rule
/-- info: 'Workflow.CaseRules.entry_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_rule
/-- info: 'Workflow.CaseRules.row_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms row_rule
/-- info: 'Workflow.CaseRules.rowOn_task_place0' depends on axioms: [propext] -/
#guard_msgs in #print axioms rowOn_task_place0
/-- info: 'Workflow.CaseRules.worker_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms worker_rule
/-- info: 'Workflow.CaseRules.lateReviewReport_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lateReviewReport_rule
/-- info: 'Workflow.CaseRules.late_review_reads_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_review_reads_own
/-- info: 'Workflow.CaseRules.other_task_never_late' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms other_task_never_late
/-- info: 'Workflow.CaseRules.other_row_changes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms other_row_changes_nothing
/-- info: 'Workflow.CaseRules.rowAt_keeps_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowAt_keeps_key
/-- info: 'Workflow.CaseRules.row_place0_norun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms row_place0_norun
/-- info: 'Workflow.CaseRules.scope_none_reads_empty_id' depends on axioms: [propext] -/
#guard_msgs in #print axioms scope_none_reads_empty_id

end Workflow.CaseRules
