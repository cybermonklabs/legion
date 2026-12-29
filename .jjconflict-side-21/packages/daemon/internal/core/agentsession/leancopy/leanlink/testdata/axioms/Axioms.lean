prelude
import Init.Classical

theorem proved : 1 + 1 = 2 := rfl

theorem classical (p : Prop) : p ∨ ¬p := Classical.em p

theorem unproved : 1 + 1 = 3 := sorry

theorem proved' : 2 + 2 = 4 := rfl

theorem unproved' : 2 + 2 = 5 := sorry
