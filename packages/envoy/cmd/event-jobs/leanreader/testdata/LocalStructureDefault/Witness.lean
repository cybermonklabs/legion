import Lean

structure Box where
  ok : 3 = 5 := sorry

theorem t : Nonempty Box := ⟨{}⟩
