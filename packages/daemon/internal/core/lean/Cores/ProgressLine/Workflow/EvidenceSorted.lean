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

theorem sorted_nil : Sorted [] := by sorry

theorem keyCmp_eq_iff (x y : Attestation) : keyCmp x y = .eq ↔ SameKey x y := by sorry

theorem keyCmp_self (x : Attestation) : keyCmp x x = .eq := by sorry

theorem not_same_of_lt {x y : Attestation} (h : keyCmp x y = .lt) : ¬ SameKey x y := by sorry

theorem then_lt_trans {α β : Type} [Ord α] [Ord β] [Std.TransOrd α] [Std.LawfulEqOrd α]
    (h₂ : ∀ {a b c : β}, compare a b = .lt → compare b c = .lt → compare a c = .lt) {a b c : α} {a' b' c' : β}
    (h : (compare a b).then (compare a' b') = .lt) (h' : (compare b c).then (compare b' c') = .lt) :
    (compare a c).then (compare a' c') = .lt := by sorry

theorem keyCmp_trans {x y z : Attestation} (h : keyCmp x y = .lt) (h' : keyCmp y z = .lt) : keyCmp x z = .lt := by sorry

theorem swap_then' (a b : Ordering) : (a.then b).swap = a.swap.then b.swap := by sorry

theorem keyCmp_swap (x y : Attestation) : keyCmp y x = (keyCmp x y).swap := by sorry

/-- A row neither below nor of the key of `y` is above it. -/
theorem keyCmp_lt_of_gt {x y : Attestation} (h1 : keyCmp x y ≠ .lt) (h2 : keyCmp x y ≠ .eq) : keyCmp y x = .lt := by sorry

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
          cmp (x.getD (forIn x ((0 : Nat), x.length) (bsStep x target cmp)).run.1 default) target == .eq) := by sorry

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
        cmp (x.getD (binarySearchFunc x target cmp).1 default) target == .eq) := by sorry

/-! ## Reading a key -/

/-- `y` matches the key `evidenceOf` reads. -/
def Matches (y : Attestation) (task attester : String) (position : Int64) : Prop :=
  y.task = task ∧ y.attester = attester ∧ y.position = position

theorem match_false {y : Attestation} {task attester : String} {position : Int64}
    (h : ¬ Matches y task attester position) :
    (y.task == task && y.attester == attester && y.position == position) = false := by sorry

theorem match_true {y : Attestation} {task attester : String} {position : Int64}
    (h : Matches y task attester position) :
    (y.task == task && y.attester == attester && y.position == position) = true := by sorry

/-- `evidenceOf` reads the first row of the key. -/
theorem evidenceOf_split (pre post : List Attestation) (a : Attestation) {task attester : String} {position : Int64}
    (hpre : ∀ y ∈ pre, ¬ Matches y task attester position) (ha : Matches a task attester position) :
    evidenceOf (pre ++ a :: post) task attester position = (a, true) := by sorry

/-- `evidenceOf` of a key no row has. -/
theorem evidenceOf_none (l : List Attestation) {task attester : String} {position : Int64}
    (h : ∀ y ∈ l, ¬ Matches y task attester position) :
    evidenceOf l task attester position = (default, false) := by sorry

theorem matches_same {x y : Attestation} {task attester : String} {position : Int64}
    (hx : Matches x task attester position) (hy : Matches y task attester position) : SameKey x y := by sorry

/-- On sorted evidence, `evidenceOf` reads the one row of the key. -/
theorem evidenceOf_sorted {l : List Attestation} (hs : Sorted l) {y : Attestation} (hy : y ∈ l)
    {task attester : String} {position : Int64} (hm : Matches y task attester position) :
    evidenceOf l task attester position = (y, true) := by sorry

/-- On sorted evidence, `evidenceOf` of a key depends on the rows of that key alone. -/
theorem evidenceOf_congr {l l' : List Attestation} (hs : Sorted l) (hs' : Sorted l') {task attester : String}
    {position : Int64}
    (h : ∀ y, Matches y task attester position → (y ∈ l ↔ y ∈ l')) :
    evidenceOf l task attester position = evidenceOf l' task attester position := by sorry

/-! ## `put` on a list sorted by a lawful order -/

/-- What `put`'s lemmas read of an order: below is transitive, the order swaps, an equal element compares as its
equal, and each element is its own equal. -/
structure CmpLaws {α : Type} (cmp : α → α → Ordering) : Prop where
  trans : ∀ {x y z : α}, cmp x y = .lt → cmp y z = .lt → cmp x z = .lt
  swap : ∀ x y : α, cmp y x = (cmp x y).swap
  cong : ∀ {x y : α}, cmp x y = .eq → ∀ z, cmp z x = cmp z y ∧ cmp x z = cmp y z
  refl : ∀ x : α, cmp x x = .eq

theorem keyLaws : CmpLaws keyCmp := by sorry

section Generic

variable {α : Type} [Inhabited α] {cmp : α → α → Ordering}

theorem getD_eq_getElem' {l : List α} {k : Nat} (h : k < l.length) : l.getD k default = l[k] := by sorry

theorem lt_of_ne {L : CmpLaws cmp} {x y : α} (h1 : cmp x y ≠ .lt) (h2 : cmp x y ≠ .eq) : cmp y x = .lt := by sorry

/-- Elements below `a` come first in a sorted list. -/
theorem sorted_mono' (L : CmpLaws cmp) {l : List α} (hs : l.Pairwise fun x y => cmp x y = .lt) (a : α) :
    ∀ k k', k ≤ k' → k' < l.length → cmp (l.getD k' default) a = .lt → cmp (l.getD k default) a = .lt := by sorry

theorem put_eq' (l : List α) (a : α) (cmp : α → α → Ordering) :
    put l a cmp = if (binarySearchFunc l a cmp).2 then l.set (binarySearchFunc l a cmp).1 a
      else l.take (binarySearchFunc l a cmp).1 ++ a :: l.drop (binarySearchFunc l a cmp).1 := by sorry

theorem take_lt' {l : List α} {a : α} {i : Nat} (hlo : ∀ k < i, cmp (l.getD k default) a = .lt) :
    ∀ y ∈ l.take i, cmp y a = .lt := by sorry

/-- `put` keeps a sorted list sorted, holds the element put, and keeps every element of another key. -/
theorem put_spec' (L : CmpLaws cmp) {l : List α} (hs : l.Pairwise fun x y => cmp x y = .lt) (a : α) :
    (put l a cmp).Pairwise (fun x y => cmp x y = .lt) ∧ a ∈ put l a cmp ∧
      ∀ y, cmp y a ≠ .eq → (y ∈ put l a cmp ↔ y ∈ l) := by sorry

end Generic

/-- `put` keeps sorted evidence sorted, and keeps every row of another key. -/
theorem put_spec {l : List Attestation} (hs : Sorted l) (a : Attestation) :
    Sorted (put l a keyCmp) ∧ a ∈ put l a keyCmp ∧
      ∀ y, ¬ SameKey y a → (y ∈ put l a keyCmp ↔ y ∈ l) := by sorry

/-! ## `putAttestation` -/

theorem putAttestation_eq (ev : List Attestation) (a : Attestation) :
    putAttestation ev a =
      if (evidenceOf ev a.task a.attester a.position).2 &&
          (compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
            (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt then ev
      else put ev a keyCmp := by sorry

/-- **The contract is kept**: `putAttestation` keeps a sorted evidence sorted. -/
theorem putAttestation_sorted {ev : List Attestation} (hs : Sorted ev) (a : Attestation) :
    Sorted (putAttestation ev a) := by sorry

/-- **A written row is the row read back.** On sorted evidence, where no kept row of `a`'s key is newer than `a`, the
row `evidenceOf` reads for `a`'s key after `putAttestation` is `a`. -/
theorem evidenceOf_putAttestation_self {ev : List Attestation} (hs : Sorted ev) (a : Attestation)
    (hn : ¬ ((evidenceOf ev a.task a.attester a.position).2 = true ∧
      (compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
        (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) = .lt)) :
    evidenceOf (putAttestation ev a) a.task a.attester a.position = (a, true) := by sorry

/-- On sorted evidence, `putAttestation` changes the row of no other key. -/
theorem evidenceOf_putAttestation_other {ev : List Attestation} (hs : Sorted ev) (a : Attestation)
    {task attester : String} {position : Int64} (hk : ¬ Matches a task attester position) :
    evidenceOf (putAttestation ev a) task attester position = evidenceOf ev task attester position := by sorry

end EvidenceSorted

end Workflow

end ProgressLine
