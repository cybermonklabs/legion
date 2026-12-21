/-!
# Selected plan waits

This starts after `internal/plan` resolves merges, step groups and report attestation targets
and checks ordinary `needs` cycles. `parentID` travels on the wire, but creates no edge:
Go has already used it in the resolved `merges` flag. An edge written `x waitsFor y` requires
`y` to rank strictly before `x`.
-/

namespace PlanWaits

structure Report where
  place : Int64
  attests : List String

structure Task where
  id : String
  merges : Bool
  parentID : String
  needs : List String
  groups : List (List Report)

structure RankRow where
  taskID : String
  eventKind : String
  place : Int64
  rank : Int64

private structure TaskNodes where
  id : String
  ordinal : Nat
  start : Nat
  lastPass : Nat
  finish : Nat
  merge : Option Nat
  attested : Nat
  builtOn : Nat
  firstGroup : Nat

private def TaskNodes.done (t : TaskNodes) : Nat := t.merge.getD t.finish

/-- Give each task consecutive report vertices, then its last pass, finish, attested and built-on
vertices, optional merge, and one barrier vertex per group with more than one report. -/
private def layout (tasks : List Task) : Option (Nat × Array TaskNodes) := do
  let mut first := 0
  let mut index : Array TaskNodes := Array.emptyWithCapacity tasks.length
  for task in tasks do
    if let some previous := index.back? then
      guard ((compare previous.id task.id).isLT)
    let mut lastPass := first + 1
    let mut joins := 0
    for group in task.groups do
      let count := group.length
      guard (count != 0)
      lastPass := lastPass + count
      if count > 1 then
        joins := joins + 1
    let finish := lastPass + 1
    let attested := lastPass + 2
    let builtOn := lastPass + 3
    let merge := if task.merges then some (lastPass + 4) else none
    let firstGroup := lastPass + (if task.merges then 5 else 4)
    index := index.push
      { id := task.id, ordinal := index.size, start := first, lastPass, finish, merge, attested,
        builtOn, firstGroup }
    first := firstGroup + joins
  return (first, index)

/-- Look up an ID by binary search in the task order sent by Go. -/
private def findTask (index : Array TaskNodes) (id : String) : Option TaskNodes := Id.run do
  let mut lo := 0
  let mut hi := index.size
  for _ in [:index.size] do
    if lo >= hi then
      return none
    let mid := (lo + hi) / 2
    let some nodes := index[mid]? | return none
    match compare id nodes.id with
    | .lt => hi := mid
    | .eq => return some nodes
    | .gt => lo := mid + 1
  return none

/-- Store each prerequisite as both a count and a reverse edge, for Kahn's algorithm. -/
private structure Graph where
  remaining : Array Nat
  dependents : Array (List Nat)

private def Graph.waitsFor (g : Graph) (event prerequisite : Nat) : Graph :=
  { remaining := g.remaining.modify event (· + 1)
    dependents := g.dependents.modify prerequisite (event :: ·) }

private def waitGraph (tasks : List Task) (size : Nat) (index : Array TaskNodes) : Option Graph := do
  let mut graph : Graph := ⟨Array.replicate size 0, Array.replicate size []⟩
  -- The stamp records *this* task's targets, not which tasks another attester co-reads.
  let mut attestsAt := Array.replicate index.size 0
  let mut ordinal := 0
  for task in tasks do
    let own ← index[ordinal]?
    ordinal := ordinal + 1
    let stamp := own.ordinal + 1
    graph := ((graph.waitsFor own.finish own.lastPass).waitsFor own.finish own.attested).waitsFor
      own.finish own.builtOn
    if let some merge := own.merge then
      graph := graph.waitsFor merge own.finish
    let mut previous := own.start
    let mut report := own.start + 1
    let mut nextGroup := own.firstGroup
    for group in task.groups do
      let joined := match group with | _ :: _ :: _ => true | _ => false
      let barrier := if joined then nextGroup else report
      if joined then
        nextGroup := nextGroup + 1
      for step in group do
        graph := graph.waitsFor report previous
        if joined then
          graph := graph.waitsFor barrier report
        for id in step.attests do
          let target ← findTask index id
          graph := graph.waitsFor target.attested report
          -- A foreign target is in Go's task-wide target set exactly when a report names it.
          -- A self target can be absent from all reports, but a task cannot need itself here.
          if attestsAt[target.ordinal]! != stamp then
            attestsAt := attestsAt.set! target.ordinal stamp
            if target.ordinal != own.ordinal then
              graph := graph.waitsFor own.finish target.done
        report := report + 1
      previous := barrier
    graph := graph.waitsFor own.lastPass previous
    for id in task.needs do
      let input ← findTask index id
      let startAfter := if attestsAt[input.ordinal]! == stamp then input.lastPass
        else input.merge.getD input.lastPass
      graph := graph.waitsFor own.start startAfter
      graph := (graph.waitsFor own.builtOn input.attested).waitsFor own.builtOn input.builtOn
      if let some merge := own.merge then
        graph := graph.waitsFor merge input.done
  return graph

/-- A vertex enters `ready` only once its last prerequisite has been ranked. If the queue empties
before that has happened for every vertex, the remaining vertices contain a cycle. -/
private def Graph.topologicalRanks (g : Graph) : Option (Array Nat) := Id.run do
  let ⟨remaining, dependents⟩ := g
  let size := remaining.size
  let mut degree := remaining
  let mut ready := Array.emptyWithCapacity size
  for v in [:size] do
    if degree[v]! == 0 then
      ready := ready.push v
  let mut ranks := Array.replicate size 0
  for next in [:size] do
    let some v := ready[next]? | return none
    ranks := ranks.set! v next
    for dependent in dependents[v]! do
      let count := degree[dependent]! - 1
      degree := degree.set! dependent count
      if count == 0 then
        ready := ready.push dependent
  return some ranks

/-- For task rows in task ID order and reports in place order, return the rank rows in the same
order Go checks: start, reports, last pass, finish, and merge if present. `none` is invalid resolved
input; `some (false, [])` is a cycle. The group, attested and built-on vertices must be ranked but
are not sent back. -/
def rank (tasks : List Task) : Option (Bool × List RankRow) := do
  let (size, index) ← layout tasks
  let graph ← waitGraph tasks size index
  let some ranks := graph.topologicalRanks | return (false, [])
  let mut rows : List RankRow := []
  let mut ordinal := 0
  for task in tasks do
    let own ← index[ordinal]?
    ordinal := ordinal + 1
    let row (kind : String) (place : Int64) (node : Nat) :=
      RankRow.mk task.id kind place (Int64.ofNat ranks[node]!)
    rows := row "start" 0 own.start :: rows
    let mut report := own.start + 1
    for group in task.groups do
      for step in group do
        rows := row "report" step.place report :: rows
        report := report + 1
    rows := row "last_pass" 0 own.lastPass :: rows
    rows := row "finish" 0 own.finish :: rows
    if let some merge := own.merge then
      rows := row "merge" 0 merge :: rows
  return (true, rows.reverse)

/-! ## Witnesses for the two merge-wait shapes -/

private def implementing (id : String) (merges : Bool) (needs : List String) : Task :=
  ⟨id, merges, "", needs, [[⟨1, []⟩], [⟨2, [id]⟩], [⟨3, []⟩]]⟩

private def defaultImplementation (id : String) (merges : Bool) (needs : List String) : Task :=
  ⟨id, merges, "", needs, [[⟨1, []⟩], [⟨2, []⟩], [⟨3, [id]⟩], [⟨4, [id]⟩], [⟨5, []⟩]]⟩

private def attester (id : String) (needs targets : List String) : Task :=
  ⟨id, true, "", needs, [[⟨1, targets⟩], [⟨2, []⟩]]⟩

/-- T co-reads A and B. U co-reads B and C, but C implements and waits for A's merge. U therefore
attests B and C, not A. U can hold B's finish without holding A's merge. -/
def coRead : List Task :=
  [implementing "a" true [], defaultImplementation "b" false [], defaultImplementation "c" false ["a"],
    attester "t" ["a", "b"] ["a", "b"], attester "u" ["b", "c"] ["b", "c"]]

/-- UA and UB implement, so attestation stops there. If TB also needs UA, the path of waits is
A.merge → TA.report → TA.start → UB.last → UB.start → B.merge → TB.report → TB.start →
UA.last → UA.start → A.merge, with intermediate report and attestation vertices omitted. -/
def implementingBridges (both : Bool) : List Task :=
  [implementing "a" true [], implementing "b" true [],
    attester "ta" ["a", "ub"] ["a", "ub"],
    attester "tb" (if both then ["b", "ua"] else ["b"]) (if both then ["b", "ua"] else ["b"]),
    defaultImplementation "ua" (!both) ["a"], defaultImplementation "ub" false ["b"]]

private def before (rows : List RankRow) (a b : String × String × Int64) : Bool :=
  let find key := rows.find? fun r => (r.taskID, r.eventKind, r.place) == key
  match find a, find b with
  | some x, some y => decide (x.rank < y.rank)
  | _, _ => false

section
set_option maxRecDepth 4096
set_option maxHeartbeats 2000000

theorem coRead_ranks :
    ((rank coRead).map fun (acyclic, rows) =>
      acyclic && rows.length == 35 && before rows ("t", "report", 1) ("a", "merge", 0) &&
      before rows ("a", "merge", 0) ("c", "start", 0) &&
      before rows ("c", "start", 0) ("u", "report", 1) &&
      before rows ("u", "report", 1) ("b", "finish", 0)) = some true := by decide +kernel

theorem implementingBridges_cycle :
    ((rank (implementingBridges true)).map fun (acyclic, rows) => (acyclic, rows.length)) =
      some (false, 0) := by decide +kernel

theorem implementingBridges_control :
    ((rank (implementingBridges false)).map fun (acyclic, rows) =>
      acyclic && before rows ("tb", "report", 1) ("b", "merge", 0) &&
      before rows ("b", "merge", 0) ("ub", "start", 0) &&
      before rows ("ub", "start", 0) ("ta", "report", 1) &&
      before rows ("ta", "report", 1) ("a", "merge", 0)) = some true := by decide +kernel

#print axioms coRead_ranks
#print axioms implementingBridges_cycle
#print axioms implementingBridges_control

end
end PlanWaits
