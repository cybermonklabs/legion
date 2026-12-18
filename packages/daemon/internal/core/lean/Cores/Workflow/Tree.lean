import Cores.Workflow.Stepping

/-!
# `Workflow` tree: the copy of what stays of `internal/core/workflow/tree.go`

LEGION's decision of 2026-12-17 22:45Z (INFRA-6532, model first) removed every hold of `tree.go` and `words_tree.go`:
the retro or merge held for children and resting roots (`retroHoldOf`, `holdRetro`; INFRA-3570 R29, R13, R5, R37), and
a phase's start held while Dispatch shows an open child (`childrenHold`, `awaitChildren`; R29). What stays is the claim
a task's step runs as, which the owner's retro takes from the issue's own architect.
-/

namespace Workflow

def claimOf (s : State) (t : Task) (place : Int64) : String :=
  let (step, _) := stepAt t place
  if step.phase == Retro && t.ownersRetro then s.ownArchitect else step.claim

end Workflow
