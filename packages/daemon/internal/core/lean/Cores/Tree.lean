import Cores.Tree.State
import Cores.Tree.Model
import Cores.Tree.Proofs
import Cores.Tree.Cases
import Cores.Tree.Faults.BacklogRefusal
import Cores.Tree.Faults.UnlinkAtBoot
import Cores.Tree.Faults.StopOnlyRoot
import Cores.Tree.Faults.AnyUnlabelledStops
import Cores.Tree.Faults.ReopenKeepsPlan
import Cores.Tree.Faults.WalkStopsAtUnlisted
import Cores.Tree.Faults.UnlistedParentAccepted

/-!
# The issue tree's model, its proofs and its planted faults

`lake build Cores.Tree` builds every module of the tree model: its state, Dispatch's writes, the
repair and the engine's step, the theorems with their axioms checks, the cases for Dispatch's and
the engine's table tests, and the faults with their refutations. Three faults are today's
behaviour (`BacklogRefusal`, `UnlinkAtBoot`, `StopOnlyRoot`); four are readings LEGION decided
against (`AnyUnlabelledStops`, `ReopenKeepsPlan`, `WalkStopsAtUnlisted`, `UnlistedParentAccepted`).
It imports nothing of the workflow core's copy.
-/
