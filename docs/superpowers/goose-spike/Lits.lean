import Legion.Proof.Daemon.Strings

/-!
The Go string literal of each Cores string constant the proofs meet. `decide` and `rfl` cannot
evaluate `String.toUTF8` on a literal, so each goes through `String.ofList`.
-/

namespace Perennial

theorem stringToGoString_ofList (l : List Char) :
    stringToGoString (String.ofList l) =
      (l.flatMap String.utf8EncodeChar).map (fun b => BitVec.ofNat 8 b.toNat) := by
  simp only [stringToGoString, String.toUTF8_eq_toByteArray, String.toByteArray_ofList,
    List.utf8Encode_eq_toByteArray, byteArray_toList_eq, List.toList_data_toByteArray]

theorem lit_start : stringToGoString "start" = go!"start" := by
  rw [show ("start" : String) = String.ofList ['s', 't', 'a', 'r', 't'] from rfl,
    stringToGoString_ofList]
  decide

theorem lit_deliver : stringToGoString "deliver" = go!"deliver" := by
  rw [show ("deliver" : String) = String.ofList ['d', 'e', 'l', 'i', 'v', 'e', 'r'] from rfl,
    stringToGoString_ofList]
  decide

theorem lit_empty : stringToGoString "" = [] := by
  rw [show ("" : String) = String.ofList [] from rfl, stringToGoString_ofList]
  rfl

theorem lit_refuse_open : stringToGoString "refuse_open" = go!"refuse_open" := by
  rw [show ("refuse_open" : String) =
      String.ofList ['r', 'e', 'f', 'u', 's', 'e', '_', 'o', 'p', 'e', 'n'] from rfl,
    stringToGoString_ofList]
  decide

theorem lit_ask_point : stringToGoString "ask_point" = go!"ask_point" := by
  rw [show ("ask_point" : String) =
      String.ofList ['a', 's', 'k', '_', 'p', 'o', 'i', 'n', 't'] from rfl,
    stringToGoString_ofList]
  decide

theorem lit_work : stringToGoString "work" = go!"work" := by
  rw [show ("work" : String) = String.ofList ['w', 'o', 'r', 'k'] from rfl,
    stringToGoString_ofList]
  decide

theorem lit_alert : stringToGoString "alert" = go!"alert" := by
  rw [show ("alert" : String) = String.ofList ['a', 'l', 'e', 'r', 't'] from rfl,
    stringToGoString_ofList]
  decide

theorem lit_outage : stringToGoString "outage" = go!"outage" := by
  rw [show ("outage" : String) = String.ofList ['o', 'u', 't', 'a', 'g', 'e'] from rfl,
    stringToGoString_ofList]
  decide

end Perennial
