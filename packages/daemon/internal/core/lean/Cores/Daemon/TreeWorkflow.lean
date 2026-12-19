import Cores.Daemon.TreeTable
import Cores.Daemon.Workflow

/-!
# The routed step over one tree's table (p-tree-core, Phase A)

`Workflow.lean`'s routed step, function for function, over `TreeView` (the subject's tree's table
and the project's outage row) in place of the project's `Table`, with `stepTree` in place of
`stepTable`. Phase B ports it to Go (`internal/core/daemon/workflow.go`) and deletes the old copy.

How a workflow event names its tree: by its issue (`WorkflowEvent.issueOf`). A workflow event
names its issue; a table event names an obligation, which is of the issue its subject names before
the first `/`. Every Open, Close and Moot the workflow core of issue `i` answers names an
obligation of `i` (`workflow/step.go:539-570`, `subjectOf(st.s.Issue, ...)`;
`workflow/agent_wait.go:143-257`, `agentWaitSubject(st.s.Issue, w)`), and a point is queued on
the issue whose apply opened its obligation (`corerun/workflowcore/composed.go:290-305`). So every
table event one apply gives the table is of its subject's tree.
-/

namespace Daemon

open Core

/-- The composed step's state with the workflow core in it: the subject's tree's table beside the
project's outage row, and the state of each issue the runner loaded, sorted by Issue. Old:
`WorkflowState`, whose `table` was the project's. -/
structure TreeWorkflowState where
  view : TreeView
  issues : List Workflow.State
deriving DecidableEq, Repr, Inhabited

/-- Go's `workflowRouting` over the tree's view. Old: `WorkflowRouting`. -/
structure TreeRouting where
  s : TreeWorkflowState
  effects : List WorkflowEffect

/-- `give`. -/
def treeGive (l : Limits) (st : TreeRouting) (e : TableEvent) : TreeRouting :=
  let r := stepTree l st.s.view e
  { s := { st.s with view := r.1 }, effects := st.effects ++ r.2.map ofTable }

/-- `coreEffect`. -/
def treeCoreEffect (l : Limits) (issue : String) (at_ : Time) (st : TreeRouting) (f : Workflow.Effect) :
    TreeRouting :=
  if f.kind = Workflow.EffectOpen then treeGive l st (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then treeGive l st (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then treeGive l st (mootEvent at_ f.moot)
  else { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }

/-- `core`. -/
def treeCore (l : Limits) (st : TreeRouting) (issue : String) (e : Workflow.Event) : TreeRouting :=
  let (i, found) := issueIndex st.s.issues issue
  if !found then st
  else
    let r := Workflow.step (st.s.issues.getD i default) e
    r.2.foldl (treeCoreEffect l issue e.«at») { st with s := { st.s with issues := st.s.issues.set i r.1 } }

/-- `workPoint`. -/
def treeWorkPoint (l : Limits) (st : TreeRouting) (at_ : Time) (ref : ID) : TreeRouting :=
  let st :=
    if ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" then
      let (issue, cut) := cut ref.subject
      if cut then treeCore l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
    else st
  treeGive l st (ownerCheckEvent at_ ref)

/-- `tableEffect`. -/
def treeTableEffect (l : Limits) (at_ : Time) (st : TreeRouting) (f : TableEffect) : TreeRouting :=
  if f.kind = "work_point" then treeWorkPoint l st at_ f.ref
  else { st with effects := st.effects ++ [ofTable f] }

/-- `table`. -/
def treeTablePart (l : Limits) (st : TreeRouting) (e : TableEvent) : TreeRouting :=
  if e.kind = "point" then
    let r := stepTree l st.s.view e
    r.2.foldl (treeTableEffect l e.at_) { st with s := { st.s with view := r.1 } }
  else st

/-- `StepWorkflow` over one tree's view. Old: `stepWorkflow`. -/
def stepTreeWorkflow (l : Limits) (s : TreeWorkflowState) (e : WorkflowEvent) :
    TreeWorkflowState × List WorkflowEffect :=
  let st : TreeRouting := { s, effects := [] }
  let st :=
    if e.part = partWorkflow then treeCore l st e.issue e.workflow
    else if e.part = partTable then treeTablePart l st e.table
    else st
  (st.s, st.effects)

/-- The issue an obligation is of: the text of its subject before the first `/`. -/
def obligationIssue (id : ID) : String := (cut id.subject).1

/-- The issue an event is of, whose tree the apply steps: a workflow event's issue, or the issue
of the obligation a table event names. -/
def WorkflowEvent.issueOf (e : WorkflowEvent) : String :=
  if e.part = partWorkflow then e.issue else obligationIssue e.table.obligation

end Daemon
