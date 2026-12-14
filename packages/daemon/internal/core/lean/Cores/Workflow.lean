import Cores.Workflow.Types
import Cores.Workflow.Codec
import Cores.Workflow.Words
import Cores.Workflow.Step
import Cores.Workflow.Link
import Cores.Workflow.Proofs
import Cores.Workflow.Faults.L15
import Cores.Workflow.Faults.Compare

/-!
# The workflow core's copy, its proofs and its planted faults

`lake build Cores.Workflow` builds every module of the entry `step-workflow`: the copy, its codec,
its link, the theorems with their axioms checks, and the planted faults with their refutations.
-/
