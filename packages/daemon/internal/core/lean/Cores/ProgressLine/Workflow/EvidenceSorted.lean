import Cores.ProgressLine.Workflow.CoverSpec

namespace ProgressLine
open _root_.Workflow

/-!
# The evidence stays sorted, and a written row is the row read back (INFRA-6532, #10082)

`putAttestation` keeps the evidence through `put`, which finds a row's place by a binary search on the order of
input, attester and place (`keyCmp`), and `evidenceOf` reads the first row of a key. On a list sorted strictly by that
order each key stands once, so the binary search finds a kept row of the key, `put` replaces it, and the row written is
the row read back. On an unsorted list the binary search can miss the kept row and `put` adds a second one, which
`evidenceOf` may read first: a pass written by an attester's rerun would then stay hidden behind its old fail.

- `binarySearch_spec`: on a list whose rows below the target come first, the binary search answers the first place
  whose row is not below it, and whether the row there has the target's key.
- `putAttestation_sorted`: the contract is kept: `putAttestation` keeps a sorted evidence sorted.
- `evidenceOf_putAttestation_self`: on sorted evidence, a row `putAttestation` writes (one no kept row of its key is
  newer than) is the row `evidenceOf` reads for its key.
- `evidenceOf_putAttestation_other`: on sorted evidence, `putAttestation` changes the row of no other key.
- `sorted_nil`: the empty evidence, where every issue's evidence starts, is sorted.
-/

namespace Workflow

namespace EvidenceSorted

/-! ## The order -/

/-- The order `putAttestation` keeps the evidence in: by input, attester and place. -/
def keyCmp (x y : Attestation) : Ordering :=
  (compare x.task y.task).then <| (compare x.attester y.attester).then (compare x.position y.position)

/-- `x` and `y` are rows of one input, attester and place. -/
def SameKey (x y : Attestation) : Prop := x.task = y.task ∧ x.attester = y.attester ∧ x.position = y.position

/-- The evidence sorted strictly by `keyCmp`: each key stands once. -/
def Sorted (ev : List Attestation) : Prop := ev.Pairwise fun x y => keyCmp x y = .lt

theorem sorted_nil : Sorted [] := List.Pairwise.nil

theorem keyCmp_eq_iff (x y : Attestation) : keyCmp x y = .eq ↔ SameKey x y := by
  unfold keyCmp SameKey
  simp only [Ordering.then_eq_eq, Std.LawfulEqCmp.compare_eq_iff_eq]

theorem keyCmp_self (x : Attestation) : keyCmp x x = .eq := (keyCmp_eq_iff x x).mpr ⟨rfl, rfl, rfl⟩

theorem not_same_of_lt {x y : Attestation} (h : keyCmp x y = .lt) : ¬ SameKey x y := fun hs => by
  rw [(keyCmp_eq_iff x y).mpr hs] at h
  cases h

theorem then_lt_trans {α β : Type} [Ord α] [Ord β] [Std.TransOrd α] [Std.LawfulEqOrd α]
    (h₂ : ∀ {a b c : β}, compare a b = .lt → compare b c = .lt → compare a c = .lt) {a b c : α} {a' b' c' : β}
    (h : (compare a b).then (compare a' b') = .lt) (h' : (compare b c).then (compare b' c') = .lt) :
    (compare a c).then (compare a' c') = .lt := by
  rw [Ordering.then_eq_lt] at h h' ⊢
  rcases h with h | ⟨h, hh⟩ <;> rcases h' with h' | ⟨h', hh'⟩
  · exact Or.inl (Std.TransCmp.lt_trans h h')
  · rw [Std.LawfulEqCmp.compare_eq_iff_eq] at h'
    rw [← h']
    exact Or.inl h
  · rw [Std.LawfulEqCmp.compare_eq_iff_eq] at h
    rw [h]
    exact Or.inl h'
  · rw [Std.LawfulEqCmp.compare_eq_iff_eq] at h h'
    exact Or.inr ⟨Std.LawfulEqCmp.compare_eq_iff_eq.mpr (h.trans h'), h₂ hh hh'⟩

theorem keyCmp_trans {x y z : Attestation} (h : keyCmp x y = .lt) (h' : keyCmp y z = .lt) : keyCmp x z = .lt := by
  unfold keyCmp at h h' ⊢
  rw [Ordering.then_eq_lt] at h h' ⊢
  rcases h with h | ⟨h, hh⟩ <;> rcases h' with h' | ⟨h', hh'⟩
  · exact Or.inl (Std.TransCmp.lt_trans h h')
  · rw [Std.LawfulEqCmp.compare_eq_iff_eq] at h'
    rw [← h']
    exact Or.inl h
  · rw [Std.LawfulEqCmp.compare_eq_iff_eq] at h
    rw [h]
    exact Or.inl h'
  · rw [Std.LawfulEqCmp.compare_eq_iff_eq] at h h'
    exact Or.inr ⟨Std.LawfulEqCmp.compare_eq_iff_eq.mpr (h.trans h'),
      then_lt_trans (α := String) (β := Int64) (fun h1 h2 => Std.TransCmp.lt_trans h1 h2) hh hh'⟩

theorem swap_then' (a b : Ordering) : (a.then b).swap = a.swap.then b.swap := by cases a <;> cases b <;> rfl

theorem keyCmp_swap (x y : Attestation) : keyCmp y x = (keyCmp x y).swap := by
  unfold keyCmp
  rw [swap_then', swap_then', ← Std.OrientedCmp.eq_swap, ← Std.OrientedCmp.eq_swap, ← Std.OrientedCmp.eq_swap]

/-- A row neither below nor of the key of `y` is above it. -/
theorem keyCmp_lt_of_gt {x y : Attestation} (h1 : keyCmp x y ≠ .lt) (h2 : keyCmp x y ≠ .eq) : keyCmp y x = .lt := by
  rw [keyCmp_swap]
  cases h : keyCmp x y
  · exact absurd h h1
  · exact absurd h h2
  · rfl

/-! ## The binary search -/

/-- The body of `binarySearchFunc`'s loop. -/
def bsStep {α β : Type} [Inhabited α] (x : List α) (target : β) (cmp : α → β → Ordering) (_ : α) (s : Nat × Nat) :
    Id (ForInStep (Nat × Nat)) :=
  if (!decide (s.1 < s.2)) = true then pure (ForInStep.done (s.1, s.2))
  else if (cmp (x.getD ((s.1 + s.2) / 2) default) target == Ordering.lt) = true then
    pure (ForInStep.yield ((s.1 + s.2) / 2 + 1, s.2))
  else pure (ForInStep.yield (s.1, (s.1 + s.2) / 2))

theorem binarySearch_eq {α β : Type} [Inhabited α] (x : List α) (target : β) (cmp : α → β → Ordering) :
    binarySearchFunc x target cmp =
      ((forIn x ((0 : Nat), x.length) (bsStep x target cmp)).run.1,
        decide ((forIn x ((0 : Nat), x.length) (bsStep x target cmp)).run.1 < x.length) &&
          cmp (x.getD (forIn x ((0 : Nat), x.length) (bsStep x target cmp)).run.1 default) target == .eq) := rfl

/-- **The binary search.** On a list whose rows below the target come first (`hm`), `binarySearchFunc` answers the
first place whose row is not below the target, and whether that row has the target's key. -/
theorem binarySearch_spec {α β : Type} [Inhabited α] (x : List α) (target : β) (cmp : α → β → Ordering)
    (hm : ∀ k k', k ≤ k' → k' < x.length → cmp (x.getD k' default) target = .lt →
      cmp (x.getD k default) target = .lt) :
    (binarySearchFunc x target cmp).1 ≤ x.length ∧
    (∀ k < (binarySearchFunc x target cmp).1, cmp (x.getD k default) target = .lt) ∧
    (∀ k, (binarySearchFunc x target cmp).1 ≤ k → k < x.length → cmp (x.getD k default) target ≠ .lt) ∧
    (binarySearchFunc x target cmp).2 =
      (decide ((binarySearchFunc x target cmp).1 < x.length) &&
        cmp (x.getD (binarySearchFunc x target cmp).1 default) target == .eq) := by
  rw [binarySearch_eq]
  dsimp only
  have key : ∀ r : Nat × Nat, r = (forIn x ((0 : Nat), x.length) (bsStep x target cmp)).run →
      r.1 ≤ x.length ∧ (∀ k < r.1, cmp (x.getD k default) target = .lt) ∧
        (∀ k, r.1 ≤ k → k < x.length → cmp (x.getD k default) target ≠ .lt) := by
      intro r hr
      let Inv : Nat × Nat → Prop := fun b => b.1 ≤ b.2 ∧ b.2 ≤ x.length ∧
        (∀ k < b.1, cmp (x.getD k default) target = .lt) ∧
        (∀ k, b.2 ≤ k → k < x.length → cmp (x.getD k default) target ≠ .lt)
      have hloop := forIn_pos_early x ((0 : Nat), x.length) (bsStep x target cmp)
        (fun n b => Inv b ∧ b.2 - b.1 + n ≤ x.length) (fun b => Inv b ∧ b.1 = b.2)
        ⟨⟨Nat.zero_le _, Nat.le_refl _, fun k hk => absurd hk (Nat.not_lt_zero _),
          fun k hk hkl => absurd hkl (by omega)⟩, by omega⟩ (by
          intro n _ b hb
          obtain ⟨⟨h1, h2, h3, h4⟩, h5⟩ := hb
          obtain ⟨i, j⟩ := b
          dsimp only at h1 h2 h3 h4 h5
          by_cases hij : i < j
          · left
            by_cases hc : cmp (x.getD ((i + j) / 2) default) target = .lt
            · have hc' : (cmp (x.getD ((i + j) / 2) default) target == Ordering.lt) = true := by rw [hc]; rfl
              refine ⟨((i + j) / 2 + 1, j), ?_, ⟨⟨by omega, h2, fun k hk => ?_, h4⟩, by dsimp only; omega⟩⟩
              · unfold bsStep
                dsimp only
                simp only [decide_eq_true hij, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hc']
              · by_cases hki : k < i
                · exact h3 k hki
                · exact hm k ((i + j) / 2) (by omega) (by omega) hc
            · have hc' : (cmp (x.getD ((i + j) / 2) default) target == Ordering.lt) = false := by
                revert hc
                cases cmp (x.getD ((i + j) / 2) default) target <;> decide
              refine ⟨(i, (i + j) / 2), ?_, ⟨⟨by dsimp only; omega, by dsimp only; omega, h3,
                fun k hk hkl => ?_⟩, by dsimp only; omega⟩⟩
              · unfold bsStep
                dsimp only
                simp only [decide_eq_true hij, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hc']
              · by_cases hkj : j ≤ k
                · exact h4 k hkj hkl
                · intro hlt
                  exact hc (hm ((i + j) / 2) k hk hkl hlt)
          · right
            refine ⟨(i, j), ?_, ⟨⟨h1, h2, h3, h4⟩, by dsimp only; omega⟩⟩
            unfold bsStep
            dsimp only
            simp only [decide_eq_false hij, Bool.not_false, ↓reduceIte])
      rw [← hr] at hloop
      rcases hloop with ⟨⟨h1, h2, h3, h4⟩, h5⟩ | ⟨⟨h1, h2, h3, h4⟩, h5⟩
      · exact ⟨by omega, h3, fun k hk hkl => h4 k (by omega) hkl⟩
      · exact ⟨by omega, h3, fun k hk hkl => h4 k (by omega) hkl⟩
  obtain ⟨k1, k2, k3⟩ := key _ rfl
  exact ⟨k1, k2, k3, rfl⟩

/-! ## Reading a key -/

/-- `y` matches the key `evidenceOf` reads. -/
def Matches (y : Attestation) (task attester : String) (position : Int64) : Prop :=
  y.task = task ∧ y.attester = attester ∧ y.position = position

theorem match_false {y : Attestation} {task attester : String} {position : Int64}
    (h : ¬ Matches y task attester position) :
    (y.task == task && y.attester == attester && y.position == position) = false := by
  cases hb : (y.task == task && y.attester == attester && y.position == position)
  · rfl
  · simp only [Bool.and_eq_true, beq_iff_eq] at hb
    exact absurd ⟨hb.1.1, hb.1.2, hb.2⟩ h

theorem match_true {y : Attestation} {task attester : String} {position : Int64}
    (h : Matches y task attester position) :
    (y.task == task && y.attester == attester && y.position == position) = true := by
  obtain ⟨h1, h2, h3⟩ := h
  simp [h1, h2, h3]

/-- `evidenceOf` reads the first row of the key. -/
theorem evidenceOf_split (pre post : List Attestation) (a : Attestation) {task attester : String} {position : Int64}
    (hpre : ∀ y ∈ pre, ¬ Matches y task attester position) (ha : Matches a task attester position) :
    evidenceOf (pre ++ a :: post) task attester position = (a, true) := by
  unfold evidenceOf
  simp only [Id.run]
  induction pre with
  | nil =>
    simp only [List.nil_append, List.forIn_cons, match_true ha, ↓reduceIte]
    rfl
  | cons y pre ih =>
    simp only [List.cons_append, List.forIn_cons,
      match_false (hpre y List.mem_cons_self), Bool.false_eq_true, ↓reduceIte]
    exact ih (fun z hz => hpre z (List.mem_cons_of_mem _ hz))

/-- `evidenceOf` of a key no row has. -/
theorem evidenceOf_none (l : List Attestation) {task attester : String} {position : Int64}
    (h : ∀ y ∈ l, ¬ Matches y task attester position) :
    evidenceOf l task attester position = (default, false) := by
  unfold evidenceOf
  simp only [Id.run]
  induction l with
  | nil => rfl
  | cons y l ih =>
    simp only [List.forIn_cons, match_false (h y List.mem_cons_self), Bool.false_eq_true, ↓reduceIte]
    exact ih (fun z hz => h z (List.mem_cons_of_mem _ hz))

theorem matches_same {x y : Attestation} {task attester : String} {position : Int64}
    (hx : Matches x task attester position) (hy : Matches y task attester position) : SameKey x y :=
  ⟨hx.1.trans hy.1.symm, hx.2.1.trans hy.2.1.symm, hx.2.2.trans hy.2.2.symm⟩

/-- On sorted evidence, `evidenceOf` reads the one row of the key. -/
theorem evidenceOf_sorted {l : List Attestation} (hs : Sorted l) {y : Attestation} (hy : y ∈ l)
    {task attester : String} {position : Int64} (hm : Matches y task attester position) :
    evidenceOf l task attester position = (y, true) := by
  obtain ⟨pre, post, rfl⟩ := List.append_of_mem hy
  refine evidenceOf_split pre post y (fun z hz hz' => ?_) hm
  have hp := (List.pairwise_append.mp hs).2.2 z hz y List.mem_cons_self
  exact not_same_of_lt hp (matches_same hz' hm)

/-- On sorted evidence, `evidenceOf` of a key depends on the rows of that key alone. -/
theorem evidenceOf_congr {l l' : List Attestation} (hs : Sorted l) (hs' : Sorted l') {task attester : String}
    {position : Int64}
    (h : ∀ y, Matches y task attester position → (y ∈ l ↔ y ∈ l')) :
    evidenceOf l task attester position = evidenceOf l' task attester position := by
  by_cases hex : ∃ y ∈ l, Matches y task attester position
  · obtain ⟨y, hy, hm⟩ := hex
    rw [evidenceOf_sorted hs hy hm, evidenceOf_sorted hs' ((h y hm).mp hy) hm]
  · have hex' : ¬ ∃ y ∈ l', Matches y task attester position := fun ⟨y, hy, hm⟩ => hex ⟨y, (h y hm).mpr hy, hm⟩
    rw [evidenceOf_none l (fun y hy hm => hex ⟨y, hy, hm⟩), evidenceOf_none l' (fun y hy hm => hex' ⟨y, hy, hm⟩)]

/-! ## `put` on a list sorted by a lawful order -/

/-- What `put`'s lemmas read of an order: below is transitive, the order swaps, an equal element compares as its
equal, and each element is its own equal. -/
structure CmpLaws {α : Type} (cmp : α → α → Ordering) : Prop where
  trans : ∀ {x y z : α}, cmp x y = .lt → cmp y z = .lt → cmp x z = .lt
  swap : ∀ x y : α, cmp y x = (cmp x y).swap
  cong : ∀ {x y : α}, cmp x y = .eq → ∀ z, cmp z x = cmp z y ∧ cmp x z = cmp y z
  refl : ∀ x : α, cmp x x = .eq

theorem keyLaws : CmpLaws keyCmp where
  trans := keyCmp_trans
  swap := keyCmp_swap
  cong := fun {x y} h z => by
    obtain ⟨h1, h2, h3⟩ := (keyCmp_eq_iff x y).mp h
    unfold keyCmp
    rw [h1, h2, h3]
    exact ⟨rfl, rfl⟩
  refl := keyCmp_self

section Generic

variable {α : Type} [Inhabited α] {cmp : α → α → Ordering}

theorem getD_eq_getElem' {l : List α} {k : Nat} (h : k < l.length) : l.getD k default = l[k] := by
  simp [List.getD_eq_getElem?_getD, h]

theorem lt_of_ne {L : CmpLaws cmp} {x y : α} (h1 : cmp x y ≠ .lt) (h2 : cmp x y ≠ .eq) : cmp y x = .lt := by
  rw [L.swap]
  cases h : cmp x y
  · exact absurd h h1
  · exact absurd h h2
  · rfl

/-- Elements below `a` come first in a sorted list. -/
theorem sorted_mono' (L : CmpLaws cmp) {l : List α} (hs : l.Pairwise fun x y => cmp x y = .lt) (a : α) :
    ∀ k k', k ≤ k' → k' < l.length → cmp (l.getD k' default) a = .lt → cmp (l.getD k default) a = .lt := by
  intro k k' hk hk' h
  rcases Nat.lt_or_eq_of_le hk with hlt | rfl
  · have hp : cmp (l.getD k default) (l.getD k' default) = .lt := by
      rw [getD_eq_getElem' (by omega), getD_eq_getElem' hk']
      exact List.pairwise_iff_getElem.mp hs k k' (by omega) hk' hlt
    exact L.trans hp h
  · exact h

theorem put_eq' (l : List α) (a : α) (cmp : α → α → Ordering) :
    put l a cmp = if (binarySearchFunc l a cmp).2 then l.set (binarySearchFunc l a cmp).1 a
      else l.take (binarySearchFunc l a cmp).1 ++ a :: l.drop (binarySearchFunc l a cmp).1 := rfl

theorem take_lt' {l : List α} {a : α} {i : Nat} (hlo : ∀ k < i, cmp (l.getD k default) a = .lt) :
    ∀ y ∈ l.take i, cmp y a = .lt := by
  intro y hy
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hy
  have hk' : k < i := by simp at hk; omega
  have hkl : k < l.length := by simp at hk; omega
  have := hlo k hk'
  rw [getD_eq_getElem' hkl] at this
  simpa using this

/-- `put` keeps a sorted list sorted, holds the element put, and keeps every element of another key. -/
theorem put_spec' (L : CmpLaws cmp) {l : List α} (hs : l.Pairwise fun x y => cmp x y = .lt) (a : α) :
    (put l a cmp).Pairwise (fun x y => cmp x y = .lt) ∧ a ∈ put l a cmp ∧
      ∀ y, cmp y a ≠ .eq → (y ∈ put l a cmp ↔ y ∈ l) := by
  obtain ⟨hle, hlo, hhi, hfound⟩ := binarySearch_spec l a cmp (sorted_mono' L hs a)
  rw [put_eq']
  generalize hsr : binarySearchFunc l a cmp = r at hle hlo hhi hfound ⊢
  obtain ⟨i, found⟩ := r
  dsimp only at hle hlo hhi hfound ⊢
  have hsplit : l = l.take i ++ l.drop i := (List.take_append_drop i l).symm
  cases found
  · -- not found: `a` goes in at `i`
    simp only [Bool.false_eq_true, ↓reduceIte]
    have hnot : i < l.length → cmp (l.getD i default) a ≠ .eq := fun hi he => by
      have := hfound.symm
      simp only [decide_eq_true hi, he, beq_self_eq_true, Bool.and_self, Bool.true_eq_false] at this
    refine ⟨?_, by simp, fun y hy => ?_⟩
    · rw [List.pairwise_append, List.pairwise_cons]
      refine ⟨List.Pairwise.sublist (List.take_sublist i l) hs, ⟨fun z hz => ?_,
        List.Pairwise.sublist (List.drop_sublist i l) hs⟩,
        fun x hx z hz => ?_⟩
      · obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hz
        have hk' : i + k < l.length := by simp at hk; omega
        have hgt : cmp a (l.getD i default) = .lt :=
          lt_of_ne (L := L) (hhi i (Nat.le_refl _) (by omega)) (hnot (by omega))
        rcases Nat.eq_zero_or_pos k with rfl | hpos
        · rw [getD_eq_getElem' (show i < l.length by omega)] at hgt
          simp only [List.getElem_drop, Nat.add_zero]
          exact hgt
        · have hp : cmp (l.getD i default) (l.getD (i + k) default) = .lt := by
            rw [getD_eq_getElem' (by omega), getD_eq_getElem' hk']
            exact List.pairwise_iff_getElem.mp hs i (i + k) (by omega) hk' (by omega)
          have := L.trans hgt hp
          rw [getD_eq_getElem' hk'] at this
          simpa using this
      · rcases List.mem_cons.mp hz with rfl | hz
        · exact take_lt' hlo x hx
        · have hsp := hs
          rw [hsplit] at hsp
          exact (List.pairwise_append.mp hsp).2.2 x hx z hz
    · simp only [List.mem_append, List.mem_cons]
      constructor
      · rintro (h | h | h)
        · exact List.mem_of_mem_take h
        · subst h; exact absurd (L.refl y) hy
        · exact List.mem_of_mem_drop h
      · intro h
        rw [hsplit, List.mem_append] at h
        rcases h with h | h
        · exact Or.inl h
        · exact Or.inr (Or.inr h)
  · -- found: `a` replaces the element of its key at `i`
    simp only [↓reduceIte]
    have hi : i < l.length := by
      have := hfound.symm
      simp only [Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at this
      exact this.1
    have he : cmp (l.getD i default) a = .eq := by
      have := hfound.symm
      simp only [Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at this
      exact this.2
    have hkey := L.cong he
    have hset : l.set i a = l.take i ++ a :: l.drop (i + 1) := by
      rw [List.set_eq_take_append_cons_drop, if_pos hi]
    have hl : l = l.take i ++ l.getD i default :: l.drop (i + 1) := by
      rw [getD_eq_getElem' hi, List.getElem_cons_drop, List.take_append_drop]
    refine ⟨?_, by rw [hset]; simp, fun y hy => ?_⟩
    · rw [hset]
      have hsp := hs
      rw [hl] at hsp
      rw [List.pairwise_append, List.pairwise_cons] at hsp ⊢
      obtain ⟨h1, ⟨h2, h3⟩, h4⟩ := hsp
      refine ⟨h1, ⟨fun z hz => (hkey z).2 ▸ h2 z hz, h3⟩, fun x hx z hz => ?_⟩
      rcases List.mem_cons.mp hz with rfl | hz
      · exact (hkey x).1 ▸ h4 x hx _ List.mem_cons_self
      · exact h4 x hx z (List.mem_cons_of_mem _ hz)
    · rw [hset]
      simp only [List.mem_append, List.mem_cons]
      constructor
      · rintro (h | h | h)
        · exact List.mem_of_mem_take h
        · subst h; exact absurd (L.refl y) hy
        · exact List.mem_of_mem_drop h
      · intro h
        rw [hl, List.mem_append, List.mem_cons] at h
        rcases h with h | h | h
        · exact Or.inl h
        · subst h
          exact absurd he hy
        · exact Or.inr (Or.inr h)

end Generic

/-- `put` keeps sorted evidence sorted, and keeps every row of another key. -/
theorem put_spec {l : List Attestation} (hs : Sorted l) (a : Attestation) :
    Sorted (put l a keyCmp) ∧ a ∈ put l a keyCmp ∧
      ∀ y, ¬ SameKey y a → (y ∈ put l a keyCmp ↔ y ∈ l) := by
  obtain ⟨h1, h2, h3⟩ := put_spec' keyLaws hs a
  exact ⟨h1, h2, fun y hy => h3 y fun he => hy ((keyCmp_eq_iff y a).mp he)⟩

/-! ## `putAttestation` -/

theorem putAttestation_eq (ev : List Attestation) (a : Attestation) :
    putAttestation ev a =
      if (evidenceOf ev a.task a.attester a.position).2 &&
          (compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
            (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt then ev
      else put ev a keyCmp := rfl

/-- **The contract is kept**: `putAttestation` keeps a sorted evidence sorted. -/
theorem putAttestation_sorted {ev : List Attestation} (hs : Sorted ev) (a : Attestation) :
    Sorted (putAttestation ev a) := by
  rw [putAttestation_eq]
  split
  · exact hs
  · exact (put_spec hs a).1

/-- **A written row is the row read back.** On sorted evidence, where no kept row of `a`'s key is newer than `a`, the
row `evidenceOf` reads for `a`'s key after `putAttestation` is `a`. -/
theorem evidenceOf_putAttestation_self {ev : List Attestation} (hs : Sorted ev) (a : Attestation)
    (hn : ¬ ((evidenceOf ev a.task a.attester a.position).2 = true ∧
      (compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
        (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) = .lt)) :
    evidenceOf (putAttestation ev a) a.task a.attester a.position = (a, true) := by
  rw [putAttestation_eq]
  have hc : ((evidenceOf ev a.task a.attester a.position).2 &&
      (compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
        (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt) = false := by
    cases h : ((evidenceOf ev a.task a.attester a.position).2 &&
      (compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
        (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt)
    · rfl
    · simp only [Bool.and_eq_true, beq_iff_eq] at h
      exact absurd h hn
  rw [hc]
  simp only [Bool.false_eq_true, ↓reduceIte]
  obtain ⟨hs', ha, -⟩ := put_spec hs a
  exact evidenceOf_sorted hs' ha ⟨rfl, rfl, rfl⟩

/-- On sorted evidence, `putAttestation` changes the row of no other key. -/
theorem evidenceOf_putAttestation_other {ev : List Attestation} (hs : Sorted ev) (a : Attestation)
    {task attester : String} {position : Int64} (hk : ¬ Matches a task attester position) :
    evidenceOf (putAttestation ev a) task attester position = evidenceOf ev task attester position := by
  rw [putAttestation_eq]
  split
  · rfl
  · obtain ⟨hs', -, hmem⟩ := put_spec hs a
    refine evidenceOf_congr hs' hs fun y hy => hmem y fun hsame => hk ?_
    exact ⟨hsame.1 ▸ hy.1, hsame.2.1 ▸ hy.2.1, hsame.2.2 ▸ hy.2.2⟩

/-- info: 'ProgressLine.Workflow.EvidenceSorted.binarySearch_spec' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms binarySearch_spec
/-- info: 'ProgressLine.Workflow.EvidenceSorted.putAttestation_sorted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms putAttestation_sorted
/--
info: 'ProgressLine.Workflow.EvidenceSorted.evidenceOf_putAttestation_self' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms evidenceOf_putAttestation_self
/--
info: 'ProgressLine.Workflow.EvidenceSorted.evidenceOf_putAttestation_other' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms evidenceOf_putAttestation_other

end EvidenceSorted

end Workflow

end ProgressLine
