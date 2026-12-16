theorem proved : 1 + 1 = 2 := rfl

theorem classical (p : Prop) : p ∨ ¬p := Classical.em p

theorem unproved : 1 + 1 = 3 := sorry
