import Cores.PlanAlign.Types

/-!
# The anchors of a plan revision

The Lean copy of the anchor choice in `AlignPlanSteps`
(`packages/daemon/internal/core/workflow/plan_revision.go`: the contract in the doc comment at
lines 25-28, the table at lines 38-59, the score order and its step at lines 101-124).

The contract is stated apart from the program:

- `Common old next as`: `as` is a common subsequence of `old` and `next` by identity `(role, key)`.
  Its anchors ascend strictly on both sides, each anchor's `step` is the old step at its old index,
  and the new key at its new index is that step's identity.
- `NoWorse r s`: `r` ranks at or above `s` by five priorities, in order: more anchors; more anchored
  old steps that are running; more anchored old steps that are running or started; the
  lexicographically earlier list of old indices; the lexicographically earlier list of new
  indices. `lexEarlier` is the lexicographic order of Init's `List.lt` (`lexEarlier_iff_lt`).

The program `anchors` fills a table from the last old step up, as the Go fills `best`. Each cell
keeps the best anchor list itself, not only its score, so no reconstruction pass is needed. A cell
keeps the best of three candidates (skip the old step, skip the new key, or anchor the two) by
`NoWorse`. That choice is sound because `NoWorse` is total and transitive, and putting the same
anchor in front of both sides keeps it (`noWorse_cons`). The work is polynomial: one row per old
step, one cell per new key, and each comparison takes time linear in the lengths of its lists.

Theorems:

- `anchors_common`: the result is a common subsequence.
- `anchors_optimal`: no common subsequence ranks above the result, at any of the five priorities.
- `anchors_unique`: a common subsequence that ranks at or above the result is the result, so the
  contract fixes the output.
- `anchors_match`, `common_match`: an anchor names the old step at its old index, and the new key
  at its new index is that step's identity.
- `anchors_ordered`, `common_ordered`: the anchors satisfy `Ordered 0 0 old.length next.length`.
- `lexEarlier_iff_lt`: `lexEarlier` is Init's lexicographic `<` on `List Nat`.
-/

namespace Cores.PlanAlign

/-! ## The contract -/

/-- `lexEarlier x y`: `x` comes strictly before `y` in lexicographic order. A proper prefix comes
first. -/
def lexEarlier : List Nat → List Nat → Bool
  | [], [] => false
  | [], _ :: _ => true
  | _ :: _, [] => false
  | a :: x, b :: y => a < b || (a == b && lexEarlier x y)

/-- 1 when the anchored old step is running, else 0. -/
def runWeight (a : Anchor) : Nat := if a.step.running then 1 else 0

/-- 1 when the anchored old step is running or started, else 0: a running step counts as started,
as `planStepScore.plus` counts it. -/
def startWeight (a : Anchor) : Nat := if a.step.running || a.step.started then 1 else 0

/-- The number of anchored old steps that are running. -/
def runningMatched : List Anchor → Nat
  | [] => 0
  | a :: as => runWeight a + runningMatched as

/-- The number of anchored old steps that are running or started. -/
def startedMatched : List Anchor → Nat
  | [] => 0
  | a :: as => startWeight a + startedMatched as

/-- The old indices of an anchor list, in its order. -/
def oldIndices (as : List Anchor) : List Nat := as.map (·.previous)

/-- The new indices of an anchor list, in its order. -/
def newIndices (as : List Anchor) : List Nat := as.map (·.next)

/-- `NoWorse r s`: anchor list `r` ranks at or above anchor list `s`. The priorities, in order:

1. more anchors;
2. more anchored old steps that are running;
3. more anchored old steps that are running or started;
4. the lexicographically earlier list of old indices;
5. the lexicographically earlier list of new indices.

`r` ranks at or above `s` when `r` wins at the first priority where the two differ, or when the
two tie at all five. -/
abbrev NoWorse (r s : List Anchor) : Prop :=
  s.length < r.length ∨ s.length = r.length ∧
  (runningMatched s < runningMatched r ∨ runningMatched s = runningMatched r ∧
  (startedMatched s < startedMatched r ∨ startedMatched s = startedMatched r ∧
  (lexEarlier (oldIndices r) (oldIndices s) = true ∨ oldIndices r = oldIndices s ∧
  (lexEarlier (newIndices r) (newIndices s) = true ∨ newIndices r = newIndices s))))

/-- `CommonFrom old next i j as`: `as` is a common subsequence of `old` and `next` whose old indices
are at least `i` and whose new indices are at least `j`. Each anchor's old index holds its `step`,
its new index holds that step's identity, and the next anchor's indices are greater on both
sides. -/
def CommonFrom (old : List OldPlanStep) (next : List PlanStepKey) : Nat → Nat → List Anchor → Prop
  | _, _, [] => True
  | i, j, a :: rest =>
    i ≤ a.previous ∧ j ≤ a.next ∧ old[a.previous]? = some a.step ∧
      next[a.next]? = some a.step.identity ∧ CommonFrom old next (a.previous + 1) (a.next + 1) rest

/-- `Common old next as`: `as` is a common subsequence of `old` and `next` by identity: any one of
them, including each of several that tie. -/
def Common (old : List OldPlanStep) (next : List PlanStepKey) (as : List Anchor) : Prop :=
  CommonFrom old next 0 0 as

/-! ## The program -/

namespace Anchors

/-- The anchor of old step `o`, at old index `i`, to new index `j`. -/
abbrev anchorAt (i j : Nat) (o : OldPlanStep) : Anchor := { previous := i, next := j, step := o }

/-- Cell `t` of a row, or the empty list past its end. -/
def cellAt : List (List Anchor) → Nat → List Anchor
  | [], _ => []
  | c :: _, 0 => c
  | _ :: r, t + 1 => cellAt r t

/-- The first list unless the second ranks strictly above it. -/
def pick (x y : List Anchor) : List Anchor := if NoWorse x y then x else y

/-- The cell for old index `i` (step `o`) and new index `j` (key `k`), from the cell to its right
(`j + 1`), the cell below (`i + 1`) and the cell diagonally below (`i + 1`, `j + 1`). -/
def cell (i j : Nat) (o : OldPlanStep) (k : PlanStepKey) (right down diag : List Anchor) :
    List Anchor :=
  if o.identity = k then pick (anchorAt i j o :: diag) (pick right down) else pick right down

/-- The row of old index `i` (step `o`) from new index `j`, for the new keys `ks` from `j` on, given
`below`, the row of `i + 1` from `j`. Cells past the row's end are empty (`cellAt`). -/
def row (i : Nat) (o : OldPlanStep) : Nat → List PlanStepKey → List (List Anchor) →
    List (List Anchor)
  | _, [], _ => []
  | j, k :: ks, below =>
    let rest := row i o (j + 1) ks below.tail
    cell i j o k (cellAt rest 0) (cellAt below 0) (cellAt below 1) :: rest

/-- The rows of the old steps `os`, which start at old index `i`; the first row comes first. -/
def table (next : List PlanStepKey) : Nat → List OldPlanStep → List (List Anchor)
  | _, [] => []
  | i, o :: os => row i o 0 next (table next (i + 1) os)

end Anchors

/-- The anchors of a plan revision: the longest common subsequence of `old` and `next` by identity,
with ties broken by `NoWorse`. -/
def anchors (old : List OldPlanStep) (next : List PlanStepKey) : List Anchor :=
  Anchors.cellAt (Anchors.table next 0 old) 0

namespace Anchors

/-! ## The lexicographic order -/

theorem lexEarlier_irrefl (u : List Nat) : lexEarlier u u = false := by
  induction u with
  | nil => rfl
  | cons a u ih => simp [lexEarlier, ih, Nat.lt_irrefl]

theorem lexEarlier_cons_self (n : Nat) (u v : List Nat) :
    lexEarlier (n :: u) (n :: v) = lexEarlier u v := by
  simp [lexEarlier, Nat.lt_irrefl]

theorem lexEarlier_trans (u v w : List Nat) (h : lexEarlier u v = true)
    (g : lexEarlier v w = true) : lexEarlier u w = true := by
  induction u generalizing v w with
  | nil =>
    cases w with
    | nil => cases v <;> simp [lexEarlier] at g
    | cons c w => exact rfl
  | cons a u ih =>
    cases v with
    | nil => simp [lexEarlier] at h
    | cons b v =>
      cases w with
      | nil => simp [lexEarlier] at g
      | cons c w =>
        simp only [lexEarlier, Bool.or_eq_true, decide_eq_true_eq, Bool.and_eq_true, beq_iff_eq]
          at h g ⊢
        rcases h with h | ⟨rfl, h⟩
        · rcases g with g | ⟨rfl, -⟩
          · exact Or.inl (Nat.lt_trans h g)
          · exact Or.inl h
        · rcases g with g | ⟨rfl, g⟩
          · exact Or.inl g
          · exact Or.inr ⟨rfl, ih v w h g⟩

theorem lexEarlier_asymm {u v : List Nat} (h : lexEarlier u v = true) : lexEarlier v u = false := by
  cases hv : lexEarlier v u with
  | false => rfl
  | true =>
    have hu := lexEarlier_trans u v u h hv
    rw [lexEarlier_irrefl] at hu
    cases hu

theorem lexEarlier_trichotomy (u v : List Nat) :
    lexEarlier u v = true ∨ u = v ∨ lexEarlier v u = true := by
  induction u generalizing v with
  | nil =>
    cases v with
    | nil => exact Or.inr (Or.inl rfl)
    | cons b v => exact Or.inl rfl
  | cons a u ih =>
    cases v with
    | nil => exact Or.inr (Or.inr rfl)
    | cons b v =>
      simp only [lexEarlier, Bool.or_eq_true, decide_eq_true_eq, Bool.and_eq_true, beq_iff_eq,
        List.cons.injEq]
      rcases Nat.lt_trichotomy a b with h | rfl | h
      · exact Or.inl (Or.inl h)
      · rcases ih v with h | h | h
        · exact Or.inl (Or.inr ⟨rfl, h⟩)
        · exact Or.inr (Or.inl ⟨rfl, h⟩)
        · exact Or.inr (Or.inr (Or.inr ⟨rfl, h⟩))
      · exact Or.inr (Or.inr (Or.inl h))

/-! ## The ranking -/

/-- One "more is better" priority, then the rest. -/
theorem level_more_trans {a b c : Nat} {P Q R : Prop} (h : b < a ∨ b = a ∧ P)
    (g : c < b ∨ c = b ∧ Q) (k : P → Q → R) : c < a ∨ c = a ∧ R := by
  rcases h with h | ⟨h, hp⟩
  · rcases g with g | ⟨g, -⟩
    · exact Or.inl (by omega)
    · exact Or.inl (by omega)
  · rcases g with g | ⟨g, hq⟩
    · exact Or.inl (by omega)
    · exact Or.inr ⟨by omega, k hp hq⟩

/-- One "lexicographically earlier is better" priority, then the rest. -/
theorem level_earlier_trans {u v w : List Nat} {P Q R : Prop} (h : lexEarlier u v = true ∨ u = v ∧ P)
    (g : lexEarlier v w = true ∨ v = w ∧ Q) (k : P → Q → R) :
    lexEarlier u w = true ∨ u = w ∧ R := by
  rcases h with h | ⟨rfl, hp⟩
  · rcases g with g | ⟨rfl, -⟩
    · exact Or.inl (lexEarlier_trans _ _ _ h g)
    · exact Or.inl h
  · rcases g with g | ⟨rfl, hq⟩
    · exact Or.inl g
    · exact Or.inr ⟨rfl, k hp hq⟩

/-- The last priority. -/
theorem level_last_trans {u v w : List Nat} (h : lexEarlier u v = true ∨ u = v)
    (g : lexEarlier v w = true ∨ v = w) : lexEarlier u w = true ∨ u = w := by
  rcases h with h | rfl
  · rcases g with g | rfl
    · exact Or.inl (lexEarlier_trans _ _ _ h g)
    · exact Or.inl h
  · exact g

theorem noWorse_refl (x : List Anchor) : NoWorse x x :=
  Or.inr ⟨rfl, Or.inr ⟨rfl, Or.inr ⟨rfl, Or.inr ⟨rfl, Or.inr rfl⟩⟩⟩⟩

theorem noWorse_trans {x y z : List Anchor} (h : NoWorse x y) (g : NoWorse y z) : NoWorse x z := by
  refine level_more_trans h g (fun h g => ?_)
  refine level_more_trans h g (fun h g => ?_)
  refine level_more_trans h g (fun h g => ?_)
  refine level_earlier_trans h g (fun h g => ?_)
  exact level_last_trans h g

theorem noWorse_total (x y : List Anchor) : NoWorse x y ∨ NoWorse y x := by
  rcases Nat.lt_trichotomy y.length x.length with h1 | h1 | h1
  · exact Or.inl (Or.inl h1)
  rcases Nat.lt_trichotomy (runningMatched y) (runningMatched x) with h2 | h2 | h2
  · exact Or.inl (Or.inr ⟨h1, Or.inl h2⟩)
  rcases Nat.lt_trichotomy (startedMatched y) (startedMatched x) with h3 | h3 | h3
  · exact Or.inl (Or.inr ⟨h1, Or.inr ⟨h2, Or.inl h3⟩⟩)
  rcases lexEarlier_trichotomy (oldIndices x) (oldIndices y) with h4 | h4 | h4
  · exact Or.inl (Or.inr ⟨h1, Or.inr ⟨h2, Or.inr ⟨h3, Or.inl h4⟩⟩⟩)
  rcases lexEarlier_trichotomy (newIndices x) (newIndices y) with h5 | h5 | h5
  · exact Or.inl (Or.inr ⟨h1, Or.inr ⟨h2, Or.inr ⟨h3, Or.inr ⟨h4, Or.inl h5⟩⟩⟩⟩)
  · exact Or.inl (Or.inr ⟨h1, Or.inr ⟨h2, Or.inr ⟨h3, Or.inr ⟨h4, Or.inr h5⟩⟩⟩⟩)
  · exact Or.inr (Or.inr ⟨h1.symm, Or.inr ⟨h2.symm, Or.inr ⟨h3.symm, Or.inr ⟨h4.symm, Or.inl h5⟩⟩⟩⟩)
  · exact Or.inr (Or.inr ⟨h1.symm, Or.inr ⟨h2.symm, Or.inr ⟨h3.symm, Or.inl h4⟩⟩⟩)
  · exact Or.inr (Or.inr ⟨h1.symm, Or.inr ⟨h2.symm, Or.inl h3⟩⟩)
  · exact Or.inr (Or.inr ⟨h1.symm, Or.inl h2⟩)
  · exact Or.inr (Or.inl h1)

/-- The same anchor in front of both sides keeps the ranking. -/
theorem noWorse_cons (a : Anchor) {x y : List Anchor} (h : NoWorse x y) :
    NoWorse (a :: x) (a :: y) := by
  have e1 : (a :: x).length = x.length + 1 := rfl
  have e2 : (a :: y).length = y.length + 1 := rfl
  have e3 : runningMatched (a :: x) = runWeight a + runningMatched x := rfl
  have e4 : runningMatched (a :: y) = runWeight a + runningMatched y := rfl
  have e5 : startedMatched (a :: x) = startWeight a + startedMatched x := rfl
  have e6 : startedMatched (a :: y) = startWeight a + startedMatched y := rfl
  have e7 : lexEarlier (oldIndices (a :: x)) (oldIndices (a :: y)) =
      lexEarlier (oldIndices x) (oldIndices y) :=
    lexEarlier_cons_self a.previous (oldIndices x) (oldIndices y)
  have e8 : lexEarlier (newIndices (a :: x)) (newIndices (a :: y)) =
      lexEarlier (newIndices x) (newIndices y) :=
    lexEarlier_cons_self a.next (newIndices x) (newIndices y)
  rcases h with h | ⟨h1, h⟩
  · exact Or.inl (by omega)
  refine Or.inr ⟨by omega, ?_⟩
  rcases h with h | ⟨h2, h⟩
  · exact Or.inl (by omega)
  refine Or.inr ⟨by omega, ?_⟩
  rcases h with h | ⟨h3, h⟩
  · exact Or.inl (by omega)
  refine Or.inr ⟨by omega, ?_⟩
  rcases h with h | ⟨h4, h⟩
  · refine Or.inl ?_
    rw [e7]
    exact h
  have e9 : oldIndices (a :: x) = oldIndices (a :: y) := by
    show a.previous :: oldIndices x = a.previous :: oldIndices y
    rw [h4]
  refine Or.inr ⟨e9, ?_⟩
  rcases h with h | h
  · refine Or.inl ?_
    rw [e8]
    exact h
  · have e10 : newIndices (a :: x) = newIndices (a :: y) := by
      show a.next :: newIndices x = a.next :: newIndices y
      rw [h]
    exact Or.inr e10

/-- Two lists that rank at or above each other have the same old and new indices. -/
theorem noWorse_antisymm {x y : List Anchor} (h : NoWorse x y) (g : NoWorse y x) :
    oldIndices x = oldIndices y ∧ newIndices x = newIndices y := by
  rcases h with h | ⟨h1, h⟩ <;> rcases g with g | ⟨g1, g⟩
  · exfalso; omega
  · exfalso; omega
  · exfalso; omega
  rcases h with h | ⟨h2, h⟩ <;> rcases g with g | ⟨g2, g⟩
  · exfalso; omega
  · exfalso; omega
  · exfalso; omega
  rcases h with h | ⟨h3, h⟩ <;> rcases g with g | ⟨g3, g⟩
  · exfalso; omega
  · exfalso; omega
  · exfalso; omega
  rcases h with h | ⟨h4, h⟩ <;> rcases g with g | ⟨g4, g⟩
  · rw [lexEarlier_asymm h] at g; cases g
  · rw [g4, lexEarlier_irrefl] at h; cases h
  · rw [h4, lexEarlier_irrefl] at g; cases g
  refine ⟨h4, ?_⟩
  rcases h with h | h <;> rcases g with g | g
  · rw [lexEarlier_asymm h] at g; cases g
  · rw [g, lexEarlier_irrefl] at h; cases h
  · rw [h, lexEarlier_irrefl] at g; cases g
  · exact h

theorem pick_cases {P : List Anchor → Prop} {x y : List Anchor} (hx : P x) (hy : P y) :
    P (pick x y) := by
  unfold pick
  by_cases h : NoWorse x y
  · rw [ite_eq_left h]; exact hx
  · rw [ite_eq_right h]; exact hy

theorem pick_noWorse (x y : List Anchor) : NoWorse (pick x y) x ∧ NoWorse (pick x y) y := by
  unfold pick
  by_cases h : NoWorse x y
  · rw [ite_eq_left h]; exact ⟨noWorse_refl x, h⟩
  · rw [ite_eq_right h]; exact ⟨(noWorse_total x y).resolve_left h, noWorse_refl y⟩

/-! ## Common subsequences -/

theorem commonFrom_nil {old : List OldPlanStep} {next : List PlanStepKey} {i j : Nat} :
    CommonFrom old next i j [] := trivial

theorem commonFrom_cons {old : List OldPlanStep} {next : List PlanStepKey} {i j : Nat} {a : Anchor}
    {rest : List Anchor} :
    CommonFrom old next i j (a :: rest) ↔
      (i ≤ a.previous ∧ j ≤ a.next ∧ old[a.previous]? = some a.step ∧
        next[a.next]? = some a.step.identity ∧
        CommonFrom old next (a.previous + 1) (a.next + 1) rest) :=
  Iff.rfl

theorem commonFrom_mono {old : List OldPlanStep} {next : List PlanStepKey} {i j i' j' : Nat}
    {as : List Anchor} (hi : i ≤ i') (hj : j ≤ j') (h : CommonFrom old next i' j' as) :
    CommonFrom old next i j as := by
  cases as with
  | nil => exact commonFrom_nil
  | cons a rest =>
    rw [commonFrom_cons] at h ⊢
    exact ⟨Nat.le_trans hi h.1, Nat.le_trans hj h.2.1, h.2.2⟩

theorem anchor_ext : ∀ {a b : Anchor}, a.previous = b.previous → a.next = b.next →
    a.step = b.step → a = b
  | ⟨_, _, _⟩, ⟨_, _, _⟩, rfl, rfl, rfl => rfl

/-- A common subsequence from `(i, j)` skips old index `i`, or skips new index `j`, or starts with the
anchor of old index `i` to new index `j`. -/
theorem common_cases {old : List OldPlanStep} {next : List PlanStepKey} {i j : Nat}
    {as : List Anchor} (h : CommonFrom old next i j as) :
    CommonFrom old next (i + 1) j as ∨ CommonFrom old next i (j + 1) as ∨
      ∃ a rest, as = a :: rest ∧ a.previous = i ∧ a.next = j ∧ old[i]? = some a.step ∧
        next[j]? = some a.step.identity ∧ CommonFrom old next (i + 1) (j + 1) rest := by
  cases as with
  | nil => exact Or.inl commonFrom_nil
  | cons a rest =>
    rw [commonFrom_cons] at h
    obtain ⟨h1, h2, h3, h4, h5⟩ := h
    by_cases p : i < a.previous
    · refine Or.inl ?_
      rw [commonFrom_cons]
      exact ⟨by omega, h2, h3, h4, h5⟩
    · by_cases q : j < a.next
      · refine Or.inr (Or.inl ?_)
        rw [commonFrom_cons]
        exact ⟨h1, by omega, h3, h4, h5⟩
      · have e1 : a.previous = i := by omega
        have e2 : a.next = j := by omega
        refine Or.inr (Or.inr ⟨a, rest, rfl, e1, e2, ?_, ?_, ?_⟩)
        · rw [← e1]; exact h3
        · rw [← e2]; exact h4
        · rw [← e1, ← e2]; exact h5

theorem commonFrom_mem {old : List OldPlanStep} {next : List PlanStepKey} {a : Anchor} :
    ∀ (as : List Anchor) (i j : Nat), CommonFrom old next i j as → a ∈ as →
      old[a.previous]? = some a.step ∧ next[a.next]? = some a.step.identity
  | [], _, _, _, hm => absurd hm List.not_mem_nil
  | b :: rest, _, _, h, hm => by
    rw [commonFrom_cons] at h
    rcases List.mem_cons.mp hm with e | hm
    · rw [e]; exact ⟨h.2.2.1, h.2.2.2.1⟩
    · exact commonFrom_mem rest _ _ h.2.2.2.2 hm

theorem commonFrom_ordered {old : List OldPlanStep} {next : List PlanStepKey} :
    ∀ (as : List Anchor) (i j : Nat), i ≤ old.length → j ≤ next.length →
      CommonFrom old next i j as → Ordered i j old.length next.length as
  | [], _, _, hi, hj, _ => ⟨hi, hj⟩
  | a :: rest, _, _, _, _, h => by
    rw [commonFrom_cons] at h
    obtain ⟨h1, h2, h3, h4, h5⟩ := h
    obtain ⟨l1, -⟩ := List.getElem?_eq_some_iff.mp h3
    obtain ⟨l2, -⟩ := List.getElem?_eq_some_iff.mp h4
    exact ⟨h1, h2, commonFrom_ordered rest (a.previous + 1) (a.next + 1) (by omega) (by omega) h5⟩

theorem oldIndices_cons (a : Anchor) (as : List Anchor) :
    oldIndices (a :: as) = a.previous :: oldIndices as := rfl

theorem newIndices_cons (a : Anchor) (as : List Anchor) :
    newIndices (a :: as) = a.next :: newIndices as := rfl

/-- Two common subsequences with the same old and new indices are equal: the old index fixes the
step. -/
theorem commonFrom_eq {old : List OldPlanStep} {next : List PlanStepKey} :
    ∀ (x y : List Anchor) (i j i' j' : Nat), CommonFrom old next i j x →
      CommonFrom old next i' j' y → oldIndices x = oldIndices y → newIndices x = newIndices y →
      x = y
  | [], [], _, _, _, _, _, _, _, _ => rfl
  | [], _ :: _, _, _, _, _, _, _, ho, _ => by simp [oldIndices] at ho
  | _ :: _, [], _, _, _, _, _, _, ho, _ => by simp [oldIndices] at ho
  | a :: x, b :: y, _, _, _, _, hx, hy, ho, hn => by
    rw [commonFrom_cons] at hx hy
    have ho' : a.previous = b.previous ∧ oldIndices x = oldIndices y := by
      rw [oldIndices_cons, oldIndices_cons, List.cons.injEq] at ho
      exact ho
    have hn' : a.next = b.next ∧ newIndices x = newIndices y := by
      rw [newIndices_cons, newIndices_cons, List.cons.injEq] at hn
      exact hn
    have hs : a.step = b.step := by
      have h := hx.2.2.1
      rw [ho'.1, hy.2.2.1] at h
      exact (Option.some.inj h).symm
    rw [anchor_ext ho'.1 hn'.1 hs, commonFrom_eq x y _ _ _ _ hx.2.2.2.2 hy.2.2.2.2 ho'.2 hn'.2]

/-! ## The table holds the best list of every cell -/

/-- `BestFrom old next i j c`: `c` is a common subsequence from `(i, j)`, and no common subsequence
from `(i, j)` ranks above it. -/
abbrev BestFrom (old : List OldPlanStep) (next : List PlanStepKey) (i j : Nat) (c : List Anchor) :
    Prop :=
  CommonFrom old next i j c ∧ ∀ as, CommonFrom old next i j as → NoWorse c as

theorem best_nil_old {old : List OldPlanStep} {next : List PlanStepKey} {i j : Nat}
    (h : ∀ t, old[i + t]? = none) : BestFrom old next i j [] := by
  refine ⟨commonFrom_nil, fun as has => ?_⟩
  cases as with
  | nil => exact noWorse_refl []
  | cons a rest =>
    rw [commonFrom_cons] at has
    obtain ⟨h1, -, h3, -, -⟩ := has
    have e := h (a.previous - i)
    rw [show i + (a.previous - i) = a.previous by omega, h3] at e
    simp at e

theorem best_nil_next {old : List OldPlanStep} {next : List PlanStepKey} {i j : Nat}
    (h : ∀ t, next[j + t]? = none) : BestFrom old next i j [] := by
  refine ⟨commonFrom_nil, fun as has => ?_⟩
  cases as with
  | nil => exact noWorse_refl []
  | cons a rest =>
    rw [commonFrom_cons] at has
    obtain ⟨-, h2, -, h4, -⟩ := has
    have e := h (a.next - j)
    rw [show j + (a.next - j) = a.next by omega, h4] at e
    simp at e

/-- The recurrence: a cell built from the best lists of its three neighbours is the best list of
its own position. -/
theorem cell_best {old : List OldPlanStep} {next : List PlanStepKey} {i j : Nat} {o : OldPlanStep}
    {k : PlanStepKey} {right down diag : List Anchor}
    (hi : old[i]? = some o) (hj : next[j]? = some k)
    (hr : BestFrom old next i (j + 1) right) (hd : BestFrom old next (i + 1) j down)
    (hg : BestFrom old next (i + 1) (j + 1) diag) :
    BestFrom old next i j (cell i j o k right down diag) := by
  have hsc : CommonFrom old next i j (pick right down) :=
    pick_cases (P := CommonFrom old next i j) (commonFrom_mono (by omega) (by omega) hr.1)
      (commonFrom_mono (by omega) (by omega) hd.1)
  have hsr := (pick_noWorse right down).1
  have hsd := (pick_noWorse right down).2
  have hskip : ∀ as, (CommonFrom old next (i + 1) j as ∨ CommonFrom old next i (j + 1) as) →
      NoWorse (pick right down) as := by
    intro as h
    rcases h with h | h
    · exact noWorse_trans hsd (hd.2 as h)
    · exact noWorse_trans hsr (hr.2 as h)
  unfold cell
  by_cases hm : o.identity = k
  · rw [ite_eq_left hm]
    have hk : next[j]? = some o.identity := by rw [hm]; exact hj
    have hmc : CommonFrom old next i j (anchorAt i j o :: diag) := by
      rw [commonFrom_cons]
      exact ⟨Nat.le_refl i, Nat.le_refl j, hi, hk, hg.1⟩
    have hp := pick_noWorse (anchorAt i j o :: diag) (pick right down)
    refine ⟨pick_cases (P := CommonFrom old next i j) hmc hsc, fun as h => ?_⟩
    rcases common_cases h with h' | h' | ⟨a, rest, rfl, e1, e2, h3, -, h5⟩
    · exact noWorse_trans hp.2 (hskip as (Or.inl h'))
    · exact noWorse_trans hp.2 (hskip as (Or.inr h'))
    · have hs : a.step = o := by
        rw [hi] at h3
        exact (Option.some.inj h3).symm
      have ha : a = anchorAt i j o := @anchor_ext a (anchorAt i j o) e1 e2 hs
      rw [ha]
      exact noWorse_trans hp.1 (noWorse_cons (anchorAt i j o) (hg.2 rest h5))
  · rw [ite_eq_right hm]
    refine ⟨hsc, fun as h => ?_⟩
    rcases common_cases h with h' | h' | ⟨a, rest, rfl, e1, e2, h3, h4, h5⟩
    · exact hskip as (Or.inl h')
    · exact hskip as (Or.inr h')
    · exfalso
      apply hm
      have hs : a.step = o := by
        rw [hi] at h3
        exact (Option.some.inj h3).symm
      rw [hj, hs] at h4
      exact (Option.some.inj h4).symm

theorem cellAt_nil (t : Nat) : cellAt [] t = [] := by cases t <;> rfl

theorem cellAt_cons_zero (c : List Anchor) (r : List (List Anchor)) : cellAt (c :: r) 0 = c := rfl

theorem cellAt_cons_succ (c : List Anchor) (r : List (List Anchor)) (t : Nat) :
    cellAt (c :: r) (t + 1) = cellAt r t := rfl

theorem cellAt_tail (r : List (List Anchor)) (t : Nat) : cellAt r.tail t = cellAt r (t + 1) := by
  cases r <;> cases t <;> rfl

theorem row_nil (i : Nat) (o : OldPlanStep) (j : Nat) (below : List (List Anchor)) :
    row i o j [] below = [] := rfl

theorem row_cons (i : Nat) (o : OldPlanStep) (j : Nat) (k : PlanStepKey) (ks : List PlanStepKey)
    (below : List (List Anchor)) :
    row i o j (k :: ks) below =
      cell i j o k (cellAt (row i o (j + 1) ks below.tail) 0) (cellAt below 0) (cellAt below 1) ::
        row i o (j + 1) ks below.tail := rfl

theorem table_nil (next : List PlanStepKey) (i : Nat) : table next i [] = [] := rfl

theorem table_cons (next : List PlanStepKey) (i : Nat) (o : OldPlanStep) (os : List OldPlanStep) :
    table next i (o :: os) = row i o 0 next (table next (i + 1) os) := rfl

/-- Every cell of a row is the best list of its position, given the same of the row below. `ks`
holds the new keys from `j` on. -/
theorem row_good {old : List OldPlanStep} {next : List PlanStepKey} {i : Nat} {o : OldPlanStep}
    (hi : old[i]? = some o) (ks : List PlanStepKey) :
    ∀ (j : Nat) (below : List (List Anchor)), (∀ t, next[j + t]? = ks[t]?) →
      (∀ t, BestFrom old next (i + 1) (j + t) (cellAt below t)) →
      ∀ t, BestFrom old next i (j + t) (cellAt (row i o j ks below) t) := by
  induction ks with
  | nil =>
    intro j below hk _ t
    rw [row_nil, cellAt_nil]
    apply best_nil_next
    intro s
    have h := hk (t + s)
    rw [List.getElem?_nil, ← Nat.add_assoc] at h
    exact h
  | cons k ks ih =>
    intro j below hk hb t
    have hk0 : next[j]? = some k := by
      have h := hk 0
      rw [Nat.add_zero, List.getElem?_cons_zero] at h
      exact h
    have hk1 : ∀ s, next[j + 1 + s]? = ks[s]? := by
      intro s
      have h := hk (s + 1)
      rw [show j + (s + 1) = j + 1 + s by omega, List.getElem?_cons_succ] at h
      exact h
    have hb1 : ∀ s, BestFrom old next (i + 1) (j + 1 + s) (cellAt below.tail s) := by
      intro s
      rw [cellAt_tail]
      have h := hb (s + 1)
      rw [show j + (s + 1) = j + 1 + s by omega] at h
      exact h
    have hrest := ih (j + 1) below.tail hk1 hb1
    rw [row_cons]
    cases t with
    | zero =>
      rw [cellAt_cons_zero, Nat.add_zero]
      have hr := hrest 0
      have hd := hb 0
      rw [Nat.add_zero] at hr hd
      exact cell_best hi hk0 hr hd (hb 1)
    | succ t =>
      rw [cellAt_cons_succ]
      have h := hrest t
      rw [show j + 1 + t = j + (t + 1) by omega] at h
      exact h

/-- Every cell of the table is the best list of its position. `os` holds the old steps from `i`
on. -/
theorem table_good {old : List OldPlanStep} {next : List PlanStepKey} (os : List OldPlanStep) :
    ∀ i, (∀ t, old[i + t]? = os[t]?) → ∀ t, BestFrom old next i t (cellAt (table next i os) t) := by
  induction os with
  | nil =>
    intro i ho t
    rw [table_nil, cellAt_nil]
    apply best_nil_old
    intro s
    have h := ho s
    rw [List.getElem?_nil] at h
    exact h
  | cons o os ih =>
    intro i ho t
    have ho0 : old[i]? = some o := by
      have h := ho 0
      rw [Nat.add_zero, List.getElem?_cons_zero] at h
      exact h
    have ho1 : ∀ s, old[i + 1 + s]? = os[s]? := by
      intro s
      have h := ho (s + 1)
      rw [show i + (s + 1) = i + 1 + s by omega, List.getElem?_cons_succ] at h
      exact h
    have hb := ih (i + 1) ho1
    rw [table_cons]
    have h := row_good (next := next) ho0 next 0 (table next (i + 1) os)
      (fun s => by rw [Nat.zero_add]) (fun s => by rw [Nat.zero_add]; exact hb s) t
    rw [Nat.zero_add] at h
    exact h

theorem anchors_best (old : List OldPlanStep) (next : List PlanStepKey) :
    BestFrom old next 0 0 (anchors old next) :=
  table_good (old := old) (next := next) old 0 (fun t => by rw [Nat.zero_add]) 0

end Anchors

/-! ## The theorems -/

/-- `lexEarlier` is Init's lexicographic order on `List Nat`. -/
theorem lexEarlier_iff_lt : ∀ u v : List Nat, lexEarlier u v = true ↔ u < v
  | [], [] => by simp [lexEarlier]
  | [], _ :: _ => by simp [lexEarlier]
  | _ :: _, [] => by simp [lexEarlier]
  | a :: u, b :: v => by
    rw [List.cons_lt_cons_iff, ← lexEarlier_iff_lt u v]
    simp [lexEarlier]

/-- The anchors are a common subsequence of `old` and `next` by identity. -/
theorem anchors_common (old : List OldPlanStep) (next : List PlanStepKey) :
    Common old next (anchors old next) :=
  (Anchors.anchors_best old next).1

/-- No common subsequence ranks above the anchors: each has fewer anchors, or as many and fewer
running steps, or as many and fewer running or started steps, or as many and a lexicographically
later list of old indices, or the same old indices and a lexicographically later or equal list of
new indices. -/
theorem anchors_optimal (old : List OldPlanStep) (next : List PlanStepKey) (as : List Anchor)
    (h : Common old next as) : NoWorse (anchors old next) as :=
  (Anchors.anchors_best old next).2 as h

/-- A common subsequence that ranks at or above the anchors is the anchors: the five priorities
leave no tie between two different common subsequences. -/
theorem anchors_unique (old : List OldPlanStep) (next : List PlanStepKey) (as : List Anchor)
    (h : Common old next as) (hb : NoWorse as (anchors old next)) : as = anchors old next := by
  have g := anchors_optimal old next as h
  obtain ⟨ho, hn⟩ := Anchors.noWorse_antisymm hb g
  exact Anchors.commonFrom_eq as (anchors old next) 0 0 0 0 h (anchors_common old next) ho hn

/-- Each anchor of a common subsequence names the old step at its old index, and the new key at its
new index is that step's identity. -/
theorem common_match {old : List OldPlanStep} {next : List PlanStepKey} {as : List Anchor}
    {a : Anchor} (h : Common old next as) (hm : a ∈ as) :
    old[a.previous]? = some a.step ∧ next[a.next]? = some a.step.identity :=
  Anchors.commonFrom_mem as 0 0 h hm

/-- Each anchor names the old step at its old index, and the new key at its new index is that
step's identity. -/
theorem anchors_match (old : List OldPlanStep) (next : List PlanStepKey) {a : Anchor}
    (h : a ∈ anchors old next) :
    old[a.previous]? = some a.step ∧ next[a.next]? = some a.step.identity :=
  common_match (anchors_common old next) h

/-- A common subsequence ascends strictly on both sides, within both lists. -/
theorem common_ordered {old : List OldPlanStep} {next : List PlanStepKey} {as : List Anchor}
    (h : Common old next as) : Ordered 0 0 old.length next.length as :=
  Anchors.commonFrom_ordered as 0 0 (Nat.zero_le _) (Nat.zero_le _) h

/-- The anchors ascend strictly on both sides, within both lists. -/
theorem anchors_ordered (old : List OldPlanStep) (next : List PlanStepKey) :
    Ordered 0 0 old.length next.length (anchors old next) :=
  common_ordered (anchors_common old next)

/-! ## Cases at concrete inputs

Each case fixes one priority against the next one down, so a misread priority in the contract or a
wrong choice in the program fails here. -/

namespace Anchors.Cases

def a0 : OldPlanStep := { identity := { role := "impl", key := "a" }, running := false, started := false }
def b0 : OldPlanStep := { identity := { role := "impl", key := "b" }, running := false, started := false }
def c0 : OldPlanStep := { identity := { role := "impl", key := "c" }, running := false, started := false }
def aRunning : OldPlanStep := { a0 with running := true }
def bRunning : OldPlanStep := { b0 with running := true }
def bStarted : OldPlanStep := { b0 with started := true }

/-- At equal length and weights, the earlier old index wins. -/
theorem case_old_index :
    anchors [a0, b0] [b0.identity, a0.identity] = [{ previous := 0, next := 1, step := a0 }] := by
  decide +kernel

/-- A running step outranks an earlier old index. -/
theorem case_running :
    anchors [a0, bRunning] [bRunning.identity, a0.identity] =
      [{ previous := 1, next := 0, step := bRunning }] := by
  decide +kernel

/-- A started step outranks an earlier old index. -/
theorem case_started :
    anchors [a0, bStarted] [bStarted.identity, a0.identity] =
      [{ previous := 1, next := 0, step := bStarted }] := by
  decide +kernel

/-- The started flag does not break a tie between two running steps. -/
theorem case_running_counts_as_started :
    anchors [aRunning, { bRunning with started := true }] [bRunning.identity, aRunning.identity] =
      [{ previous := 0, next := 1, step := aRunning }] := by
  decide +kernel

/-- More anchors outrank a running step. -/
theorem case_length :
    anchors [aRunning, b0, c0] [b0.identity, c0.identity, aRunning.identity] =
      [{ previous := 1, next := 0, step := b0 }, { previous := 2, next := 1, step := c0 }] := by
  decide +kernel

/-- At the same old indices, the earlier new index wins. -/
theorem case_new_index :
    anchors [a0] [a0.identity, a0.identity] = [{ previous := 0, next := 0, step := a0 }] := by
  decide +kernel

end Anchors.Cases

end Cores.PlanAlign
