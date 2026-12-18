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

/-- Go's `ObligationRead`: the kind of the obligation the step opens for an asked read of a task's
own head, the workflow core's effect `read_attestations` (LEGION 2026-12-17 22:45Z). -/
def ObligationRead : String := "read"

/-- Go's `ObligationJoin`: the kind of the obligation the step opens for an asked join, the workflow
core's effect `join` (LEGION 2026-12-17 22:45Z). -/
def ObligationJoin : String := "join"

/-- Go's `ObligationRound`: the kind of the obligation the step opens for a review round the
workflow core leaves waiting for the next report of its reviewer, the core's effect
`Workflow.EffectRound` (`Review.lean` `openRound`, `roundEffect`: its `owe` names the reviewer's claim,
the role `reviewer`, the task, its place and the entry; LEGION 2026-12-17 23:07Z,
cybermonklabs/legion#10082 case (ii)). -/
def ObligationRound : String := "round"

/-- `readSubject`: `<issue>/<task>/<position>/read/<attempt>/<entry>`. -/
def readSubject (issue : String) (r : Workflow.ReadInputs) : String :=
  s!"{issue}/{r.task}/{r.position}/read/{r.attempt}/{r.entry}"

/-- `joinSubject`: `<issue>/<task>/<place>/join/<attempt>`. -/
def joinSubject (issue : String) (j : Workflow.Join) : String :=
  s!"{issue}/{j.task}/{j.place}/join/{j.attempt}"

/-- `roundSubject`: `<issue>/<task>/<role>/round`. -/
def roundSubject (issue task role : String) : String :=
  s!"{issue}/{task}/{role}/round"

/-- `askedOpen`: the Open the step gives the table for a core effect that asks the engine a read of
a task's own head (`read_attestations`) or a join (`join`), under the deliver limit, or that leaves a
review round waiting for its reviewer (`round`), under the start limit: owed by the issue's owner,
its episode the effect's identity. Any other effect asks for none. -/
def askedOpen (issue owner : String) (f : Workflow.Effect) : Option Core.Open :=
  if f.kind = Workflow.EffectReadInputs then
    some { kind := ObligationRead, subject := readSubject issue f.inputs, episode := f.id, owner,
           workLimit := DeliverBound, «until» := 0 }
  else if f.kind = Workflow.EffectJoin then
    some { kind := ObligationJoin, subject := joinSubject issue f.join, episode := f.id, owner,
           workLimit := DeliverBound, «until» := 0 }
  else if f.kind = Workflow.EffectRound then
    some { kind := ObligationRound, subject := roundSubject issue f.owe.task f.owe.role, episode := f.id,
           owner, workLimit := StartBound, «until» := 0 }
  else none

/-- `Table.holds`: whether the table holds an entry of kind `k` and subject `s`. -/
def holds (t : Table) (k s : String) : Bool :=
  t.entries.any fun x => x.id.kind == k && x.id.subject == s

/-- `coreEffect`. A read, a join or a round the core asks passes on, and the table gets its Open
unless it holds an entry of its kind and subject: the core asks a read again in each step until it
is answered, a carried join asks again with a new identity, and each reviewer completion of a round
asks again, and the table's episode rule would make each of them a second entry. -/
def coreEffect (l : Limits) (issue owner : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : WorkflowRouting :=
  if f.kind = Workflow.EffectOpen then give l st (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then give l st (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then give l st (mootEvent at_ f.moot)
  else
    let st := { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }
    match askedOpen issue owner f with
    | some o => if holds st.s.table o.kind o.subject then st else give l st (openEvent at_ o)
    | none => st

/-- Go's `slices.BinarySearchFunc` of the issues for the key `issue`. -/
def issueIndex (issues : List Workflow.State) (issue : String) : Nat × Bool :=
  Workflow.binarySearchFunc issues issue fun s issue => compare s.issue issue

/-- Go's `strings.Cut(s, "/")`: the text before the first `/`, and whether there is one. -/
def cut (s : String) : String × Bool :=
  (String.ofList (s.toList.takeWhile (· != '/')), s.toList.contains '/')

/-- Go's `strings.Split(s, "/")`. -/
def splitSlash (s : String) : List String :=
  (s.toList.splitOn '/').map String.ofList

/-- `subjectTask`: the task an asked read's or join's subject names, its parts between the issue's
and the last `n`, joined by `/` (Go's `strings.Join(parts[1:len(parts)-n], "/")`); "" where it has
fewer than `n + 2` parts. -/
def subjectTask (parts : List String) (n : Nat) : String :=
  "/".intercalate ((parts.drop 1).take (parts.length - (n + 1)))

/-- The Close of `ref` at outcome `o`, as a workflow effect, so it takes the core's Close path. -/
def askedClose (ref : ID) (o : Outcome) : Workflow.Effect :=
  { (default : Workflow.Effect) with
    kind := Workflow.EffectClose
    close := { kind := ref.kind, subject := ref.subject, episode := ref.episode, outcome := o } }

/-- The Moot of `ref` by `w`, as a workflow effect, so it takes the core's Moot path. -/
def askedMoot (ref : ID) (w : Withdrawal) : Workflow.Effect :=
  { (default : Workflow.Effect) with
    kind := Workflow.EffectMoot
    moot := { kind := ref.kind, subject := ref.subject, episode := ref.episode, by_ := w } }

/-- `askedEnd`: how the state `s` of `issue` (`found`: whether the step holds it) ends the asked read
or join `ref` (LEGION 2026-12-17 22:45Z). A read closes `answered` where its task, found by the id
its subject names, has a read of its own head that stands (`Workflow.ownHeadCovered`); it is moot by
`entry_superseded` where it is no longer the read asked: its task gone, or its position, its join
attempt or the entry of its run at that position not the subject's. A join is moot by
`entry_superseded` where its task is gone or its join attempt is not the subject's, and closes
`joined` where its task no longer waits for the join. Otherwise neither, and at its work point the
owner check tells its owner. -/
def askedEnd (s : Workflow.State) (found : Bool) (issue : String) (ref : ID) : Option Workflow.Effect :=
  if ref.kind = ObligationRead then
    let (t, ok) := Workflow.taskOf s.tasks (subjectTask (splitSlash ref.subject) 4)
    if found && ok && Workflow.ownHeadCovered t then some (askedClose ref Answered)
    else
      let (run, ran) := Workflow.latestRunAt s.runs t.id t.«at»
      if !found || !ok || !ran ||
          readSubject issue { task := t.id, attempt := t.joinAttempt, position := t.«at», entry := run.entry } !=
            ref.subject then
        some (askedMoot ref EntrySuperseded)
      else none
  else if ref.kind = ObligationJoin then
    let parts := splitSlash ref.subject
    let (t, ok) := Workflow.taskOf s.tasks (subjectTask parts 3)
    if !found || !ok || toString t.joinAttempt != parts.getLastD "" then some (askedMoot ref EntrySuperseded)
    else if t.wait != Workflow.WaitJoin then some (askedClose ref Joined)
    else none
  else none

/-- `reportTaken`: the core's step from `b` to `s` took the report `e` carries: its key was not
applied before the step and is after it. A retry of an applied report changes nothing and is not
taken again. -/
def reportTaken (b s : Workflow.State) (e : Workflow.Event) : Bool :=
  e.kind == Workflow.EventReport && !(Workflow.appliedOf b.applied e.report.key).2 &&
    (Workflow.appliedOf s.applied e.report.key).2

/-- `roundEnd`: how the core's step of `issue` from `b` to `s`, its event `e` and its answer `effs`,
ends the round `ref` (LEGION 2026-12-17 23:07Z): it closes `answered` where the step takes a report
of the round's task by the round's role (`reportTaken`), answering no refusal; it is moot by
`entry_superseded` where the step owes the round's task (`owe_task`, `owe_entry`), holds its start
(`await_agent`) or joins it (`join`). Otherwise neither. -/
def roundEnd (issue : String) (b s : Workflow.State) (e : Workflow.Event) (effs : List Workflow.Effect)
    (ref : ID) : Option Workflow.Effect :=
  if ref.kind = ObligationRound then
    if reportTaken b s e && roundSubject issue e.report.task e.report.role == ref.subject &&
        !effs.any (·.kind == Workflow.EffectRefuse) then
      some (askedClose ref Answered)
    else
      let task := subjectTask (splitSlash ref.subject) 2
      if effs.any (fun f => f.kind == Workflow.EffectJoin && f.join.task == task ||
          (f.kind == Workflow.EffectOweTask || f.kind == Workflow.EffectOweEntry ||
            f.kind == Workflow.EffectAwaitAgent) && f.owe.task == task) then
        some (askedMoot ref EntrySuperseded)
      else none
  else none

/-- `stepEnd`: after the core of `issue` took `e` and stepped from `b` to `s`, answering `effs`, the
end of the read, join or round `ref`: a round's from the step (`roundEnd`), a read's or a join's
from the state (`askedEnd`). -/
def stepEnd (b s : Workflow.State) (e : Workflow.Event) (effs : List Workflow.Effect) (issue : String)
    (ref : ID) : Option Workflow.Effect :=
  if ref.kind = ObligationRound then roundEnd issue b s e effs ref else askedEnd s true issue ref

/-- `askedEnds`: the end (`stepEnd`) of each read, join or round of `issue` the table held before the
core's step (`held`), in the table's order. An obligation closes at its work outcome whenever that
comes, and an outage item ends when none of it is open (R7, R14), so the step does not wait for the
work point (LEGION 2026-12-17 22:45Z). -/
def askedEnds (b s : Workflow.State) (e : Workflow.Event) (effs : List Workflow.Effect) (issue : String)
    (held : List Entry) : List Workflow.Effect :=
  held.filterMap fun x => if cut x.id.subject = (issue, true) then stepEnd b s e effs issue x.id else none

/-- `core`. The owner of the reads, joins and rounds the core asks is the issue's owner, which the
core does not write. The ends of the reads, joins and rounds the table held (`askedEnds`) go to the
table before the core's effects: a reviewer's completion that answers a round and leaves the task
silent again asks a new round of the same subject, which opens only once the answered one has
left the table (`holds`). -/
def core (l : Limits) (st : WorkflowRouting) (issue : String) (e : Workflow.Event) : WorkflowRouting :=
  let (i, found) := issueIndex st.s.issues issue
  if !found then st
  else
    let s := st.s.issues.getD i default
    let r := Workflow.step s e
    (askedEnds s r.1 e r.2 issue st.s.table.entries ++ r.2).foldl (coreEffect l issue s.owner e.«at»)
      { st with s := { st.s with issues := st.s.issues.set i r.1 } }

/-- `asked`: at the work point of the asked read or join `ref` of `issue`, its end from the issue's
state (`askedEnd`), before the owner check. -/
def asked (l : Limits) (st : WorkflowRouting) (issue : String) (at_ : Time) (ref : ID) : WorkflowRouting :=
  let (i, found) := issueIndex st.s.issues issue
  let s := if found then st.s.issues.getD i default else default
  match askedEnd s found issue ref with
  | some f => coreEffect l issue s.owner at_ st f
  | none => st

/-- `workPoint`. -/
def workPoint (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) : WorkflowRouting :=
  let st :=
    if ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" then
      let (issue, cut) := cut ref.subject
      if cut then core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
    else if ref.kind = ObligationRead ∨ ref.kind = ObligationJoin then
      let (issue, cut) := cut ref.subject
      if cut then asked l st issue at_ ref else st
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

end Daemon
