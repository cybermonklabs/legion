import Cores.PlanAlign.Types

/-!
# The gaps between anchors

`render i j m n as` writes the pairs of an alignment whose anchors are `as`, from old index `i`
and new index `j` up to the ends `m` and `n` (exclusive). Before each anchor, and after the last,
a gap pairs its first unmatched old and new steps in order, then lists the surplus old steps as
removals and the surplus new steps as additions. This is the `gap` closure of Go's
`AlignPlanSteps` (`internal/core/workflow/plan_revision.go`).

`gap_rule` states the executable gap as three lists described apart from it. `render_previous`
and `render_next` state that, for anchors that move forward (`Ordered`), the old indices of the
output are exactly `i, …, m - 1` in ascending order and the new indices exactly `j, …, n - 1`.
`render_anchor_mem` states that every anchor's pair is in the output.
-/

namespace Cores.PlanAlign

/-- `gapPaired c i j` pairs `c` steps in order: old `i, i + 1, …` with new `j, j + 1, …`. -/
def gapPaired : Nat → Nat → Nat → List Pair
  | 0, _, _ => []
  | c + 1, i, j => (some i, some j) :: gapPaired c (i + 1) (j + 1)

/-- `gapRemoved c i` removes the `c` old steps `i, i + 1, …`. -/
def gapRemoved : Nat → Nat → List Pair
  | 0, _ => []
  | c + 1, i => (some i, none) :: gapRemoved c (i + 1)

/-- `gapAdded c j` adds the `c` new steps `j, j + 1, …`. -/
def gapAdded : Nat → Nat → List Pair
  | 0, _ => []
  | c + 1, j => (none, some j) :: gapAdded c (j + 1)

/--
The gap from old index `i` and new index `j` up to old `a` and new `b` (exclusive): pair the
first `min (a - i) (b - j)` steps, then remove the surplus old steps, then add the surplus new.
-/
def gap (i j a b : Nat) : List Pair :=
  gapPaired (min (a - i) (b - j)) i j ++
    gapRemoved (a - i - min (a - i) (b - j)) (i + min (a - i) (b - j)) ++
    gapAdded (b - j - min (a - i) (b - j)) (j + min (a - i) (b - j))

/-- Each anchor closes the gap before it and is paired; the last gap runs to `m` and `n`. -/
def render (i j m n : Nat) : List Anchor → List Pair
  | [] => gap i j m n
  | a :: rest =>
    gap i j a.previous a.next ++
      (some a.previous, some a.next) :: render (a.previous + 1) (a.next + 1) m n rest

theorem render_nil (i j m n : Nat) : render i j m n [] = gap i j m n := rfl

theorem render_cons (i j m n : Nat) (a : Anchor) (rest : List Anchor) :
    render i j m n (a :: rest) =
      gap i j a.previous a.next ++
        (some a.previous, some a.next) :: render (a.previous + 1) (a.next + 1) m n rest := rfl

theorem gapPaired_succ (c i j : Nat) :
    gapPaired (c + 1) i j = (some i, some j) :: gapPaired c (i + 1) (j + 1) := rfl

theorem gapRemoved_succ (c i : Nat) :
    gapRemoved (c + 1) i = (some i, none) :: gapRemoved c (i + 1) := rfl

theorem gapAdded_succ (c j : Nat) :
    gapAdded (c + 1) j = (none, some j) :: gapAdded c (j + 1) := rfl

/-! ## Projections of one pair -/

private theorem previous_some (x : Nat) (y : Option Nat) (l : List Pair) :
    (((some x, y) : Pair) :: l).filterMap Prod.fst = x :: l.filterMap Prod.fst := rfl

private theorem previous_none (y : Option Nat) (l : List Pair) :
    (((none, y) : Pair) :: l).filterMap Prod.fst = l.filterMap Prod.fst := rfl

private theorem next_some (x : Option Nat) (y : Nat) (l : List Pair) :
    (((x, some y) : Pair) :: l).filterMap Prod.snd = y :: l.filterMap Prod.snd := rfl

private theorem next_none (x : Option Nat) (l : List Pair) :
    (((x, none) : Pair) :: l).filterMap Prod.snd = l.filterMap Prod.snd := rfl

/-! ## Projections of the three parts of a gap -/

theorem gapPaired_previous (c i j : Nat) :
    (gapPaired c i j).filterMap Prod.fst = List.range' i c := by
  induction c generalizing i j with
  | zero => rfl
  | succ c ih => rw [gapPaired_succ, previous_some, ih, List.range'_succ]

theorem gapPaired_next (c i j : Nat) :
    (gapPaired c i j).filterMap Prod.snd = List.range' j c := by
  induction c generalizing i j with
  | zero => rfl
  | succ c ih => rw [gapPaired_succ, next_some, ih, List.range'_succ]

theorem gapRemoved_previous (c i : Nat) :
    (gapRemoved c i).filterMap Prod.fst = List.range' i c := by
  induction c generalizing i with
  | zero => rfl
  | succ c ih => rw [gapRemoved_succ, previous_some, ih, List.range'_succ]

theorem gapRemoved_next (c i : Nat) : (gapRemoved c i).filterMap Prod.snd = [] := by
  induction c generalizing i with
  | zero => rfl
  | succ c ih => rw [gapRemoved_succ, next_none, ih]

theorem gapAdded_previous (c j : Nat) : (gapAdded c j).filterMap Prod.fst = [] := by
  induction c generalizing j with
  | zero => rfl
  | succ c ih => rw [gapAdded_succ, previous_none, ih]

theorem gapAdded_next (c j : Nat) :
    (gapAdded c j).filterMap Prod.snd = List.range' j c := by
  induction c generalizing j with
  | zero => rfl
  | succ c ih => rw [gapAdded_succ, next_some, ih, List.range'_succ]

/-! ## Projections of a gap -/

/-- A gap lists the old indices `i, …, a - 1` once each, in order. -/
theorem gap_previous (i j a b : Nat) :
    (gap i j a b).filterMap Prod.fst = List.range' i (a - i) := by
  have hk : min (a - i) (b - j) + (a - i - min (a - i) (b - j)) = a - i := by omega
  unfold gap
  rw [List.filterMap_append, List.filterMap_append, gapPaired_previous, gapRemoved_previous,
    gapAdded_previous, List.append_nil, List.range'_append_1, hk]

/-- A gap lists the new indices `j, …, b - 1` once each, in order. -/
theorem gap_next (i j a b : Nat) :
    (gap i j a b).filterMap Prod.snd = List.range' j (b - j) := by
  have hk : min (a - i) (b - j) + (b - j - min (a - i) (b - j)) = b - j := by omega
  unfold gap
  rw [List.filterMap_append, List.filterMap_append, gapPaired_next, gapRemoved_next,
    gapAdded_next, List.append_nil, List.range'_append_1, hk]

/-! ## The gap rule -/

private theorem paired_zip (i j p q : Nat) :
    ((List.range' i p).zip (List.range' j q)).map (fun x => ((some x.1, some x.2) : Pair)) =
      gapPaired (min p q) i j := by
  induction p generalizing i j q with
  | zero =>
    have h0 : min 0 q = 0 := by omega
    rw [h0] <;> rfl
  | succ p ih =>
    cases q with
    | zero =>
      have h0 : min (p + 1) 0 = 0 := by omega
      rw [h0] <;> rfl
    | succ q =>
      have h1 : min (p + 1) (q + 1) = min p q + 1 := by omega
      rw [h1, gapPaired_succ, ← ih] <;> rfl

private theorem drop_range' (s p q : Nat) :
    (List.range' s p).drop q = List.range' (s + q) (p - q) := by
  induction q generalizing s p with
  | zero => rfl
  | succ q ih =>
    cases p with
    | zero =>
      have h0 : 0 - (q + 1) = 0 := by omega
      rw [h0] <;> rfl
    | succ p =>
      have e1 : s + 1 + q = s + (q + 1) := by omega
      have e2 : p + 1 - (q + 1) = p - q := by omega
      rw [List.range'_succ, List.drop_succ_cons, ih, e1, e2]

private theorem removed_map (c s : Nat) :
    gapRemoved c s = (List.range' s c).map (fun x => ((some x, none) : Pair)) := by
  induction c generalizing s with
  | zero => rfl
  | succ c ih => rw [gapRemoved_succ, ih, List.range'_succ, List.map_cons]

private theorem added_map (c s : Nat) :
    gapAdded c s = (List.range' s c).map (fun y => ((none, some y) : Pair)) := by
  induction c generalizing s with
  | zero => rfl
  | succ c ih => rw [gapAdded_succ, ih, List.range'_succ, List.map_cons]

/--
The gap from `(i, j)` to `(a, b)` is three lists: the old indices `i, …, a - 1` zipped in order
with the new indices `j, …, b - 1` (the zip stops at the shorter side); then the old indices
left after the first `b - j`, removed; then the new indices left after the first `a - i`, added.
-/
theorem gap_rule (i j a b : Nat) :
    gap i j a b =
      ((List.range' i (a - i)).zip (List.range' j (b - j))).map
          (fun x => ((some x.1, some x.2) : Pair)) ++
        ((List.range' i (a - i)).drop (b - j)).map (fun x => ((some x, none) : Pair)) ++
        ((List.range' j (b - j)).drop (a - i)).map (fun y => ((none, some y) : Pair)) := by
  have e1 : List.range' (i + min (a - i) (b - j)) (a - i - min (a - i) (b - j)) =
      List.range' (i + (b - j)) (a - i - (b - j)) :=
    List.range'_inj.mpr ⟨by omega, by omega⟩
  have e2 : List.range' (j + min (a - i) (b - j)) (b - j - min (a - i) (b - j)) =
      List.range' (j + (a - i)) (b - j - (a - i)) :=
    List.range'_inj.mpr ⟨by omega, by omega⟩
  rw [paired_zip, drop_range', drop_range', ← e1, ← e2]
  unfold gap
  rw [removed_map, added_map]

/-! ## Projections of the rendered alignment -/

/-- Forward anchors end no later than the ends. -/
theorem ordered_le_end {i j m n : Nat} {as : List Anchor} (h : Ordered i j m n as) :
    i ≤ m ∧ j ≤ n := by
  induction as generalizing i j with
  | nil => exact h
  | cons a rest ih =>
    have h' : i ≤ a.previous ∧ j ≤ a.next ∧ Ordered (a.previous + 1) (a.next + 1) m n rest := h
    have hr := @ih _ _ h'.2.2
    omega

private theorem range'_around {s p e : Nat} (h₁ : s ≤ p) (h₂ : p + 1 ≤ e) :
    List.range' s (p - s) ++ p :: List.range' (p + 1) (e - (p + 1)) = List.range' s (e - s) := by
  have hp : s + (p - s) = p := by omega
  have he : p - s + (e - (p + 1) + 1) = e - s := by omega
  rw [← he, ← List.range'_append_1, hp, List.range'_succ]

/-- With forward anchors, the old indices of the output are `i, …, m - 1`, once each, in order. -/
theorem render_previous {i j m n : Nat} {as : List Anchor} (h : Ordered i j m n as) :
    (render i j m n as).filterMap Prod.fst = List.range' i (m - i) := by
  induction as generalizing i j with
  | nil => rw [render_nil, gap_previous]
  | cons a rest ih =>
    have h' : i ≤ a.previous ∧ j ≤ a.next ∧ Ordered (a.previous + 1) (a.next + 1) m n rest := h
    have hm : a.previous + 1 ≤ m := (ordered_le_end h'.2.2).1
    rw [render_cons, List.filterMap_append, gap_previous, previous_some, @ih _ _ h'.2.2]
    exact range'_around h'.1 hm

/-- With forward anchors, the new indices of the output are `j, …, n - 1`, once each, in order. -/
theorem render_next {i j m n : Nat} {as : List Anchor} (h : Ordered i j m n as) :
    (render i j m n as).filterMap Prod.snd = List.range' j (n - j) := by
  induction as generalizing i j with
  | nil => rw [render_nil, gap_next]
  | cons a rest ih =>
    have h' : i ≤ a.previous ∧ j ≤ a.next ∧ Ordered (a.previous + 1) (a.next + 1) m n rest := h
    have hn : a.next + 1 ≤ n := (ordered_le_end h'.2.2).2
    rw [render_cons, List.filterMap_append, gap_next, next_some, @ih _ _ h'.2.2]
    exact range'_around h'.2.1 hn

/-- Every anchor's pair is in the output, whatever the anchors. -/
theorem render_anchor_mem {i j m n : Nat} {as : List Anchor} {a : Anchor} (h : a ∈ as) :
    ((some a.previous, some a.next) : Pair) ∈ render i j m n as := by
  induction as generalizing i j with
  | nil => exact absurd h List.not_mem_nil
  | cons b rest ih =>
    rw [render_cons]
    refine List.mem_append.mpr (Or.inr (List.mem_cons.mpr ?_))
    rcases List.mem_cons.mp h with hb | hr
    · exact Or.inl (by rw [hb])
    · exact Or.inr (@ih _ _ hr)

end Cores.PlanAlign
