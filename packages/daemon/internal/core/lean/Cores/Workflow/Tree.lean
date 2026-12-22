import Cores.Workflow.Stepping

/-!
# `Workflow` tree: the exact copy of `internal/core/workflow/tree.go` and `words_tree.go`

`AwaitingChildren`, `TaskHeldForChildren` and `TaskAwaitingChildren` are in `Stepping.lean`, which
`standing` reads them from.
-/

namespace Workflow

def EffectAwaitChildren : EffectKind := "await_children"

def NoticeRetroHeld : String := "retro-held"
def NoticeAwaitingChildren : String := "awaiting-children"

def signOffChildInWorkflow : String := "SIGNOFF_CHILD_IN_WORKFLOW"
def signOffRestingRoot : String := "SIGNOFF_RESTING_ROOT_IN_WORKFLOW"
def signOffChildOpen : String := "SIGNOFF_CHILD_OPEN"

/-- Go's `retroHold`. -/
structure RetroHold where
  code : String
  names : String
  before : String
  deriving DecidableEq, Repr, Inhabited

/-- Go's `slices.Sort` of a `[]string`: Go orders strings by their bytes, and on UTF-8 text that is
the order of their characters, which `compare` reads. -/
def sortStrings (xs : List String) : List String :=
  xs.foldr insert []
where
  insert (x : String) : List String → List String
    | [] => [x]
    | y :: ys => if compare x y == .gt then y :: insert x ys else x :: y :: ys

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

def heldParentRetroStarts : String :=
  "Legion starts its merger and its retro together, or its retro alone on a run that started before this release, " ++
  "by itself once nothing holds it any longer: no issue beneath it is still in the workflow and not in verifying, " ++
  "no root that rests on its approval is still in the workflow, and no Dispatch child of it is open."

def heldBeforeRetro : String := "its retro"
def heldBeforeMerge : String := "its merge and its retro"

def otherProjectChild : String :=
  "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " ++
  "once it has the legion label, and its own architect or a person moves it."

def childrenLeave : String :=
  otherProjectChild ++ " A child you released and a child you did not release leave by the same status write. " ++ endChildRule

def waitingOnChildren : String := "WAITING_ON_CHILDREN"

def retroHoldTexts (code : String) : String × String × Bool :=
  if code == signOffChildInWorkflow then
    ("these issues beneath it are still in the workflow",
      "A parent is accepted only once no issue beneath it is still in the workflow and not in verifying. Run each one to done, or end it.", true)
  else if code == signOffRestingRoot then
    ("these roots that rest on its approval are still in the workflow",
      "The design-gate step of each rests on an approval of %[1]s, so %[1]s is accepted after them. Each is a tree of its own: its own architect, or a person, moves it.", false)
  else
    ("these Dispatch children of it are open",
      "A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. " ++
        otherProjectChild ++ " A child that runs as a tree of its own is moved by its own architect or a person.", true)

/-- What Go's `fmt.Sprintf` makes of the `%[1]s` verbs a hold's text carries, which `retroHeldWords`
splices into its format: the hold texts hold no other verb. -/
def fillFirst (arg : List Char) : List Char → List Char
  | '%' :: '[' :: '1' :: ']' :: 's' :: rest => arg ++ fillFirst arg rest
  | c :: rest => c :: fillFirst arg rest
  | [] => []

/-- Go's `retroHeldWords` (the engine's `retroHeldNotice`, `workflow/retro_hold.go:56-68`): the move that entered the
hold, the pass of the task's last step or, where `movedBack`, a move back out of merging; what the hold holds the parent
before, the issues of the hold, what to do about them, and what starts the retro. -/
def retroHeldWords (parent : String) (hold : RetroHold) (movedBack : Bool) : String := Id.run do
  let (holding, retro, childRules) := retroHoldTexts hold.code
  let entered := if movedBack then s!"{parent} moved back from merging" else s!"{parent} passed its last step"
  let mut words :=
    s!"{entered}, and Legion holds it before {hold.before} while {holding ++ ": " ++ hold.names}. " ++
      String.ofList (fillFirst parent.toList retro.toList) ++ s!" {heldParentRetroStarts}"
  if childRules then
    words := words ++ " " ++ endChildWords
  return words

def stepsPhrase (steps : List String) : String :=
  if steps.length == 0 then ""
  else if steps.length == 1 then steps.headD "" ++ " step"
  else ", ".intercalate (steps.take (steps.length - 1)) ++ " and " ++ steps.getLastD "" ++ " steps"

def restingNames (roots : List RestingRoot) : String :=
  ", ".intercalate (roots.map fun root =>
    let steps := stepsPhrase root.steps
    if steps != "" then s!"{root.key} (its {steps}, in {root.phase})" else s!"{root.key} (in {root.phase})")

def openChildNames («open» : List OpenChild) : String :=
  ", ".intercalate («open».map fun child => s!"{child.key} ({child.status})")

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
  let words :=
    s!"{parent} is in awaiting_children, holding the start of {startNamed t t.«at»}: {cause}. No phase of {parent} starts while Dispatch shows an open child under it: {openChildNames «open»}." ++
      childCycleSentences «open»
  let mut back := ""
  let place := childrenReturnPlace t
  if place != t.«at» then
    back := s!", as {startNamed t place} unless its pull request merged meanwhile (a merge into another issue's branch is no merge of it)"
  return words ++
    s!" The wait ends when no child under {parent} is open: each one released and run until it leaves the workflow, closed, moved to icebox, or moved out from under {parent} to an issue outside its tree or to no parent." ++
    s!" Then {parent} goes back to the start it held by itself{back}, on a task that names each child that merged during the wait; the return asks for no forward merge, and each testing round of {parent} runs on its head merged with the tip of the pull request's base branch." ++
    s!" It holds no admission slot while it waits, and request_backward_move, sign_off and stop_task on it are refused ({waitingOnChildren})." ++
    s!" {childrenLeave}"

/-! ## Holds on a start -/

def heldBefore (t : Task) : String × Bool :=
  let phase := (stepAt t t.«at»).1.phase
  if phase == Retro then (heldBeforeRetro, true)
  else if phase == Merging && !(t.line.any fun step => step.phase == Retro) then (heldBeforeMerge, true)
  else ("", false)

def retroHoldOf (s : State) (t : Task) : RetroHold × Bool :=
  let (before, at_) := heldBefore t
  if !at_ then (default, false)
  else if s.beneath.length > 0 then ({ code := signOffChildInWorkflow, names := ", ".intercalate s.beneath, before }, true)
  else if s.resting.length > 0 then ({ code := signOffRestingRoot, names := restingNames s.resting, before }, true)
  else if s.openChildren.length > 0 then ({ code := signOffChildOpen, names := openChildNames s.openChildren, before }, true)
  else (default, false)

/-- When a planned task has an explicit retro and at least one implementation, the loader gives
the retro the role of the last implementation on that line. The adapter also maps that role's
place-zero row to the retro; neither a non-retro row nor a different role is relabelled.
Go: `TestRetroLineLoadsLastImplementationRole`, `corerun/workflowcore/line_state_test.go`;
`daemon-go-7swk5` passes and `daemon-go-86vzx` fails when the adapter's retro role read is
replaced by `Implementer`. -/
def RetroLineLoaded (t : Task) : Prop :=
  ∀ impl, t.line.reverse.find? (·.implements) = some impl →
    ∀ retro ∈ t.line, retro.phase = Retro → retro.role = impl.role

/-- A pre-merge retro is held at its own line place; a retro beside the merge has no line place. -/
def heldRetroRole (t : Task) : String :=
  let step := (stepAt t t.«at»).1
  if step.phase == Retro && step.role != "" then step.role
  else
    let role := ((t.line.reverse.find? (·.implements)).getD default).role
    if role != "" then role else Implementer

/-- Go's `holdRetro`: `t` held for its children at its retro, which starts nothing: the owner is told the step finished,
and told the hold once for each hold and each run of the retro, in the words of the move that entered the hold, which
`t` carries (`retroHeldMovedBack`, set by `holdsStart` from its move and kept by the settle's later tells). -/
def holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) : Stepping := Id.run do
  let mut st := st
  let mut t := { t with state := TaskHeldForChildren }
  let tells := !t.retroHeldTold.contains hold.code
  if tells then
    t := { t with retroHeldTold := sortStrings (t.retroHeldTold ++ [hold.code]) }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := tellEnded st ended
  if tells then
    st := (emit st { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := st.s.owner, kind := NoticeRetroHeld, task := t.id, place := t.«at», role := heldRetroRole t, phase := Retro,
        why := retroHeldWords st.s.issue hold t.retroHeldMovedBack } }).2
  return st

def childrenHold (st : Stepping) (t : Task) («from» : Phase) : Bool :=
  let s := st.s
  let merged := s.pullRequest.state == PullRequestMerged && !s.pullRequest.mergedIntoIssueBase
  s.openChildren.length > 0 && openChildHolds «from» && openChildHolds (stepAt t t.«at»).1.phase && !merged &&
    s.childrenWait.start == "" && s.tasks.length <= 1

/-- Go's `awaitChildren`: `t`'s start held at its place on the issue's wait on its open children. The wait's reason
names what the held start was for (`heldCause`, the move's notice words first); the await_children effect carries the
move's own `reason` (`Owe.reason`), which the held task names, and that cause (`Notice.why`), which names the record's
wait. -/
def awaitChildren (st : Stepping) (ti : Nat) (t : Task) (movedBack : Bool) (carried : Handoff) (ended : Notice)
    (reason : String := "") : Stepping := Id.run do
  let s := st.s
  let mut st := st
  let step := (stepAt t t.«at»).1
  let «from» := ended.phase
  let cause := heldCause «from» ended.role movedBack ended.why
  let mut children : List String := []
  for child in s.openChildren do
    if !children.contains child.key then
      children := children ++ [child.key]
  let t := { t with state := TaskAwaitingChildren }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := { st with s.childrenWait := { owner := t.id, start := step.phase,
                                      reason := childrenWaitReason s.issue cause s.openChildren, since := st.«at»,
                                      children } }
  st := { st with s.childrenWaitedAt := st.«at» }
  if st.s.runs.any (fun run => !run.beforeWait) then
    st := { st with s.runs := st.s.runs.map fun run => { run with beforeWait := true } }
  st := (emit st { (default : Effect) with
    kind := EffectAwaitChildren
    owe := { (default : Owe) with
      claim := claimOf st.s t t.«at», role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack, report := carried, reason }
    notice := { (default : Notice) with why := cause } }).2
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := s.owner, kind := NoticeAwaitingChildren, task := t.id, place := t.«at», role := Architect, phase := «from»,
      summary := carried.summary, verdict := carried.verdict,
      why := awaitingChildrenWords s.issue t cause s.openChildren } }).2
  return st

/-- Go's `holdsStart`: whether the move that put `t` at its place holds the start there rather than entering it, and
that hold; `reason` is the move's reason and `ended` its notice of the step it ended. -/
def holdsStart (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (ended : Notice)
    (reason : String := "") : Bool × Stepping := Id.run do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (hold, ok) := retroHoldOf st.s t
  if ok then
    return (true, holdRetro st ti { t with retroHeldMovedBack := movedBack } hold ended)
  if childrenHold st t ended.phase then
    return (true, awaitChildren st ti t movedBack carried ended reason)
  let mut st := st
  if (heldBefore t).2 && t.retroHeldTold != [] then
    st := { st with s.tasks := putTask st.s.tasks ti { t with retroHeldTold := [] } }
  return (false, st)

end Workflow
