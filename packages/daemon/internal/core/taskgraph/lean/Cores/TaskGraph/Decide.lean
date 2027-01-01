/-!
# `TaskGraph.Decide`: the copy of `Decide` in `internal/core/taskgraph/decide.go`

Each structure is the Go struct of the same name with its fields in the Go order, the order in which
`Link` reads them. `slotActions` is the body of Go's loop over the slots: a `continue` is `[]`.
-/

namespace TaskGraph

inductive ActionKind where
  | selectDefault | launch | release | requestClose
deriving DecidableEq, Repr

structure Action where
  kind : ActionKind
  task : String := ""
  attempt : String := ""
deriving DecidableEq, Repr

structure TaskSettlement where
  finished : Bool := false
  cancelled : Bool := false
deriving DecidableEq, Repr

structure Slot where
  key : String := ""
  role : String := ""
  teamRun : String := ""
  attempt : String := ""
  ready : Bool := false
  launchReady : Bool := false
  cancelled : Bool := false
  releasing : Bool := false
  continueAfterClose : Bool := false
  retroWorker : Bool := false
deriving DecidableEq, Repr

structure Issue where
  runnable : Bool := false
  stopped : Bool := false
  closed : Bool := false
  admitted : Bool := false
  selected : Bool := false
  defaultBlocked : Bool := false
  teamRun : String := ""
  slots : List Slot := []
  selectedWork : List TaskSettlement := []
  allTasksCancelled : Bool := false
deriving DecidableEq, Repr

def slotActions (issue : Issue) (slot : Slot) : List Action :=
  let own := slot.teamRun != "" && slot.teamRun == issue.teamRun
  let afterClose := issue.closed && (slot.role == "retro" || slot.continueAfterClose)
  let retroWorkerAfterClose := issue.closed && slot.retroWorker
  if slot.key == "" || slot.teamRun != "" && !own then []
  else if slot.cancelled || slot.releasing || issue.stopped ||
      issue.closed && !afterClose && !retroWorkerAfterClose then
    if own then [⟨.release, slot.key, slot.attempt⟩] else []
  else if !(issue.runnable && issue.admitted || afterClose && own) then []
  else if slot.ready || own && slot.launchReady then [⟨.launch, slot.key, slot.attempt⟩]
  else []

def selectedWorkFinished (tasks : List TaskSettlement) : Bool :=
  tasks.all (fun task => task.cancelled || task.finished) && tasks.any (!·.cancelled)

def Decide (issue : Issue) : List Action :=
  if issue.runnable && issue.admitted && !issue.selected && !issue.defaultBlocked then
    [{ kind := .selectDefault }]
  else
    issue.slots.flatMap (slotActions issue) ++
      if issue.runnable && issue.selected &&
          (issue.allTasksCancelled || selectedWorkFinished issue.selectedWork) then
        [{ kind := .requestClose }]
      else []

end TaskGraph
