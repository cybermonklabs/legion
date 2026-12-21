import Perennial.Std.ByteString

/-!
A Go string (`GoString`, a list of bytes) holds the Cores `String` `s` when it is
`stringToGoString s`, its UTF-8 bytes. Two Cores strings are equal exactly when the Go strings
that hold them are, so Go's `==` on strings decides the Cores `=`.

Lean's core library has no lemma that `ByteArray.toList` is the list of the array's bytes; the
first two lemmas prove it.
-/

namespace Perennial

theorem byteArray_toList_loop (bs : ByteArray) (i : Nat) (r : List UInt8) :
    ByteArray.toList.loop bs i r = r.reverse ++ bs.data.toList.drop i := by
  fun_induction ByteArray.toList.loop bs i r with
  | case1 i r h ih =>
    rw [ih]
    have hi : i < bs.data.toList.length := by simpa using h
    have hget : bs.get! i = bs.data.toList[i] := by
      rcases bs with ⟨arr⟩
      simp only [ByteArray.get!, Array.getElem_toList]
      exact getElem!_pos arr i h
    rw [List.drop_eq_getElem_cons hi, hget]
    simp
  | case2 i r h =>
    rw [List.drop_eq_nil_of_le (by simp; omega), List.append_nil]

theorem byteArray_toList_eq (bs : ByteArray) : bs.toList = bs.data.toList := by
  simp [ByteArray.toList, byteArray_toList_loop]

theorem stringToGoString_inj {a b : String} (h : stringToGoString a = stringToGoString b) :
    a = b := by
  unfold stringToGoString at h
  have hbyte : ∀ x y : UInt8, BitVec.ofNat 8 x.toNat = BitVec.ofNat 8 y.toNat → x = y := by
    intro x y hxy
    have hx := x.toNat_lt
    have hy := y.toNat_lt
    have := congrArg BitVec.toNat hxy
    simp only [BitVec.toNat_ofNat] at this
    apply UInt8.toNat_inj.mp
    omega
  have hl : a.toUTF8.toList = b.toUTF8.toList := (List.map_inj_right hbyte).mp h
  rw [byteArray_toList_eq, byteArray_toList_eq] at hl
  have hb : a.toUTF8 = b.toUTF8 := ByteArray.ext (Array.toList_inj.mp hl)
  exact String.toByteArray_inj.mp (by simpa using hb)

theorem stringToGoString_eq_iff {a b : String} :
    stringToGoString a = stringToGoString b ↔ a = b :=
  ⟨stringToGoString_inj, fun h => h ▸ rfl⟩

end Perennial

#print axioms Perennial.stringToGoString_inj
