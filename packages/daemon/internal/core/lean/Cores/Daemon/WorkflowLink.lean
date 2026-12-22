import Cores.Core.Link
import Cores.Daemon.TableLink
import Cores.Workflow.Link
import Cores.Daemon.Faults.WorkflowCompare

/-!
# `Daemon.WorkflowLink`: the exports Go's `internal/core/daemon/leancopy` links for the routed step

The byte encoding of the workflow core's place in the composed step (`Codec.Wire`, each law proved)
and its round-trip marks (`Codec.Mark`), field by field in the order `internal/core/daemon/workflow.go`
declares them; and the exports: `load` decodes the limits and a composed state, `step` applies one
encoded `WorkflowEvent` through the complete workflow transition and answers the next state followed by the effects, the
fault export is `step` over the planted comparison fault of `Faults/WorkflowCompare.lean`, and
`roundtrip` decodes, marks and encodes one value of the routed step's types.

The module imports the shared leaf's link, the table's link and the workflow core's link: its
archive is the entry's one archive, so it holds every symbol the entry's test binaries name.
-/

namespace Daemon

open Codec

instance : Wire WorkflowState where
  put x rest := Wire.put x.table <| Wire.put x.issues rest
  get bs := do
    let (table, bs) ← Wire.get bs
    let (issues, bs) ← Wire.get bs
    pure (⟨table, issues⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkflowEvent where
  put x rest := Wire.put x.part <| Wire.put x.issue <| Wire.put x.workflow <| Wire.put x.table rest
  get bs := do
    let (part, bs) ← Wire.get bs
    let (issue, bs) ← Wire.get bs
    let (workflow, bs) ← Wire.get bs
    let (table, bs) ← Wire.get bs
    pure (⟨part, issue, workflow, table⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkflowEffect where
  put x rest := Wire.put x.part <| Wire.put x.issue <| Wire.put x.workflow <| Wire.put x.table rest
  get bs := do
    let (part, bs) ← Wire.get bs
    let (issue, bs) ← Wire.get bs
    let (workflow, bs) ← Wire.get bs
    let (table, bs) ← Wire.get bs
    pure (⟨part, issue, workflow, table⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-- What the routed step's link holds between events: the composed step's limits and its state. -/
structure WorkflowRun where
  limits : Limits
  state : WorkflowState
deriving DecidableEq, Repr, Inhabited

instance : Wire WorkflowRun where
  put x rest := Wire.put x.limits <| Wire.put x.state rest
  get bs := do
    let (limits, bs) ← Wire.get bs
    let (state, bs) ← Wire.get bs
    pure (⟨limits, state⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark WorkflowState where
  mark p x := ⟨Mark.mark (p + 1) x.table, Mark.mark (p + 2) x.issues⟩

instance : Mark WorkflowEvent where
  mark p x := ⟨Mark.mark (p + 1) x.part, Mark.mark (p + 2) x.issue, Mark.mark (p + 3) x.workflow,
    Mark.mark (p + 4) x.table⟩

instance : Mark WorkflowEffect where
  mark p x := ⟨Mark.mark (p + 1) x.part, Mark.mark (p + 2) x.issue, Mark.mark (p + 3) x.workflow,
    Mark.mark (p + 4) x.table⟩

instance : Mark WorkflowRun where
  mark p x := ⟨Mark.mark (p + 1) x.limits, Mark.mark (p + 2) x.state⟩

theorem workflowState_get_put (v : WorkflowState) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem workflowEvent_get_put (v : WorkflowEvent) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem workflowEffect_get_put (v : WorkflowEffect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem workflowRun_get_put (v : WorkflowRun) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest

namespace WorkflowLink

@[export cores_daemon_workflow_load]
def load (b : ByteArray) : Option WorkflowRun := decode b

/-- The routed step's answer over bytes: the next run, kept by Go's handle, and `put next (put
effects [])`. -/
def answer (stepFn : Limits → WorkflowState → WorkflowEvent → WorkflowState × List WorkflowEffect)
    (s : WorkflowRun) (b : ByteArray) : Option (WorkflowRun × ByteArray) :=
  (decode (α := WorkflowEvent) b).map fun e =>
    let r := stepFn s.limits s.state e
    ({ s with state := r.1 }, ⟨(Wire.put r.1 (Wire.put r.2 [])).toArray⟩)

@[export cores_daemon_workflow_step]
def step (s : WorkflowRun) (b : ByteArray) : Option (WorkflowRun × ByteArray) :=
  answer (stepWorkflowBy Workflow.stepWithReady) s b

@[export cores_daemon_workflow_step_fault_no_owner_check]
def stepNoOwnerCheck (s : WorkflowRun) (b : ByteArray) : Option (WorkflowRun × ByteArray) :=
  answer Faults.WorkflowCompare.stepNoOwnerCheck s b

/-- The type numbers of `leancopy`'s `KindWorkflowState` to `KindWorkflowRun`. -/
@[export cores_daemon_workflow_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked WorkflowState b
  | 1 => marked WorkflowEvent b
  | 2 => marked WorkflowEffect b
  | 3 => marked WorkflowRun b
  | _ => none

end WorkflowLink

/-- info: 'Daemon.workflowState_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowState_get_put
/-- info: 'Daemon.workflowEvent_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowEvent_get_put
/-- info: 'Daemon.workflowEffect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowEffect_get_put
/-- info: 'Daemon.workflowRun_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowRun_get_put

end Daemon
