import Legion.Proof.Daemon.Lits
import Perennial.Proof.fmt.PureArgs
import Init.Data.Nat.ToString
import Init.Data.Int.ToString

namespace Perennial

/-- UTF-8 encoding preserves concatenation. -/
theorem goString_append (a b : String) :
    stringToGoString (a ++ b) = stringToGoString a ++ stringToGoString b := by
  obtain ⟨ca, rfl⟩ := String.exists_eq_ofList a
  obtain ⟨cb, rfl⟩ := String.exists_eq_ofList b
  rw [← String.ofList_append, stringToGoString_ofList, stringToGoString_ofList,
    stringToGoString_ofList]
  simp [List.flatMap_append, List.map_append]

/-- A decimal digit's UTF-8 encoding is the corresponding ASCII byte. -/
theorem decimal_digit_bytes (d : Nat) (h : d < 10) :
    (String.utf8EncodeChar (Nat.digitChar d)).map (fun b => BitVec.ofNat 8 b.toNat) =
      [fmt.digitByte d] := by
  have hd : d = 0 ∨ d = 1 ∨ d = 2 ∨ d = 3 ∨ d = 4 ∨
      d = 5 ∨ d = 6 ∨ d = 7 ∨ d = 8 ∨ d = 9 := by omega
  rcases hd with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;> decide

/-- The two independently defined decimal digit algorithms produce the same bytes. -/
theorem decimalNat_toDigits (n : Nat) :
    ((Nat.toDigits 10 n).flatMap String.utf8EncodeChar).map
      (fun b => BitVec.ofNat 8 b.toNat) = fmt.decimalNat n := by
  induction n using Nat.strongRecOn with
  | _ n ih =>
    by_cases h : n < 10
    · rw [Nat.toDigits_of_lt_base h, fmt.decimalNat_of_lt h]
      simpa using decimal_digit_bytes n h
    · have hge : 10 ≤ n := by omega
      have hdiv : n / 10 < n := Nat.div_lt_self (by omega) (by omega)
      rw [Nat.toDigits_of_base_le (by omega) hge, fmt.decimalNat_of_ge hge]
      simp only [List.flatMap_append, List.map_append]
      rw [ih (n / 10) hdiv]
      simpa using congrArg (fun x => fmt.decimalNat (n / 10) ++ x)
        (decimal_digit_bytes (n % 10) (Nat.mod_lt n (by omega)))

theorem decimalNat_repr (n : Nat) :
    stringToGoString (toString n) = fmt.decimalNat n := by
  rw [Nat.toString_eq_ofList_toDigits, stringToGoString_ofList]
  exact decimalNat_toDigits n

theorem decimalNat_repr' (n : Nat) :
    stringToGoString n.repr = fmt.decimalNat n := by
  simpa only [Nat.toString_eq_repr] using decimalNat_repr n

theorem lit_minus : stringToGoString "-" = [W8 45] := by
  rw [show ("-" : String) = String.ofList ['-'] from rfl, stringToGoString_ofList]
  decide

theorem lit_hash : stringToGoString "#" = go!"#" := by
  rw [show ("#" : String) = String.ofList ['#'] from rfl, stringToGoString_ofList]
  decide


/-- Signed decimal includes the most-negative 64-bit input: the proof is over all `Int`. -/
theorem decimal_toString (z : Int) :
    fmt.decimal z = stringToGoString (toString z) := by
  cases z with
  | ofNat n =>
    simp [Int.toString_eq_repr, Int.repr, fmt.decimal_natCast, decimalNat_repr']
  | negSucc n =>
    simp [Int.toString_eq_repr, Int.repr, fmt.decimal, goString_append,
      decimalNat_repr', lit_minus]

theorem decimal_Int64 (n : Int64) :
    fmt.decimal (sint.Z n.toBitVec) = stringToGoString (toString n) := by
  change fmt.decimal n.toInt = stringToGoString (toString n.toInt)
  exact decimal_toString n.toInt

end Perennial
