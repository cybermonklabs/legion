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
import Cores.Close.Unmerged
import Cores.Close.Faults.ClosesOverUnmerged
import Cores.Close.Link

/-!
# The close core: `record.CloseWaitOf`, guarantee 7b and its planted faults

`lake build Cores.Close` builds every module of the close core: its types and Go's Unicode tables,
the string rules it reads, the check rules of `Close.Wait` with their lemmas (`Close.Guarantee`),
the close's judge `Rules.closeWaitOf`, which is `record.CloseWaitOf`, with guarantee 7b over it
(`Close.Rules`, `Close.RulesGuarantee`) and the table of the five rules (`Close.RuleCases`), the
codec, the decision of the doors to the close of a merged issue (`Close.Doors`), the close that never
closes over a task's passed head that no merged head holds and the next change that carries it
(`Close.Unmerged`), the planted faults with their refutations and controls, and the exports Go's
`internal/record/leancopy` links (`Close.Link`).
-/
