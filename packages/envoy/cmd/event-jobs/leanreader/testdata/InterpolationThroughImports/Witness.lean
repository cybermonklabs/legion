import InterpSay

-- The interpolation supplies one placeholder to the theorem statement.
theorem t : (say "{(sorry : Nat)}").length ≥ 0 := Nat.zero_le _

-- The oracle prints the label once in the statement. The proof repeats that same term.
set_option pp.proofs false
