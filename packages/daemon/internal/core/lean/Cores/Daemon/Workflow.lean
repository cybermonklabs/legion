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

/-- `roundOpen`: the Open of the round obligation that the round effect `f` of the core of `issue`, whose owner is
`owner`, asks for (LEGION 2026-12-19 07:21:25Z; INFRA-6532 spec R7's row "A reviewer's completion leaves a review round
that answers nothing"): kind `round`, subject `<issue>/<task>/reviewer/round` (`Workflow.roundSubject`), episode the
effect's id, which the task keeps as its `round`, owed by the issue's owner, its architect, with the start limit. -/
def roundOpen (issue owner : String) (f : Workflow.Effect) : Core.Open :=
  { kind := "round", subject := Workflow.roundSubject issue f.owe.task, episode := f.id, owner,
    workLimit := StartBound, «until» := 0 }

/-- `roundClose`: the Close, `answered`, of task `t`'s round obligation of `issue`, the episode the task held. -/
def roundClose (issue : String) (t : Workflow.Task) : Core.Close :=
  { kind := "round", subject := Workflow.roundSubject issue t.id, episode := t.round, outcome := Answered }

/-- `cleared`: task `t` held an open round episode, and the core's step, which left `next`, ended it: `next` holds no
task of `t`'s id, or that task holds another episode or none. -/
def cleared (next : Workflow.State) (t : Workflow.Task) : Bool :=
  t.round != 0 && (next.tasks.find? (·.id == t.id)).all (·.round != t.round)

/-- `coreEffect`. Each Open, Close and Moot goes to the table, a Moot of kind `round` (the core's end of a round
obligation: `Workflow.endRound`, `Workflow.rejoinAttester`) among them; a round effect goes to the table as the Open of
its round obligation (`roundOpen`, the issue's owner `owner`). Every other effect is an effect of the step. -/
def coreEffect (l : Limits) (issue owner : String) (at_ : Time) (st : WorkflowRouting) (f : Workflow.Effect) :
    WorkflowRouting :=
  if f.kind = Workflow.EffectOpen then give l st (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then give l st (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then give l st (mootEvent at_ f.moot)
  else if f.kind = Workflow.EffectRound then give l st (openEvent at_ (roundOpen issue owner f))
  else { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }

/-- `answerRound`: at a report the route takes, the table closes `answered` the round obligation of task `t` (of the
issue state before the core's step) whose episode the core's step cleared (`cleared`): the reviewer's completion clears
it (`Workflow.clearRound`) before its round settles. An episode the same step mooted is gone by then, and the close is
late. -/
def answerRound (l : Limits) (issue : String) (at_ : Time) (next : Workflow.State) (st : WorkflowRouting)
    (t : Workflow.Task) : WorkflowRouting :=
  if cleared next t then give l st (closeEvent at_ (roundClose issue t)) else st

/-- Go's `slices.BinarySearchFunc` of the issues for the key `issue`. -/
def issueIndex (issues : List Workflow.State) (issue : String) : Nat × Bool :=
  Workflow.binarySearchFunc issues issue fun s issue => compare s.issue issue

/-- `core`. The core's effects go to `coreEffect` in order; then, at a report, each task of the issue state before the
step goes to `answerRound`. -/
def core (l : Limits) (st : WorkflowRouting) (issue : String) (e : Workflow.Event) : WorkflowRouting :=
  let (i, found) := issueIndex st.s.issues issue
  if !found then st
  else
    let si := st.s.issues.getD i default
    let r := Workflow.step si e
    let st := r.2.foldl (coreEffect l issue si.owner e.«at»)
      { st with s := { st.s with issues := st.s.issues.set i r.1 } }
    if e.kind = Workflow.EventReport then si.tasks.foldl (answerRound l issue e.«at» r.1) st else st

/-- Go's `strings.Cut(s, "/")`: the text before the first `/`, and whether there is one. -/
def cut (s : String) : String × Bool :=
  (String.ofList (s.toList.takeWhile (· != '/')), s.toList.contains '/')

/-- `workPoint`. -/
def workPoint (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) : WorkflowRouting :=
  let st :=
    if ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" ∨ ref.kind = Workflow.ObligationTechnicalRead then
      let (issue, cut) := cut ref.subject
      if cut then core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
    else st
  if ref.kind = Workflow.ObligationTechnicalRead then give l st (retryWorkEvent at_ ref)
  else give l st (ownerCheckEvent at_ ref)

theorem workPoint_start_order (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID)
    (issue : String) (hk : ref.kind = "start") (hc : cut ref.subject = (issue, true)) :
    workPoint l st at_ ref =
      give l (core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode))
        (ownerCheckEvent at_ ref) := by
  simp [workPoint, hk, hc, Workflow.ObligationStep, Workflow.ObligationTechnicalRead, Core.TechnicalReadBound]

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

end Daemon
