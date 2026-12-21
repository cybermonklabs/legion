import Cores.Workflow.Stepping

/-!
# `Workflow` tree: the exact copy of `internal/core/workflow/tree.go` and `words_tree.go`

`AwaitingChildren` and `TaskAwaitingChildren` are in `Stepping.lean`, which `standing` reads them from.
-/

namespace Workflow

def EffectAwaitChildren : EffectKind := "await_children"

def NoticeAwaitingChildren : String := "awaiting-children"

def signOffChildInWorkflow : String := "SIGNOFF_CHILD_IN_WORKFLOW"
def signOffChildOpen : String := "SIGNOFF_CHILD_OPEN"

def claimOf (s : State) (t : Task) (place : Int64) : String :=
  let (step, _) := stepAt t place
  if step.phase == Retro && t.ownersRetro then s.ownArchitect else step.claim

def openChildHolds (p : Phase) : Bool :=
  p == Planning || p == Implementing || p == Testing || p == Reviewing || p == StepPhase || p == Accepting

def childrenReturnPlace (t : Task) : Int64 := Id.run do
  let p := (stepAt t t.«at»).1.phase
  if !(p == Testing || p == Reviewing || p == StepPhase || p == Accepting) then
    return t.«at»
  let mut implementing : Int64 := -1
  let mut i : Int64 := 0
  for step in t.line.take (stepCount t).toNatClampNeg do
    if step.phase == Implementing then
      implementing := i
      break
    i := i + 1
  if implementing < 0 || t.«at» - 1 <= implementing then
    return t.«at»
  return implementing + 2

/-! ## The words -/

def statusNotTakenYet : String :=
  "A status that you wrote and that the daemon has not taken yet does not count until read_record shows it."

def endChildRule : String :=
  "End a child with your own status write in Dispatch. " ++
  "Write done with a reason when the child's work is done, folded into another issue or no longer needed: " ++
  "dispatch issue-update --issue <KEY> --status done --reason '<why>'. " ++
  "For a fold, name the carrier in the reason: the issue that carries the work. " ++
  "Before the done of a fold, move each issue that is blocked_by the child onto the carrier: " ++
  "dispatch issue blocker add --issue <dependent> --blocked-by <carrier> first, then dispatch issue blocker remove --issue <dependent> --blocked-by <child>. " ++
  "Done starts those issues, and the Referenced by list of dispatch read names each of them as blocks, or as blocked_by in an older dispatch. " ++
  "Before done on a running child, have its worker push the work that the carrier needs. " ++
  "Done stops workers the close does not keep. " ++
  "It keeps the agent and session of a retro it starts or finds open. " ++
  "A merged child's production-check worker is also kept. " ++
  "The pod stays while an agent it keeps still needs it. " ++
  "A move out of the workflow keeps the running turn of any agent it keeps. " ++
  "The daemon tells a kept phase turn that its phase work stops. " ++
  "For a retro's agent, the notice also says the retro follows. " ++
  "Unless the work of the child's open pull request should land, close that pull request with your own App (gh pr close). " ++
  "When it is in the merge queue, first take it out (GraphQL dequeuePullRequest). " ++
  "Do this before done, or at once after a done that you wrote first. " ++
  "Write backlog or icebox only when a person asked for that move, or as the first step of a restart. " ++
  "A restart is backlog, then rerun_child. " ++
  "Say why in a dispatch comment. " ++
  "Write no status on a child that is already done, because a move out of done ends an open production check. " ++
  "After each move, read the child back (dispatch read --issue <KEY>). " ++
  "When the daemon set the move back, write it again."

def endChildWords : String := statusNotTakenYet ++ " " ++ endChildRule

def otherProjectChild : String :=
  "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " ++
  "once it has the legion label, and its own architect or a person moves it."

def childrenLeave : String :=
  otherProjectChild ++ " A child you released and a child you did not release leave by the same status write. " ++ endChildRule

def waitingOnChildren : String := "WAITING_ON_CHILDREN"

def openChildNames («open» : List OpenChild) : String :=
  ", ".intercalate («open».map fun child =>
    if child.status == "" then child.key else s!"{child.key} ({child.status})")

def childCycleSentences («open» : List OpenChild) : String := Id.run do
  let mut sentences := ""
  for child in «open» do
    if child.cycle != "" then
      sentences := sentences ++
        s!" {child.key} is blocked_by {child.cycle}, which stands above it on its own Dispatch parent chain, so neither can start until a person takes that link off."
  return sentences

/-- Go's `heldCause`: what the start a wait holds was for: the reason of the notice the move would have told of the step
it ended (`replaced`: a move back's "moved back to … by the …: …"), as main's engine read it first; else the review that
moved the task, or else the completion of the step it left. -/
def heldCause («from» : Phase) (ended : String) (movedBack : Bool) (replaced : String := "") : String :=
  if replaced != "" then replaced
  else if «from» == Reviewing && movedBack then "a review asked for changes"
  else if «from» == Reviewing then "a review approved the head"
  else s!"the {ended} completed {«from»}"

def childrenWaitReason (parent cause : String) («open» : List OpenChild) : String :=
  s!"{cause}, while these Dispatch children of {parent} were open: {openChildNames «open»}"

def startNamed (t : Task) (place : Int64) : String :=
  let step := (stepAt t place).1
  if step.phase == StepPhase && step.role != "" then s!"the {step.role}'s step" else step.phase

def awaitingChildrenWords (parent : String) (t : Task) (cause : String) («open» : List OpenChild) : String := Id.run do
  if terminalChildPhase (stepAt t t.«at»).1.phase then
    return s!"{parent} is in awaiting_children, holding the start of {startNamed t t.«at»}: {cause}. The default task waits for this included work: {openChildNames «open»}. It starts there once the work finishes. " ++ childrenLeave
  let words :=
    s!"{parent} is in awaiting_children, holding the start of {startNamed t t.«at»}: {cause}. The default task waits for these open children: {openChildNames «open»}." ++
      childCycleSentences «open»
  let mut back := ""
  let place := childrenReturnPlace t
  if place != t.«at» then
    back := s!", as {startNamed t place} unless its pull request merged meanwhile (a merge into another issue's branch is no merge of it)"
  return words ++
    s!" The wait ends when no child under {parent} is open: each one released and run until it leaves the workflow, closed, moved to icebox, or moved out from under {parent} to an issue outside its tree or to no parent." ++
    s!" Then {parent} goes back to the start it held by itself{back}, on a task that names each child that merged during the wait; the return asks for no forward merge, and each testing round of {parent} runs on its head merged with the tip of the pull request's base branch." ++
    s!" It holds no admission slot while it waits. Legion refuses request_backward_move and sign_off ({waitingOnChildren}). The owner can use stop_task to discard the saved default start." ++
    s!" {childrenLeave}"

/-! ## Holds on a start -/

/-- A merge into another issue's branch does not count as the issue's own merge. -/
def mergedToMain (pr : PullRequest) : Bool :=
  pr.state == PullRequestMerged && !pr.mergedIntoIssueBase

def childrenAreTaskInputs (s : State) (ownMerged : Bool := mergedToMain s.pullRequest) : Bool :=
  !s.explicitPlan && !ownMerged

/-- The first hold on the issue's acceptance: included work still in the workflow, then an open child.
Neither holds a task that needs no child inputs. -/
def acceptanceHoldOf (s : State) (ownMerged : Bool := mergedToMain s.pullRequest) : String × String × Bool :=
  if !childrenAreTaskInputs s ownMerged then ("", "", false)
  else if !s.beneath.isEmpty then (signOffChildInWorkflow, ", ".intercalate s.beneath, true)
  else if !s.openChildren.isEmpty then (signOffChildOpen, openChildNames s.openChildren, true)
  else ("", "", false)

/-- The selected task's pull request takes precedence over the issue's own pull request. -/
def ownTaskPullMerged (s : State) (t : Task) : Bool :=
  if t.pullState == "" then mergedToMain s.pullRequest
  else t.pullState == PullRequestMerged && !t.pullMergedIntoIssueBase

def terminalHold (s : State) (t : Task) : Bool :=
  let phase := (stepAt t t.«at»).1.phase
  (phase == Retro || (phase == Merging && !(t.line.any fun step => step.phase == Retro))) &&
    s.childrenWait.start == "" && (acceptanceHoldOf s (ownTaskPullMerged s t)).2.2

def childrenHold (st : Stepping) (t : Task) («from» : Phase) : Bool :=
  let s := st.s
  s.openChildren.length > 0 && openChildHolds «from» && openChildHolds (stepAt t t.«at»).1.phase &&
    childrenAreTaskInputs s (mergedToMain s.pullRequest) && s.childrenWait.start == ""

/-- Go's `awaitChildren`: `t`'s start held at its place on the issue's wait on its open children. The wait's reason
names what the held start was for (`heldCause`, the move's notice words first); the await_children effect carries the
move's own `reason` (`Owe.reason`), which the held task names, and that cause (`Notice.why`), which names the record's
wait. The held start also keeps every report of a group (`Stepping.carry`) the move would start with
(`Owe.groupReports`). -/
def awaitChildren (st : Stepping) (ti : Nat) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String)
    (ended : Notice) («open» : List OpenChild := st.s.openChildren) : Stepping := Id.run do
  let s := st.s
  let mut st := st
  let step := (stepAt t t.«at»).1
  let «from» := ended.phase
  let cause := heldCause «from» ended.role movedBack ended.why
  let mut children : List String := []
  for child in «open» do
    if !children.contains child.key then
      children := children ++ [child.key]
  let t := { t with state := TaskAwaitingChildren }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := { st with s.childrenWait := { owner := t.id, start := step.phase,
                                      reason := childrenWaitReason s.issue cause «open», since := st.«at»,
                                      children } }
  if !terminalChildPhase step.phase then
    st := { st with s.childrenWaitedAt := st.«at» }
    if st.s.runs.any (fun run => !run.beforeWait) then
      st := { st with s.runs := st.s.runs.map fun run => { run with beforeWait := true } }
  st := (emit st { (default : Effect) with
    kind := EffectAwaitChildren
    owe := { (default : Owe) with
      claim := claimOf st.s t t.«at», role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack, report := carried, reason, groupReports := st.carry }
    notice := { (default : Notice) with why := cause } }).2
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := s.owner, kind := NoticeAwaitingChildren, task := t.id, place := t.«at», role := Architect, phase := «from»,
      summary := carried.summary, verdict := carried.verdict,
      why := awaitingChildrenWords s.issue t cause «open» } }).2
  return st

def completionChildren (s : State) : List OpenChild :=
  s.beneath.foldl (fun kids key =>
    if kids.any (fun child => child.key == key) then kids
    else kids ++ [{ (default : OpenChild) with key }]) s.openChildren

/-- Go's `holdsStart` (`tree.go`): whether the move that put `t` at its place holds the start there rather than
entering it, and makes that hold; `carried` and `reason` are the report and the reason the move would start the step
with, and `ended` is the move's notice of the step it ended. -/
def holdsStart (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) :
    Bool × Stepping :=
  let (ti, _) := taskIndex st.s.tasks t.id
  if terminalHold st.s t then
    (true, awaitChildren (tellEnded st ended) ti t movedBack carried reason ended (completionChildren st.s))
  else if childrenHold st t ended.phase then
    (true, awaitChildren st ti t movedBack carried reason ended st.s.openChildren)
  else (false, st)

/-! ## The owner's sign-off (INFRA-6532 S4): the issue's standing, the holds and the refusals' words -/

def AwaitingPerson : Phase := "awaiting_person"

/-- The task's standing for sign-off: passed or done, verifying, stopped (rendered as held), waiting for
children, or the phase at its place. At no place, the issue's own state can make its standing
awaiting_person or done instead of admitted. -/
def taskStandingOf (s : State) (t : Task) : Phase :=
  let base :=
    if t.state == TaskPassed || t.state == TaskDone then Done
    else if t.state == TaskVerifying then Verifying
    else if t.state == TaskStopped then Held
    else if t.state == TaskAwaitingChildren then AwaitingChildren
    else if (stepAt t t.«at»).2 then (stepAt t t.«at»).1.phase
    else Admitted
  if base == Admitted && s.awaitingPerson then AwaitingPerson
  else if base == Admitted && s.ownState == "done" then Done
  else base

/-- Where `p` stands in today's order (`phase.Order`), from 1, a deployment's step at the implementer's place, and 0
for any other phase (the engine's `orderRank`, `workflow/line.go:449-454`). -/
def orderRank (p : Phase) : Nat :=
  let p := if p == StepPhase then Implementing else p
  if p == Planning then 1 else if p == Implementing then 2 else if p == Testing then 3
  else if p == Reviewing then 4 else if p == Accepting then 5 else if p == Retro then 6
  else if p == Merging then 7 else 0

/-- The engine's `tasksPhaseBesides` (`workflow/line.go:409-443`) over the core's tasks, the task at index `besides`
left out: the phase of the running task whose phase comes first in today's order, the first in task order of two;
else held where a task is held; else admitted where a task waits (a running task at no place of its line, as the
loader presents a task that waits for its needs); else done; and whether a task it reads runs. -/
def tasksPhaseBesides (tasks : List Task) (besides : Option Nat) : Phase × Bool := Id.run do
  let mut running : Option (Nat × Phase) := none
  let mut holding := false
  let mut waits := false
  let mut i := 0
  for t in tasks do
    if besides != some i then
      if t.state == TaskPassed || t.state == TaskDone || t.state == TaskVerifying then
        pure ()
      else if t.state == TaskRunning && (stepAt t t.«at»).2 then
        let p := (stepAt t t.«at»).1.phase
        if running.all (fun r => orderRank p < r.1) then
          running := some (orderRank p, p)
      else if t.state == TaskStopped then
        holding := true
      else
        waits := true
    i := i + 1
  match running with
  | some r => return (r.2, true)
  | none => return (if holding then Held else if waits then Admitted else Done, false)

/-- Where the issue stands, the one function the engine writes the issue's phase by (`derivedStanding`,
`workflow/scope.go:1179-1196`), over the core's tasks and the issue's own states: where the issue's wait on its open
children holds a task's start, where its other tasks' work puts it while one of them runs, else awaiting_children;
otherwise where its tasks put it, awaiting_person over admitted where its root waits on a person, verifying over
admitted or done where its own state is verifying, done over admitted where its own state is done. -/
def issueStanding (s : State) : Phase :=
  match s.tasks.findIdx? (·.state == TaskAwaitingChildren) with
  | some owner =>
    let (p, runs) := tasksPhaseBesides s.tasks (some owner)
    if runs then p else AwaitingChildren
  | none =>
    let (p, _) := tasksPhaseBesides s.tasks none
    if p == Admitted && s.awaitingPerson then AwaitingPerson
    else if (p == Admitted || p == Done) && s.ownState == "verifying" then Verifying
    else if p == Admitted && s.ownState == "done" then Done
    else p


def ownTreeChildMover : String := "A child that runs as a tree of its own is moved by its own architect or a person."

/-- The engine's `endChildrenFirst` (`workflow/engine.go:3514-3516`). -/
def endChildrenFirst (hold : String) : String :=
  endChildWords ++ " When a child can neither finish nor take one of these moves, ask the person. Hold the " ++ hold ++
    " until they answer."

/-- Refusing sign-off leaves an already-running acceptance in place. -/
def signOffHoldWords (code issue names : String) : String :=
  if code == signOffChildInWorkflow then
    s!"{issue} is not accepted while these issues beneath it are still in the workflow: {names}. The default task waits for their included work. Sign off again once that work finishes. " ++
      endChildrenFirst "acceptance"
  else
    s!"{issue} is not accepted while these Dispatch children of it are open: {names}. The default task waits for those children. Sign off again once they finish. " ++
      otherProjectChild ++ " " ++ ownTreeChildMover ++ " " ++ endChildrenFirst "acceptance"

/-- Where the return out of awaiting_children takes the start `t` holds (the engine's `goesBack`,
`workflow/awaiting_children.go:1357-1362`). -/
def goesBackWords (t : Task) : String :=
  let back := childrenReturnPlace t
  if back != t.«at» then
    s!"goes back to {startNamed t back} by itself, or to {startNamed t t.«at»}, the start it holds, if its pull request merged during the wait (a merge into another issue's branch is no merge of it)"
  else s!"goes back to {startNamed t t.«at»}, the start it holds, by itself"

/-- The sign-off's WAITING_ON_CHILDREN refusal to the architect, `t` the task whose start the wait holds (the
engine's `waitingRefusal`, `workflow/awaiting_children.go:1211-1235`). -/
def signOffWaitingWords (issue : String) (t : Task) («open» : List OpenChild) : String :=
  if «open».isEmpty then
    s!"{issue} waits in awaiting_children, holding the start of {startNamed t t.«at»}, and no Dispatch child of it is open now: at the next admission pass it {goesBackWords t}. It stands in no phase that sign_off acts on, so this sign_off changed nothing"
  else
    s!"{issue} waits in awaiting_children on these open Dispatch children of it: {openChildNames «open»}. It stands in no phase that sign_off acts on, so this sign_off changed nothing; once no child under it is open, {issue} {goesBackWords t}. Act on the children: release one that should run, or move one out from under {issue} to an issue outside its tree or to no parent. " ++
      otherProjectChild ++ " " ++ endChildWords

/-- The engine's `intake.TaskRequired` (`intake/facts.go:3456-3459`). -/
def taskRequiredWords (issue : String) (tasks : List String) (at_ : Phase) : String :=
  s!"tasks {", ".intercalate tasks} of {issue} each stand at {at_}: name the task with task."

/-- The engine's `intake.TaskNotAtPhase` (`intake/facts.go:3464-3471`), `stands` "" for a task the plan does not
hold. -/
def taskNotAtPhaseWords (issue task stands : String) (at_ : Phase) : String :=
  if stands == "" then s!"the plan of {issue} holds no task {task}, so it stands at no {at_}."
  else s!"task {task} of {issue} stands at {stands}, not at {at_}."

/-- The engine's `intake.TaskOfNoPlan` (`intake/facts.go:3477-3480`). -/
def taskOfNoPlanWords (issue task : String) : String :=
  s!"{issue} has no plan of tasks in Legion's record, so it has no task {task}; a call that names no task acts on {issue} itself. This call changed nothing."

/-- The engine's SIGNOFF_OUTSIDE_ACCEPTING words (`workflow/engine.go:3949`). -/
def signOffOutsideWords (issue : String) (p : Phase) : String :=
  s!"{issue} is in phase {p}, not accepting; this sign-off changed nothing"

end Workflow
