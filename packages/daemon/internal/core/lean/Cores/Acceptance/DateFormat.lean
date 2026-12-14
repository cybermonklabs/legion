import Cores.Workflow.GoText

/-!
# Acceptance defect: the copy's date arithmetic is compared on 1970-01-01 alone

`rfc3339Milli` re-implements Go's `time.Format(time.RFC3339)` for the null-mergeable stuck words
(`NullMergeableSince`). The step never writes that field; the comparison's generator draws it in
1..200000 ms, all on 1970-01-01, at every depth. `rfcBad` is the copy with one constant changed (the
day-of-month divisor 2141 written 2140): it answers as the copy does at every second of
1970-01-01, and prints 2025-12-13 where Go prints 2025-12-14, so no run of the comparison can tell
it from the copy.

The copy itself agrees with Go at the four dates below (computed with Go 1.27.3's `time.Format`).
-/

namespace Acceptance.DateFormat

open Workflow

theorem copy_agrees_with_go :
    rfc3339Milli 1765700000000 = "2025-12-14T08:13:20Z" ∧
    rfc3339Milli 1709164800000 = "2024-02-29T00:00:00Z" ∧
    rfc3339Milli (-86400001) = "1969-12-30T23:59:59Z" ∧
    rfc3339Milli 253402300800000 = "10000-01-01T00:00:00Z" := by
  decide +kernel

/-- The copy's `rfc3339Milli` with its day-of-month divisor as a parameter (2141 in the copy). -/
def rfcWith (div : UInt32) (ms : Int64) : String :=
  let sec := ms / 1000 - (if ms % 1000 < 0 then 1 else 0)
  let abs : UInt64 := sec.toUInt64 + unixToAbsolute
  let days : UInt64 := abs / 86400
  let d : UInt64 := 4 * days + 3
  let century : UInt64 := d / 146097
  let cd : UInt32 := (d % 146097).toUInt32 ||| 3
  let product : UInt64 := 2939745 * cd.toUInt64
  let cyear : UInt64 := product >>> 32
  let ayday : UInt32 := (product &&& 0xFFFFFFFF).toUInt32 / 2939745 / 4
  let md : UInt32 := div * ayday + 197913
  let amonth : UInt32 := md >>> 16
  let mday : UInt32 := 1 + (md &&& 0xFFFF) / div
  let janFeb : UInt32 := if ayday >= 306 then 1 else 0
  let year : Int64 := (century * 100 - 292277022400).toInt64 + cyear.toInt64 + janFeb.toUInt64.toInt64
  let month : UInt32 := amonth - janFeb * 12
  let clock : UInt64 := abs % 86400
  let hour := clock / 3600
  let min := (clock - hour * 3600) / 60
  let second := clock - hour * 3600 - min * 60
  appendInt year 4 ++ "-" ++ appendInt month.toUInt64.toInt64 2 ++ "-" ++ appendInt mday.toUInt64.toInt64 2 ++ "T" ++
    appendInt hour.toInt64 2 ++ ":" ++ appendInt min.toInt64 2 ++ ":" ++ appendInt second.toInt64 2 ++ "Z"

def rfcBad : Int64 → String := rfcWith 2140

/-- At the ends of the generator's range the planted fault answers as the copy; at a date of this
decade it does not. -/
theorem fault_hidden_from_the_comparison :
    rfcWith 2141 1765700000000 = rfc3339Milli 1765700000000 ∧
    rfcBad 1 = rfc3339Milli 1 ∧ rfcBad 200000 = rfc3339Milli 200000 ∧
    rfcBad 1765700000000 = "2025-12-13T08:13:20Z" := by
  decide +kernel

-- Every second of 1970-01-01 (`#eval`, not a proof): the fault answers as the copy.
/-- info: true -/
#guard_msgs in
#eval (List.range 86400).all fun s => rfcBad (Int64.ofNat (s * 1000)) == rfc3339Milli (Int64.ofNat (s * 1000))

/-- info: 'Acceptance.DateFormat.copy_agrees_with_go' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms copy_agrees_with_go
/-- info: 'Acceptance.DateFormat.fault_hidden_from_the_comparison' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms fault_hidden_from_the_comparison

end Acceptance.DateFormat
