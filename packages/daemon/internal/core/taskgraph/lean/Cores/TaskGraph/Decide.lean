/-!
# `TaskGraph.Decide`: the copy of `Decide` in `internal/core/taskgraph/decide.go`

Each structure is the Go struct of the same name with its fields in the Go order, the order in which
`Link` reads them. A Go map is the list of its entries. `slotActions` is the body of Go's loop over the
slots: a `continue` is `[]`. Go's action `Return` is `giveBack`, since `return` is a word of Lean.
-/

namespace TaskGraph

inductive ActionKind where
  | selectDefault | launch | release | requestClose | giveBack
deriving DecidableEq, Repr

structure Retry where
  round : String := ""
  findings : List String := []
  ci : List String := []
deriving DecidableEq, Repr

structure Action where
  kind : ActionKind
  task : String := ""
  attempt : String := ""
  retry : Option Retry := none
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

structure FailureRound where
  id : String := ""
  members : List String := []
  failed : List String := []
  reports : List String := []
  released : List String := []
  superseded : Bool := false
deriving DecidableEq, Repr

structure FailureAttempt where
  receipt : String := ""
  decision : String := ""
  selected : String := ""
  current : Bool := false
  delivered : Bool := false
  excused : Bool := false
  returnHeld : Bool := false
  leftHead : Bool := false
  failed : List String := []
  inputsChanged : Bool := false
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
  failureRounds : List FailureRound := []
  failureAttempts : List (String × FailureAttempt) := []
  ciFailures : List (String × List String) := []
deriving DecidableEq, Repr

/-- The facts of an attempt. Go reads the zero value for an attempt that the map does not hold. -/
def attemptOf (issue : Issue) (id : String) : FailureAttempt :=
  (issue.failureAttempts.lookup id).getD {}

def ciFailuresOf (issue : Issue) (id : String) : List String :=
  (issue.ciFailures.lookup id).getD []

/-- The round that Go's loop over the rounds stops at. -/
def roundOf (issue : Issue) (id : String) : Option FailureRound :=
  issue.failureRounds.find? fun round => !round.superseded && round.failed.contains id

def roundMemberSettled (round : FailureRound) (id : String) (attempt : FailureAttempt) : Bool :=
  if attempt.excused then true
  else if round.released.contains id && (attempt.receipt == "" || attempt.decision == "waiting") then
    round.members.contains attempt.selected && !round.released.contains attempt.selected
  else
    attempt.receipt != "" && (attempt.decision != "waiting" || attempt.leftHead) &&
      round.reports.contains attempt.receipt

def memberSettled (issue : Issue) (round : FailureRound) (member : String) : Bool :=
  (issue.failureAttempts.lookup member).any (roundMemberSettled round member)

def findingsOf (issue : Issue) (round : FailureRound) (id : String) : List String :=
  ((round.members.map (attemptOf issue)).filter fun result =>
    result.decision == "fail" && result.failed.contains id &&
      round.reports.contains result.receipt).map (·.receipt)

def insertSorted (s : String) : List String → List String
  | [] => [s]
  | t :: rest => if s ≤ t then s :: t :: rest else t :: insertSorted s rest

def sorted (l : List String) : List String := l.foldr insertSorted []

def decideReturn (issue : Issue) (id : String) : Option Retry :=
  let attempt := attemptOf issue id
  let ci := ciFailuresOf issue id
  if !attempt.current || attempt.delivered || attempt.returnHeld || attempt.inputsChanged ||
      attempt.receipt == "" then none
  else match roundOf issue id with
    | none => none
    | some round =>
      let findings := sorted (findingsOf issue round id).eraseDups
      if ci.isEmpty && !round.members.all (memberSettled issue round) then none
      else if round.id == "" || findings.isEmpty && ci.isEmpty then none
      else some ⟨round.id, findings, ci⟩

def slotActions (issue : Issue) (slot : Slot) : List Action :=
  let own := slot.teamRun != "" && slot.teamRun == issue.teamRun
  let afterClose := issue.closed && (slot.role == "retro" || slot.continueAfterClose)
  let retroWorkerAfterClose := issue.closed && slot.retroWorker
  if slot.key == "" || slot.teamRun != "" && !own then []
  else if slot.cancelled || slot.releasing || issue.stopped ||
      issue.closed && !afterClose && !retroWorkerAfterClose then
    if own then [{ kind := .release, task := slot.key, attempt := slot.attempt }] else []
  else if !(issue.runnable && issue.admitted || afterClose && own) then []
  else match if own then decideReturn issue slot.attempt else none with
    | some retry => [⟨.giveBack, slot.key, slot.attempt, some retry⟩]
    | none =>
      if slot.ready || own && slot.launchReady then
        [{ kind := .launch, task := slot.key, attempt := slot.attempt }]
      else []

def selectedWorkSettled (tasks : List TaskSettlement) (allCancelled : Bool) : Bool :=
  tasks.all (fun task => task.cancelled || task.finished) && (allCancelled || tasks.any (!·.cancelled))

def Decide (issue : Issue) : List Action :=
  if issue.runnable && issue.admitted && !issue.selected && !issue.defaultBlocked then
    [{ kind := .selectDefault }]
  else
    let actions := issue.slots.flatMap (slotActions issue)
    actions ++
      if issue.runnable && issue.selected && !actions.any (·.kind == .giveBack) &&
          selectedWorkSettled issue.selectedWork issue.allTasksCancelled then
        [{ kind := .requestClose }]
      else []

end TaskGraph
