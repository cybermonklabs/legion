import Cores.Close.Strings

/-!
# BrokenTable: one run of the lower case table is wrong

The planted fault moves the run of Cyrillic capitals, U+0410 to U+042F, one rune too far under
`unicode.ToLower`. Go's `TestRunesAgreeWithLean_PlantedFault/broken_lower_table` runs the every-rune
comparison over it (`Close.Link`'s judge of kind 3) and asserts that the comparison fails at
U+0410, so the comparison over the true table can fail.
-/

namespace Close.Faults.BrokenTable

open Close.Unicode

def lowerRuns : Array Run :=
  Close.Unicode.lowerRuns.map fun run => if run.first == 0x410 then { run with delta := run.delta + 1 } else run

end Close.Faults.BrokenTable
