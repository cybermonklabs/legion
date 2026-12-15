import Cores.Delivery.Spec

/-!
# `Delivery.Lists`: lemmas about the list functions of the copy

`insertBy`, `modifyFirst`, `removeFirst`, `modifyIdx` and `firstIdx` keep the order the Go keeps;
these lemmas say what each keeps of the other elements, for the proofs of `Cores.Delivery`.
-/

namespace Delivery

/-- Removing the first match never introduces an element. -/
theorem mem_removeFirst_subset {α : Type} (p : α → Bool) :
    ∀ (xs : List α) (x : α), x ∈ removeFirst p xs → x ∈ xs
  | [], _, h => by simp [removeFirst] at h
  | y :: ys, x, h => by
    simp only [removeFirst] at h
    split at h
    · exact List.mem_cons_of_mem _ h
    · simp only [List.mem_cons] at h ⊢
      rcases h with h | h
      · exact Or.inl h
      · exact Or.inr (mem_removeFirst_subset p ys x h)

/-- An original element either remains, or matches the predicate. -/
theorem mem_removeFirst_or_match {α : Type} (p : α → Bool) :
    ∀ (xs : List α) (x : α), x ∈ xs → x ∈ removeFirst p xs ∨ p x = true
  | [], _, h => by simp at h
  | y :: ys, x, h => by
    simp only [List.mem_cons] at h
    simp only [removeFirst]
    split
    · rename_i hy
      rcases h with h | h
      · subst x
        exact Or.inr hy
      · exact Or.inl h
    · rcases h with h | h
      · exact Or.inl (by subst x; exact List.mem_cons_self ..)
      · rcases mem_removeFirst_or_match p ys x h with h | h
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr h

theorem mem_removeFirst_or_find {α : Type} (p : α → Bool) :
    ∀ (xs : List α) (x : α), x ∈ xs → x ∈ removeFirst p xs ∨ xs.find? p = some x
  | [], _, h => by simp at h
  | y :: ys, x, h => by
    simp only [List.mem_cons] at h
    cases hy : p y with
    | true =>
      simp only [removeFirst, List.find?_cons, hy, ↓reduceIte]
      rcases h with rfl | h
      · exact Or.inr rfl
      · exact Or.inl h
    | false =>
      simp only [removeFirst, List.find?_cons, hy, Bool.false_eq_true, ↓reduceIte]
      rcases h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · rcases mem_removeFirst_or_find p ys x h with h | h
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr h

theorem find?_modifyFirst {α κ : Type} (p q : α → Bool) (f : α → α) (key : α → κ)
    (hq : ∀ x, q (f x) = q x) (hk : ∀ x, key (f x) = key x) :
    ∀ xs : List α, ((modifyFirst p f xs).find? q).map key = (xs.find? q).map key
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · simp only [List.find?_cons, hq]
      split <;> simp [hk]
    · simp only [List.find?_cons]
      split
      · rfl
      · exact find?_modifyFirst p q f key hq hk ys

theorem filter_insertBy {α : Type} (lt : α → α → Bool) (x : α) (p : α → Bool) (hx : p x = false) :
    ∀ xs : List α, (insertBy lt x xs).filter p = xs.filter p
  | [] => by simp [insertBy, hx]
  | y :: ys => by
    unfold insertBy
    split
    · simp only [List.filter_cons]
      rw [filter_insertBy lt x p hx ys]
    · simp [List.filter_cons, hx]

theorem mem_insertBy {α : Type} (lt : α → α → Bool) (x : α) :
    ∀ xs : List α, x ∈ insertBy lt x xs
  | [] => by simp [insertBy]
  | y :: ys => by
    unfold insertBy
    split
    · exact List.mem_cons_of_mem _ (mem_insertBy lt x ys)
    · simp

theorem mem_insertBy_of_mem {α : Type} (lt : α → α → Bool) (x : α) {z : α} :
    ∀ xs : List α, z ∈ xs → z ∈ insertBy lt x xs
  | [], h => by simp at h
  | y :: ys, h => by
    unfold insertBy
    split
    · simp only [List.mem_cons] at h ⊢
      rcases h with h | h
      · exact Or.inl h
      · exact Or.inr (mem_insertBy_of_mem lt x ys h)
    · simp only [List.mem_cons] at h ⊢
      exact Or.inr h

theorem mem_insertBy_cases {α : Type} (lt : α → α → Bool) (x : α) {z : α} :
    ∀ xs : List α, z ∈ insertBy lt x xs → z = x ∨ z ∈ xs
  | [], h => by simpa [insertBy] using h
  | y :: ys, h => by
    unfold insertBy at h
    split at h
    · simp only [List.mem_cons] at h ⊢
      rcases h with h | h
      · exact Or.inr (Or.inl h)
      · rcases mem_insertBy_cases lt x ys h with h | h
        · exact Or.inl h
        · exact Or.inr (Or.inr h)
    · simpa using h

theorem filter_modifyIdx {α : Type} (p : α → Bool) (f : α → α) :
    ∀ (i : Nat) (xs : List α), (∀ y, xs[i]? = some y → p y = false ∧ p (f y) = false) →
      (modifyIdx i f xs).filter p = xs.filter p
  | _, [], _ => by simp [modifyIdx]
  | 0, y :: ys, h => by
    obtain ⟨h1, h2⟩ := h y rfl
    simp [modifyIdx, h1, h2]
  | n + 1, y :: ys, h => by
    simp only [modifyIdx, List.filter_cons]
    rw [filter_modifyIdx p f n ys (fun z hz => h z (by simpa using hz))]

theorem mem_modifyIdx {α : Type} (f : α → α) :
    ∀ (i : Nat) (xs : List α) (y : α), xs[i]? = some y → f y ∈ modifyIdx i f xs
  | _, [], _, h => by simp at h
  | 0, z :: zs, y, h => by
    simp only [List.getElem?_cons_zero, Option.some.injEq] at h
    subst h
    simp [modifyIdx]
  | n + 1, z :: zs, y, h => by
    simp only [modifyIdx]
    exact List.mem_cons_of_mem _ (mem_modifyIdx f n zs y (by simpa using h))

theorem firstIdx_some {α : Type} (p : α → Bool) :
    ∀ (xs : List α) (k i : Nat) (y : α), firstIdx p xs k = some (i, y) →
      k ≤ i ∧ xs[i - k]? = some y ∧ p y = true
  | [], _, _, _, h => by simp [firstIdx] at h
  | z :: zs, k, i, y, h => by
    unfold firstIdx at h
    split at h
    · rename_i hz
      simp only [Option.some.injEq, Prod.mk.injEq] at h
      obtain ⟨rfl, rfl⟩ := h
      simp [hz]
    · obtain ⟨hki, hget, hp⟩ := firstIdx_some p zs (k + 1) i y h
      refine ⟨by omega, ?_, hp⟩
      have : i - k = (i - (k + 1)) + 1 := by omega
      rw [this]
      simpa using hget

theorem firstIdx_none {α : Type} (p : α → Bool) :
    ∀ (xs : List α) (k : Nat), firstIdx p xs k = none → ∀ y ∈ xs, p y = false
  | [], _, _ => by simp
  | z :: zs, k, h => by
    unfold firstIdx at h
    split at h
    · simp at h
    · rename_i hz
      intro y hy
      simp only [List.mem_cons] at hy
      rcases hy with rfl | hy
      · simpa using hz
      · exact firstIdx_none p zs (k + 1) h y hy

end Delivery
