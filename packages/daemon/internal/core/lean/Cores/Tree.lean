import Cores.Tree.State
import Cores.Tree.Model
import Cores.Tree.Proofs

/-!
# The issue tree's model, its proofs and its planted faults

`lake build Cores.Tree` builds every module of the tree model: its state, Dispatch's writes, the
repair and the engine's step, the theorems with their axioms checks, the planted faults with their
refutations, and the table of cases for Dispatch's and the engine's tests. It imports nothing of
the workflow core's copy.
-/
