import Cores.Daemon.Table
import Cores.Workflow.Step

/-!
The exact copy of `internal/core/daemon/workflow.go`: the workflow core's place in the composed
step, over `Workflow.step` and the table's copy `stepTable`. One definition per Go function, of the
same name in lowerCamel, with Go's branches in Go's order. Go's `workflowRouting` is `WorkflowRouting`, threaded
through its methods; a Go loop over a list is a `foldl` of the loop's body.
-/

namespace Daemon

open Core

structure WorkflowState where
  table : Table
  issues : List Workflow.State
deriving DecidableEq, Repr, Inhabited

/-- `daemon.Part`. -/
abbrev Part := String

def partWorkflow : Part := "workflow"
def partTable : Part := "table"

structure WorkflowEvent where
  part : Part
  issue : String
  workflow : Workflow.Event
  table : TableEvent
deriving DecidableEq, Repr, Inhabited

def workflowCoreEvent (issue : String) (e : Workflow.Event) : WorkflowEvent :=
  { part := partWorkflow, issue, workflow := e, table := default }

def workflowTableEvent (e : TableEvent) : WorkflowEvent :=
  { part := partTable, issue := "", workflow := default, table := e }

structure WorkflowEffect where
  part : Part
  issue : String
  workflow : Workflow.Effect
  table : TableEffect
deriving DecidableEq, Repr, Inhabited

/-- Go's `workflowRouting`: the state the step writes and the effects it answered, in order. -/
structure WorkflowRouting where
  s : WorkflowState
  effects : List WorkflowEffect

/-- A table effect as an effect of the step. -/
def ofTable (f : TableEffect) : WorkflowEffect :=
  { part := partTable, issue := "", workflow := default, table := f }

/-- `give`. -/
def give (l : Limits) (st : WorkflowRouting) (e : TableEvent) : WorkflowRouting :=
  let r := stepTable l st.s.table e
  { s := { st.s with table := r.1 }, effects := st.effects ++ r.2.map ofTable }

/-- `coreEffect`. -/
def coreEffect (l : Limits) (issue : String) (at_ : Time) (st : WorkflowRouting) (f : Workflow.Effect) :
    WorkflowRouting :=
  if f.kind = Workflow.EffectOpen then give l st (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then give l st (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then give l st (mootEvent at_ f.moot)
  else { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }

/-- Go's `slices.BinarySearchFunc` of the issues for the key `issue`. -/
def issueIndex (issues : List Workflow.State) (issue : String) : Nat × Bool :=
  Workflow.binarySearchFunc issues issue fun s issue => compare s.issue issue

/-- `core`. -/
def core (l : Limits) (st : WorkflowRouting) (issue : String) (e : Workflow.Event) : WorkflowRouting :=
  let (i, found) := issueIndex st.s.issues issue
  if !found then st
  else
    let r := Workflow.step (st.s.issues.getD i default) e
    r.2.foldl (coreEffect l issue e.«at») { st with s := { st.s with issues := st.s.issues.set i r.1 } }

/-- Go's `strings.Cut(s, "/")`: the text before the first `/`, and whether there is one. -/
def cut (s : String) : String × Bool :=
  (String.ofList (s.toList.takeWhile (· != '/')), s.toList.contains '/')

/-- `workPoint`. -/
def workPoint (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) : WorkflowRouting :=
  let st :=
    if ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" then
      let (issue, cut) := cut ref.subject
      if cut then core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
    else st
  give l st (ownerCheckEvent at_ ref)

theorem workPoint_start_order (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID)
    (issue : String) (hk : ref.kind = "start") (hc : cut ref.subject = (issue, true)) :
    workPoint l st at_ ref =
      give l (core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode))
        (ownerCheckEvent at_ ref) := by
  simp [workPoint, hk, hc, Workflow.ObligationStep]

/-- info: 'Daemon.workPoint_start_order' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workPoint_start_order

/-- `tableEffect`. -/
def tableEffect (l : Limits) (at_ : Time) (st : WorkflowRouting) (f : TableEffect) : WorkflowRouting :=
  if f.kind = "work_point" then workPoint l st at_ f.ref
  else { st with effects := st.effects ++ [ofTable f] }

/-- `table`. -/
def table (l : Limits) (st : WorkflowRouting) (e : TableEvent) : WorkflowRouting :=
  if e.kind = "point" then
    let r := stepTable l st.s.table e
    r.2.foldl (tableEffect l e.at_) { st with s := { st.s with table := r.1 } }
  else st

/-- `StepWorkflow`: applies `e` to `s` under `l`. -/
def stepWorkflow (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let st : WorkflowRouting := { s, effects := [] }
  let st :=
    if e.part = partWorkflow then core l st e.issue e.workflow
    else if e.part = partTable then table l st e.table
    else st
  (st.s, st.effects)

/-- The runner routes a supervisor's failure through the same obligation table. -/
def stepWorkflowWorkerFailure (l : Limits) (s : WorkflowState) (issue : String) (at_ : Time)
    (f : Workflow.WorkerFailure) : WorkflowState × List WorkflowEffect :=
  let (i, found) := issueIndex s.issues issue
  if !found then (s, [])
  else
    let r := Workflow.stepWorkerFailure (s.issues.getD i default) at_ f
    let st : WorkflowRouting := { s := { s with issues := s.issues.set i r.1 }, effects := [] }
    let st := r.2.foldl (coreEffect l issue at_) st
    (st.s, st.effects)

/-- The runner's composed entry point, including the separate supervision input. -/
def stepWorkflowWithSupervision (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  if e.part == partWorkflow && e.workflow.kind == Workflow.EventWorkerFailed then
    stepWorkflowWorkerFailure l s e.issue e.workflow.«at» e.workflow.failure
  else stepWorkflow l s e

end Daemon
