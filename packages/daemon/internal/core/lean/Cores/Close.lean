import Cores.Close.Types
import Cores.Close.UnicodeTables
import Cores.Close.Strings
import Cores.Close.Wait
import Cores.Close.Codec
import Cores.Close.Guarantee
import Cores.Close.Faults.DropsUnknown
import Cores.Close.Faults.ReadBeforeEntry
import Cores.Close.Faults.PersonsClose
import Cores.Close.Faults.BrokenTable
import Cores.Close.Doors
import Cores.Close.Faults.ArchitectsPark
import Cores.Close.Faults.OutsideSessionPerson
import Cores.Close.Faults.ControllerPark
import Cores.Close.Faults.MergeCloses
import Cores.Close.Rules
import Cores.Close.RulesGuarantee
import Cores.Close.Faults.RuleFaults
import Cores.Close.RuleCases
import Cores.Close.Link

/-!
# The close core: `record.CloseWaitOf`, guarantee 7b and its planted faults

`lake build Cores.Close` builds every module of the close core's copy: its types and Go's Unicode
tables, the string rules it reads, `CloseWaitOf` and `CloseWait.Done`, the codec, guarantee 7b's
three statements with their axioms checks, the decision of the doors to the close of a merged issue
(`Close.Doors`), the judge with the five rules ahead of the Go with 7b restated over it and its table
(`Close.Rules`, `Close.RulesGuarantee`, `Close.RuleCases`), the planted faults with their refutations and controls, and the exports Go's `internal/record/leancopy` links (`Close.Link`).
-/
