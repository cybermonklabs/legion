import Cores.Daemon.Table

/-!
# The composed core's table, split per issue tree (p-tree-core)

The shape of INFRA-3570 plan v155's p-tree-core, Phase A of INFRA-6532's tree-core work: the
obligation table splits per issue tree, so composed applies of different trees run at once under
INFRA-9065's per-project barrier and per-tree advisory keys (cybermonklabs/legion#9298, which puts
the composed apply under its subject's tree). This module holds the types, the step and how an event
names its tree. The statements are `Cores.Daemon.TreeSpec` (the table's) and
`Cores.Daemon.TreeWorkflowSpec` (the routed step's). No proof is written yet. Phase B writes the
proofs, the Go port, the codec and the migration, and then deletes the per-project `Table`
(`Table.lean`), which this module leaves unchanged so the old statements stay beside the new ones.

- `TreeTable`: one tree's table, one row per tree. It holds the tree's entries, the Highest of each
  kind and subject first opened in the tree, and the counter that the tree's effects take their ids
  from. The tree's runner time is the row's `now`, as the project row's is today (`LockComposition`,
  `corerun/workflowcore/composed.go:63-89`).
- `OutageRow`: the project's outage item, its one row. LEGION, 2026-12-19 02:20:38Z: one project
  row for the outage item, written only when an obligation reaches its outage point. A step writes
  the row only where an obligation joins the item at its outage point, or an obligation that joined
  the item ends (`TreeSpec.OutageFrame`).
- `TreeView`: what one composed apply steps: the table of its subject's tree and the outage row.
- `ProjectTables`: every tree's table and the outage row. The statements that speak of all the
  project's trees read it.

How an event names its tree. Every table event names one obligation (`TableEvent.obligation`), and
an obligation is of the issue whose core opened it: the text of its subject before the first `/`
(`workflow/step.go:539`, `subjectOf(st.s.Issue, ...)`, and `workflow/agent_wait.go:143`,
`agentWaitSubject(st.s.Issue, w)`). The runner resolves that issue's tree from the record
(`issues.tree`) under the tree's key, and the project step is given the result as `route`. A
workflow event names its issue (`WorkflowEvent.issue`), and every Open, Close and Moot of that
issue's core names an obligation of the same issue, so one apply steps one tree
(`TreeWorkflow.lean`, `WorkflowEvent.issueOf`).

Effect ids. A tree's effects take the next ids of the tree's counter (`treeEmit`). The outage
item's two effects, `outage_join` and `outage_end`, take the next ids of the outage row's counter
(`outageEmit`). Dispatch keeps each outage write once by (project, item, effect)
(`core_outage_effects`' primary key, envoy migration `20261217230838_core_outage_items`; the key
`core-outage:<project>:<item>:<effect>`, `dispatch/outage.go:52-54`). Two trees' joins of one item
must never share an id, or Dispatch reads the second join as a retry of the first and records only
one of the two obligations. The other readers of a table effect's id need it unique within a tree
at most: `mintedInOrder` skips table effects (`Auxiliary`, `corerun/apply.go:300-315`,
`composed.go:256`), `CorePoint.validate` needs it above 0 (`record/outbox_core_point.go:32-35`),
and the point key, below, no longer names it.

Point keys. The runner applies a point's event under the key `point:<project>:<id>` today
(`corerun/apply.go:148`). Under per-tree counters two trees can mint one id. The key this shape
gives a point is the obligation and the point: `point:<project>:<kind>:<episode>:<point>:<subject>`.
An obligation is made at most once in a project, and it asks each of its three points once
(`TreeSpec.ProjectPointKeys`), so the key names one ask. The key names no tree and no effect id.
So a move between trees leaves the key of every queued point standing, and no counter must start
above the keys the runner spent (the reason for `LockComposition`'s seed, `composed.go:58-83`).
-/

namespace Daemon

open Core

/-- The key of an issue tree: the key of its root issue, the record's `issues.tree` (INFRA-9065). -/
abbrev TreeKey := String

/-- One tree's obligation table. Old: the `entries`, `highest` and `lastEffect` of `Table`, which
is one per project. -/
structure TreeTable where
  entries : List Entry
  highest : List Highest
  lastEffect : EffectID
deriving DecidableEq, Repr, Inhabited

def TreeTable.empty : TreeTable := { entries := [], highest := [], lastEffect := 0 }

/-- The project's outage item. `item` is the item open now, 0 none (old `Table.outage`).
`lastItem` is the last item opened (old `Table.lastOutage`). `members` holds the identities of the
open obligations, of every tree of the project, in `item`, in the order they joined; the old table
read them from its own entries (`anyIn`), which one tree's table cannot do for the other trees. A
list, not a count: a leave removes its own identity, so a repeated leave cannot lower the item's
size, and no `Int64` count can wrap. `lastEffect` is the counter that `outage_join` and
`outage_end` take their ids from. -/
structure OutageRow where
  item : Int64
  lastItem : Int64
  members : List ID
  lastEffect : EffectID
deriving DecidableEq, Repr, Inhabited

def OutageRow.empty : OutageRow := { item := 0, lastItem := 0, members := [], lastEffect := 0 }

/-- What one composed apply steps: the table of its subject's tree, and the outage row. -/
structure TreeView where
  tree : TreeTable
  outage : OutageRow
deriving DecidableEq, Repr, Inhabited

def TreeView.empty : TreeView := { tree := TreeTable.empty, outage := OutageRow.empty }

/-- The project's obligation tables, as the database holds them: one row per tree, by its key, and
the outage row. -/
structure ProjectTables where
  trees : List (TreeKey × TreeTable)
  outage : OutageRow
deriving DecidableEq, Repr, Inhabited

def ProjectTables.empty : ProjectTables := { trees := [], outage := OutageRow.empty }

/-- The first row of tree `k`. -/
def lookupTree (k : TreeKey) : List (TreeKey × TreeTable) → Option TreeTable
  | [] => none
  | (k', t) :: ts => if k' = k then some t else lookupTree k ts

/-- The table of tree `k`: its row, or the empty table where it has none yet (Go: the row the
apply makes on its tree's first apply). -/
def ProjectTables.get (p : ProjectTables) (k : TreeKey) : TreeTable :=
  (lookupTree k p.trees).getD TreeTable.empty

/-- The rows with tree `k`'s first row replaced by `t`, or a row of `t` appended. -/
def setTree (k : TreeKey) (t : TreeTable) : List (TreeKey × TreeTable) → List (TreeKey × TreeTable)
  | [] => [(k, t)]
  | (k', t') :: ts => if k' = k then (k, t) :: ts else (k', t') :: setTree k t ts

/-- Every entry of every tree, in row order. -/
def ProjectTables.allEntries (p : ProjectTables) : List Entry :=
  p.trees.flatMap (·.2.entries)

/-- The obligation a table event names: an Open's, a Close's or a Moot's identity, or a point
event's or an owner check's `ref`. The project step routes the event to that obligation's tree. -/
def TableEvent.obligation (e : TableEvent) : ID :=
  if e.kind = "open" then openID e.open_
  else if e.kind = "close" then closeID e.close
  else if e.kind = "moot" then mootID e.moot
  else e.ref

/-! ## The step of one tree's table beside the outage row -/

/-- `emit` of a tree effect: it takes the next id of the tree's counter. -/
def treeEmit (v : TreeView) (effs : List TableEffect) (a : TableEffect) : TreeView × List TableEffect :=
  ({ v with tree := { v.tree with lastEffect := v.tree.lastEffect + 1 } },
    effs ++ [{ a with id := v.tree.lastEffect + 1 }])

/-- `emit` of an outage effect (`outage_join`, `outage_end`): it takes the next id of the outage
row's counter, which every tree's join and end of the project share. -/
def outageEmit (v : TreeView) (effs : List TableEffect) (a : TableEffect) : TreeView × List TableEffect :=
  ({ v with outage := { v.outage with lastEffect := v.outage.lastEffect + 1 } },
    effs ++ [{ a with id := v.outage.lastEffect + 1 }])

/-- `stepOpen` of the tree's table. -/
def treeOpen (l : Limits) (v : TreeView) (at_ : Time) (o : Core.Open) : TreeView × List TableEffect :=
  if above v.tree.highest (openID o) then
    let w := l.work o.workLimit
    if o.until = 0 ∧ w.2 = false then
      treeEmit v [] { kind := "refuse_open", ref := openID o }
    else
      let e := newEntry l at_ (if o.until = 0 then at_ + w.1 else o.until) o
      let v := { v with tree := { v.tree with entries := v.tree.entries ++ [e],
                                               highest := setHighest o.kind o.subject o.episode
                                                 v.tree.highest } }
      let r := treeEmit v [] { kind := "ask_point", ref := e.id, point := pointWork, at_ := e.workPoint }
      let r := treeEmit r.1 r.2
        { kind := "ask_point", ref := e.id, point := pointAlert, at_ := e.alertPoint }
      treeEmit r.1 r.2 { kind := "ask_point", ref := e.id, point := pointOutage, at_ := e.outagePoint }
  else (v, [])

/-- `prune`: removes `id`'s entries, `x` the first. Where `x` joined the open item, `id` leaves
its members, and where that leaves the item no member, the item ends. Where `x` joined no item, the
step neither reads nor writes the outage row. -/
def treePrune (v : TreeView) (id : ID) (x : Entry) : TreeView × List TableEffect :=
  let v := { v with tree := { v.tree with entries := removeAll id v.tree.entries } }
  if x.outage = 0 then (v, [])
  else
    let v := { v with outage := { v.outage with members := v.outage.members.filter (· != id) } }
    if v.outage.item = 0 ∨ v.outage.members ≠ [] then (v, [])
    else
      let r := outageEmit v [] { kind := "outage_end", item := v.outage.item }
      ({ r.1 with outage := { r.1.outage with item := 0 } }, r.2)

/-- `stepUnheld` of the tree's table. -/
def treeUnheld (v : TreeView) (id : ID) : TreeView × List TableEffect :=
  if above v.tree.highest id then treeEmit v [] { kind := "refuse_end", ref := id } else (v, [])

/-- `stepClose` of the tree's table. -/
def treeClose (v : TreeView) (c : Core.Close) : TreeView × List TableEffect :=
  if validOutcome c.kind c.outcome = false then
    treeEmit v [] { kind := "refuse_close", ref := closeID c }
  else
    match find? (closeID c) v.tree.entries with
    | some x => treePrune v (closeID c) x
    | none => treeUnheld v (closeID c)

/-- `stepMoot` of the tree's table. -/
def treeMoot (v : TreeView) (m : Core.Moot) : TreeView × List TableEffect :=
  if withdrawing m.by_ then
    match find? (mootID m) v.tree.entries with
    | some x => treePrune v (mootID m) x
    | none => treeUnheld v (mootID m)
  else treeEmit v [] { kind := "refuse_moot", ref := mootID m }

/-- `nextOutage` of the outage row: the open item, else the next, never 0. -/
def nextItem (o : OutageRow) : OutageRow :=
  if o.item = 0 then
    let n := if o.lastItem + 1 = 0 then 1 else o.lastItem + 1
    { o with lastItem := n, item := n }
  else o

/-- `stepPoint` of the tree's table. At its outage point an entry in no item joins the open item,
or opens one, and is added to its members. -/
def treePoint (v : TreeView) (at_ : Time) (id : ID) (p : String) : TreeView × List TableEffect :=
  match find? id v.tree.entries with
  | some e =>
    if p = pointWork ∧ at_ ≥ e.workPoint ∧ e.workDue = false then
      treeEmit { v with tree := { v.tree with entries := put id { e with workDue := true } v.tree.entries } }
        [] { kind := "work_point", ref := id }
    else if p = pointAlert ∧ at_ ≥ e.alertPoint ∧ e.alerted = false then
      treeEmit { v with tree := { v.tree with entries := put id { e with alerted := true } v.tree.entries } }
        [] { kind := "issue_alert", ref := id }
    else if p = pointOutage ∧ at_ ≥ e.outagePoint ∧ e.outage = 0 then
      let o := nextItem v.outage
      outageEmit { tree := { v.tree with entries := put id { e with outage := o.item } v.tree.entries },
                   outage := { o with members := o.members ++ [id] } }
        [] { kind := "outage_join", ref := id, item := o.item }
    else (v, [])
  | none => (v, [])

/-- `stepOwnerCheck` of the tree's table. -/
def treeOwnerCheck (v : TreeView) (id : ID) : TreeView × List TableEffect :=
  match find? id v.tree.entries with
  | some e =>
    if e.workDue = true ∧ e.ownerTold = false then
      treeEmit { v with tree := { v.tree with entries := put id { e with ownerTold := true } v.tree.entries } }
        [] { kind := "owner_notice", ref := id, to := e.owner }
    else (v, [])
  | none => (v, [])

/-- `StepTable` of one tree's table beside the outage row. Old: `stepTable`. -/
def stepTree (l : Limits) (v : TreeView) (e : TableEvent) : TreeView × List TableEffect :=
  if e.kind = "open" then treeOpen l v e.at_ e.open_
  else if e.kind = "close" then treeClose v e.close
  else if e.kind = "moot" then treeMoot v e.moot
  else if e.kind = "point" then treePoint v e.at_ e.ref e.point
  else if e.kind = "owner_check" then treeOwnerCheck v e.ref
  else (v, [])

/-! ## The project -/

/-- A step function of the tree's table's shape. Old: `StepFn`. -/
abbrev TreeStepFn := Limits → TreeView → TableEvent → TreeView × List TableEffect

/-- One event of the project under `step`: applied to the table of the tree that `route` gives
its obligation, beside the outage row. No other tree's table changes. Go: the composed apply of the
subject's issue, under that issue's tree's key, reads and writes that tree's row, and the outage row
only where the step may write it (`TreeSpec.OutageFrame`). -/
def projectStepOf (step : TreeStepFn) (l : Limits) (route : ID → TreeKey) (p : ProjectTables)
    (e : TableEvent) : ProjectTables × List TableEffect :=
  let k := route e.obligation
  let r := step l { tree := p.get k, outage := p.outage } e
  ({ trees := setTree k r.1.tree p.trees, outage := r.1.outage }, r.2)

/-- The project step of the copy. -/
def stepProject (l : Limits) (route : ID → TreeKey) (p : ProjectTables) (e : TableEvent) :
    ProjectTables × List TableEffect :=
  projectStepOf stepTree l route p e

/-- A move between trees, needed only while the table splits per tree: an issue whose tree changes
(INFRA-9065's cross-tree facts `Handover` and `ReparentRead`, which run exclusive under the project's
barrier) takes its obligations with it. The entries and the Highest rows whose subject `moves`
names leave `src` and are appended to `dst`, in their order. No counter, no other entry and no
outage row changes, and no point is asked again: a point's key names its obligation, not its tree. -/
def moveTrees (moves : String → Bool) (src dst : TreeKey) (p : ProjectTables) : ProjectTables :=
  if src = dst then p
  else
    let s := p.get src
    let d := p.get dst
    let s' := { s with entries := s.entries.filter (fun x => !moves x.id.subject),
                       highest := s.highest.filter (fun h => !moves h.subject) }
    let d' := { d with entries := d.entries ++ s.entries.filter (fun x => moves x.id.subject),
                       highest := d.highest ++ s.highest.filter (fun h => moves h.subject) }
    { p with trees := setTree dst d' (setTree src s' p.trees) }

end Daemon
