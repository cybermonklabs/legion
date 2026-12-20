import Cores.ProgressLine.Workflow.Rows.Return

namespace ProgressLine
open _root_.Workflow

/-!
# A task's last implementing place, read as the rule

`lastImplementation` (`Attest.lean`) scans a task's line from its end. `lastImplementation_spec` says
what it answers for a line shorter than `2 ^ 62` steps: the place of a step of the type implementation
where the line holds one, and 0 where it holds none.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- `lastImplementation`'s loop over the reversed line, from place `p` down. -/
def lastAux : List LineStep → Int64 → Int64
  | [], _ => 0
  | s :: rest, p => if s.implements then p else lastAux rest (p - 1)

theorem lastImplementation_eq (t : Task) : lastImplementation t = lastAux t.line.reverse (Int64.ofNat t.line.length) := by
  unfold lastImplementation
  simp only [Id.run_bind]
  generalize t.line.reverse = l
  generalize Int64.ofNat t.line.length = p
  induction l generalizing p with
  | nil => rfl
  | cons s rest ih =>
    rw [List.forIn_cons]
    by_cases h : s.implements = true
    · simp [h, lastAux]
    · simp only [h, Bool.false_eq_true, ↓reduceIte, lastAux]
      exact ih (p - 1)

/-- `lastAux` over the first `n` steps reversed, from place `n`. -/
theorem lastAux_take (line : List LineStep) (hN : line.length < 2 ^ 62) : ∀ n, n ≤ line.length →
    (lastAux (line.take n).reverse (Int64.ofNat n) ≠ 0 →
      ∃ j, j < n ∧ lastAux (line.take n).reverse (Int64.ofNat n) = Int64.ofNat (j + 1) ∧
        (line.getD j default).implements = true) ∧
    ((∃ j, j < n ∧ (line.getD j default).implements = true) → lastAux (line.take n).reverse (Int64.ofNat n) ≠ 0)
  | 0, _ => ⟨fun h => absurd rfl h, fun ⟨j, hj, _⟩ => absurd hj (Nat.not_lt_zero _)⟩
  | n + 1, hn => by
    have hlt : n < line.length := by omega
    have htake : (line.take (n + 1)).reverse = line.getD n default :: (line.take n).reverse := by
      rw [List.take_add_one, List.reverse_append]
      simp [List.getD_eq_getElem?_getD, hlt]
    rw [htake]
    obtain ⟨ih1, ih2⟩ := lastAux_take line hN n (by omega)
    by_cases himp : (line.getD n default).implements = true
    · simp only [lastAux, himp, ↓reduceIte]
      exact ⟨fun _ => ⟨n, by omega, rfl, himp⟩, fun _ => ofNat_ne_zero (by omega)⟩
    · simp only [lastAux, himp, Bool.false_eq_true, ↓reduceIte, ofNat_succ_sub]
      refine ⟨fun h => ?_, fun ⟨j, hj, hji⟩ => ?_⟩
      · obtain ⟨j, hj, he, hji⟩ := ih1 h
        exact ⟨j, by omega, he, hji⟩
      · have hjn : j ≠ n := fun h => himp (h ▸ hji)
        exact ih2 ⟨j, by omega, hji⟩

/-- `lastImplementation` read as the rule: where the task's line holds a step of the type implementation,
the place of one such step, and 0 only where it holds none. -/
theorem lastImplementation_spec (t : Task) (hN : t.line.length < 2 ^ 62) :
    (lastImplementation t ≠ 0 → (stepAt t (lastImplementation t)).2 = true ∧
      (stepAt t (lastImplementation t)).1.implements = true) ∧
    (implements t = true → lastImplementation t ≠ 0) := by
  have h := lastAux_take t.line hN t.line.length (Nat.le_refl _)
  rw [List.take_length] at h
  rw [lastImplementation_eq]
  obtain ⟨h1, h2⟩ := h
  refine ⟨fun hne => ?_, fun himp => h2 ?_⟩
  · obtain ⟨j, hj, he, hji⟩ := h1 hne
    rw [he, stepAt_place t hj hN]
    exact ⟨rfl, hji⟩
  · unfold implements at himp
    obtain ⟨s, hs, hsi⟩ := List.any_eq_true.mp himp
    obtain ⟨j, hj, hjs⟩ := List.getElem_of_mem hs
    exact ⟨j, hj, by simp [List.getD_eq_getElem?_getD, hj, hjs, hsi]⟩

end Workflow.Rows

end ProgressLine
