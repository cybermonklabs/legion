import Cores.Workflow.Techread
import Cores.Workflow.Tree
import Cores.Workflow.Merger
import Cores.Workflow.RequestWords

/-!
# `Workflow.step`: the functions of the workflow core that move a task

The rest of `internal/core/workflow/step.go`, and the functions of `attest.go` (`returnAttested`,
`settleAttestations`), `review.go` (`settleRound`) and `held.go` (`pullRequestEvent`) that move a
task: each calls `enter`, `moveOn` or `returnWork`, which call into every group, so their copies come
after every group's module. `Stepping.lean` holds the rest of `step.go` and states the copy's rules.
-/

namespace Workflow

structure AgentIdentity where
  planned : String
  claim : String
  deriving Inhabited

def agentOfStep (step : LineStep) (claim : String) : AgentIdentity :=
  { planned := step.agent, claim := if step.claimAgent == "" then claim else step.claimAgent }

def agentsMatch (a b : AgentIdentity) : Bool :=
  a.planned != "" && a.planned == b.planned || a.claim != "" && a.claim == b.claim

/-- The agent a start of `t`'s step at `t`'s place runs under (the engine's `agentBusyFor`,
`workflow/effects.go:951-958`): the plan's names, but the claim agent of the task's own running step at that place
where the record holds one. A run admitted before the upgrade that moved a cross-role step onto its own role's claim
(`record/record_running.go:186-193`, `StepRunClaim`) keeps the agent-named claim it was stored with, so the two names
can differ until that run ends; the busy read must use the one the claim actually runs as. -/
def startIdentity (s : State) (t : Task) (step : LineStep) (claim : String) : AgentIdentity :=
  let a := agentOfStep step claim
  if !s.runningAgentsKnown then a
  else match s.runningAgents.find? (fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") with
    | some o => { a with claim := o.claimAgent }
    | none => a

def agentRunning (s : State) (except : String) (identity : AgentIdentity) : Bool := Id.run do
  if s.runningAgentsKnown then
    for running in s.runningAgents do
      if running.task != except && !running.childrenHeld &&
          agentsMatch identity { planned := running.agent, claim := running.claimAgent } then
        return true
    return false
  for task in s.tasks do
    let mut place := task.«at»
    let mut step := (stepAt task place).1
    let mut ok := (stepAt task place).2
    if ok && task.state == TaskHeldForChildren && step.phase == Merging && !task.ownersRetro then
      place := lastImplementation task
      let next := stepAt task place
      step := next.1
      ok := next.2
    if !ok || task.id == except || (task.state != TaskRunning && task.state != TaskHeld &&
        task.state != TaskHeldForChildren) || task.wait != "" || task.agentHeldByChildren ||
        step.owner || step.phase == Merging then
      continue
    if agentsMatch identity (agentOfStep step (claimOf s task place)) then
      return true
  return false

/-- Go's `rememberRunningAgent` (`agent_wait.go`): the task occupies the agent its step runs as at its place. The
claim agent it records is the one the start runs as (`startIdentity`), so a run stored under an agent-named claim
keeps that name in the snapshot the step leaves, as the record's own next read gives it. -/
def rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) : Stepping :=
  if !st.s.runningAgentsKnown || t.id == "" || claim == "" || step.owner || step.phase == Merging then st
  else
    let a := startIdentity st.s t step claim
    let occupant : AgentOccupant :=
      { task := t.id, place := t.«at», agent := a.planned, claimAgent := a.claim, childrenHeld := false }
    { st with s.runningAgents := put st.s.runningAgents occupant fun a b => compare a.task b.task }

def rememberHeldRetroAgent (st : Stepping) (task : String) : Stepping := Id.run do
  if !st.s.runningAgentsKnown then return st
  let (i, ok) := taskIndex st.s.tasks task
  if !ok then return st
  let t := st.s.tasks.getD i default
  if t.state != TaskHeldForChildren || t.ownersRetro then return st
  let place := lastImplementation t
  let (step, ok) := stepAt t place
  if ok then return rememberRunningAgent st t step (claimOf st.s t place)
  return st

def agentWaitSubject (issue : String) (w : AgentWaiter) : String :=
  s!"{issue}/{w.task}/{w.place}/{w.role}/agent-wait"

/-- S3 (LEGION, 2026-12-17 23:31Z, point 3): `t` stands at its merge and holds the start of its first stale step at
`place`, keyed to that place: `t` itself waits for nothing. -/
def rerunWaits (t : Task) (place : Int64) : Bool :=
  t.state == TaskRunning && t.wait == "" && (stepAt t t.«at»).1.phase == Merging && t.reruns.head? == some place

def invalidAgentWait (s : State) (w : AgentWaiter) : Core.Withdrawal := Id.run do
  if w.generation != s.generation then return Core.RunEnd
  let (ti, ok) := taskIndex s.tasks w.task
  if !ok then return Core.TaskWithdrawn
  let t := s.tasks.getD ti default
  if !(t.wait == WaitAgent && t.«at» == w.place || rerunWaits t w.place) then return Core.EntrySuperseded
  if t.state != TaskRunning && t.state != TaskAwaitingChildren && t.state != TaskHeldForChildren &&
      t.state != TaskHeld then return Core.EntrySuperseded
  let (step, ok) := stepAt t w.place
  if !ok || step.role != w.role || claimOf s t w.place != w.claim then return Core.NoLongerWanted
  if w.episode != 0 then
    let agent := agentOfStep step w.claim
    if w.agent != agent.planned || w.claimAgent != agent.claim || w.start.task != w.task ||
        w.start.place != w.place || w.start.role != w.role || w.start.claim != w.claim ||
        w.start.phase != step.phase then return Core.NoLongerWanted
  return ""

def removeAgentWait (st : Stepping) (i : Nat) : Stepping :=
  { st with s.agentWaiters := st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1) }

def mootAgentWait (st : Stepping) (i : Nat) (by_ : Core.Withdrawal) : Stepping :=
  let w := st.s.agentWaiters.getD i default
  let moot : Core.Moot := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode, by_ }
  let st := (emit st { (default : Effect) with kind := EffectMoot, moot }).2
  removeAgentWait st i

/-- Go's `withdrawAgentWaits`: each held start `which` names is withdrawn as a task's held starts are: one loaded with no
episode names no open start and is removed with no moot; one of an earlier generation is mooted as its run's end
(`Core.RunEnd`); any other is mooted by `by_`. -/
def withdrawAgentWaits (st : Stepping) (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) : Stepping := Id.run do
  let mut st := st
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    if !which w then i := i + 1
    else if w.episode == 0 then st := removeAgentWait st i
    else st := mootAgentWait st i (if w.generation != st.s.generation then Core.RunEnd else by_)
  return st

def mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) : Stepping :=
  withdrawAgentWaits st (fun w => w.task == task) by_

/-- Go's `waitAgent`: `start` names the start's Claim, MovedBack, Report, Reason, Failed and Fresh; `since` is the
wait's Since. -/
def waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : Stepping := Id.run do
  let mut st := mootAgentTask st t.id Core.EntrySuperseded
  let claim := start.claim
  let o : Owe := { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, movedBack := start.movedBack,
    report := start.report, reason := start.reason, failed := start.failed, fresh := start.fresh }
  let a := agentOfStep step claim
  let identity : AgentWaitIdentity :=
    { generation := st.s.generation, since, agent := a.planned, claimAgent := a.claim }
  let (id, next) := emit st { (default : Effect) with kind := EffectAwaitAgent, owe := o, agentWait := identity }
  st := next
  let w : AgentWaiter := { generation := identity.generation, task := t.id, place := t.«at», role := step.role,
                           claim, agent := identity.agent, claimAgent := identity.claimAgent,
                           since := identity.since, episode := id, childrenHeld := false, start := o }
  st := { st with s.agentWaiters := put st.s.agentWaiters w fun a b =>
    (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode) }
  let (ti, _) := taskIndex st.s.tasks t.id
  st := { st with s.tasks := putTask st.s.tasks ti { t with wait := WaitAgent } }
  let opened : Core.Open := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := id,
                              owner := st.s.owner, workLimit := Core.StartBound, «until» := 0 }
  return (emit st { (default : Effect) with kind := EffectOpen, «open» := opened }).2

def setAgentWaitFailure (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) : Stepping := Id.run do
  let mut i := 0
  for w in st.s.agentWaiters do
    if w.episode == episode then
      return { st with s.agentWaiters := st.s.agentWaiters.set i { w with start.failed := failed } }
    i := i + 1
  return st

/-- Go's `agentWaitReady` (`agent_wait.go`): the held start at `index` may start. The agent it reads is the one its
start runs under now (`startIdentity`), not the names the wait recorded: the stored claim of the task's own open run
is what the busy read held it against, and what it will run as. An earlier waiter is read by the names it recorded,
as the record holds them. -/
def agentWaitReady (s : State) (index : Nat) : Bool := Id.run do
  let w := s.agentWaiters.getD index default
  let (ti, ok) := taskIndex s.tasks w.task
  if !ok || (s.tasks.getD ti default).state != TaskRunning || w.childrenHeld ||
      (s.tasks.getD ti default).agentHeldByChildren then return false
  let t := s.tasks.getD ti default
  let (step, found) := stepAt t w.place
  let identity : AgentIdentity :=
    if found then startIdentity s t step w.claim else { planned := w.agent, claim := w.claimAgent }
  if agentRunning s w.task identity then return false
  for earlier in s.agentWaiters.take index do
    if earlier.generation != s.generation || earlier.childrenHeld || invalidAgentWait s earlier != "" then continue
    let (ti, ok) := taskIndex s.tasks earlier.task
    if ok && (s.tasks.getD ti default).state == TaskRunning && !(s.tasks.getD ti default).agentHeldByChildren &&
        agentsMatch identity { planned := earlier.agent, claim := earlier.claimAgent } then return false
  return true

/-- Go's `agentBusy` (`step.go`) under the agent `identity`: the step of `t` at its place waits for that agent
rather than starts, because a claim of it works another task's step, or another task's wait for it stands already.
It reads the one step at the task's place, which is the whole rule under the input contract that no plan the daemon
registers runs two steps together (README, "The input's contracts": `plan.Refusals` refuses every join,
<<<<<<< HEAD
`plan/validate_steps.go:138-142`). The engine's own read covers each step of a join (`stepAgentsForStart`,
||||||| merged common ancestors
`plan/validate_steps.go:280-284`). The engine's own read covers each step of a join (`stepAgentsForStart`,
=======
`stepReasons`, cause `joinOff`). The engine's own read covers each step of a join (`stepAgentsForStart`,
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
`workflow/effects.go:1134-1148`), and the pull request that turns joins back on gives `LineStep` a `Together` and
`Task` a `JoinReported` for this read first. -/
def agentBusyUnder (s : State) (t : Task) (step : LineStep) (claim : String) (identity : AgentIdentity) :
    Bool := Id.run do
  if t.id == "" || claim == "" || step.phase == Merging || step.owner then
    return false
  if agentRunning s t.id identity then return true
  if s.runningAgentsKnown then
    for w in s.agentWaiters do
      if w.task != t.id && w.generation == s.generation && !w.childrenHeld &&
          invalidAgentWait s w == "" && agentsMatch identity { planned := w.agent, claim := w.claimAgent } then
        return true
    return false
  for u in s.tasks do
    let (other, ok) := stepAt u u.«at»
    if u.id != t.id && ok && u.state == TaskRunning && u.wait == WaitAgent && !u.agentHeldByChildren &&
        agentsMatch identity (agentOfStep other (claimOf s u u.«at»)) then return true
  return false

/-- The busy read of a move's own entry, under the agents the line gives the step: `enter` forgets the task's
running agent before it asks (`forgetRunningAgent`), so no stored claim of its own stands to read. -/
def agentBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Bool :=
  agentBusyUnder s t step claim (agentOfStep step claim)

/-- The busy read of a start the engine hands the core: under the agent that start runs as (`startIdentity`), the
stored claim of the task's own open run at that place where the record holds one. -/
def startBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Bool :=
  agentBusyUnder s t step claim (startIdentity s t step claim)

/-- Go's `takesMergeAtMove`: the move of `t` into its merge takes the merge already made: `t`'s own pull request merged
to main (`onMainByOwnPullRequest`, so the merge taken is `t`'s own, which `take_merge` names) and no link holds the
issue's close. LEGION's decision of 2026-12-18 01:51Z (INFRA-3570, on INFRA-6532's 7a(2) finding, planted in
`Faults/MergeTakenOffMain.lean`): the move into a merge decides from the moving task's own pull request, never from the
pull request the loader gives the state, which is the pull request of the task the event names (`load.go`'s
`subjectOf`) and not of a task another task's event moves (the settle's `moveOn`, `settleAttestations`). -/
def takesMergeAtMove (s : State) (t : Task) : Bool :=
  onMainByOwnPullRequest t && !s.closeHeld

/-- A replacement must be bound to the task's merge before the core takes it. -/
def replacedAtMerge (t : Task) : Bool :=
  standing t == Merging && t.mergePull != 0 && t.pullNumber != 0 && t.pullNumber != t.mergePull &&
    (t.pullState == PullRequestOpen || onMainByOwnPullRequest t)

def takesMergeNow (s : State) (t : Task) : Bool :=
  takesMergeAtMove s t && t.reruns.isEmpty && !replacedAtMerge t

def bindMergePull (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.mergePull != 0 || t.pullNumber == 0 || t.pullState != PullRequestOpen || standing t != Merging then st
  else { st with s.tasks := putTask st.s.tasks ti
    { t with mergePull := t.pullNumber, mergePullHead := t.pullHead } }

def takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) : Stepping := Id.run do
  let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
  let (ti, _) := taskIndex st.s.tasks t.id
  let mut st := { st with s.mergerOwed := ran && entry.given,
                          s.tasks := putTask st.s.tasks ti { t with state := TaskVerifying } }
  st := tellEnded st ended
  return (emit st { (default : Effect) with
    kind := EffectTakeMerge
    step := { (default : StepRecord) with task := t.id, place := t.«at», role := step.role, claim }
    merge := { repo := t.pullRepo, number := t.pullNumber } }).2

/-- Go's `enterReady`. `fresh` is the Fresh of the held start a release owes (`agentAvailable`, `awaitAgent`): a start
held fresh is owed fresh; every move's own entry passes false. -/
def enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (movedBack : Bool)
    (carried : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (fresh : Bool := false) : Stepping := Id.run do
  let mut st := st
  if !fromAgent then
    st := mootAgentTask st t.id Core.EntrySuperseded
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  if step.phase == Merging && takesMergeNow st.s t then
    return takeMerge st t step claim ended
  if step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase then
    return tellEnded st ended
  let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
  st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role,
                                                                    claim, entry, movedBack, given := true } }
  if step.role == Reviewer then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  st := owe st EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack, report := carried,
    reason, failed, fromAgentWait := fromAgent, fresh }
  st := rememberRunningAgent st t step claim
  st := tellEnded st ended
  if step.phase == Merging && onMainByOwnPullRequest t then
    st := (emit st { (default : Effect) with
      kind := EffectTellCloseHolds
      merge := { repo := t.pullRepo, number := t.pullNumber } }).2
  return st

/-! ## S3: the steps that run again in place at the merge, and what the merger is told -/

/-- The places of `t`'s line, from `p` on, whose step `keep` takes, in line order. -/
def placesFrom (keep : LineStep → Bool) : List LineStep → Int64 → List Int64
  | [], _ => []
  | step :: rest, p => if keep step then p :: placesFrom keep rest (p + 1) else placesFrom keep rest (p + 1)

/-- The place of `t`'s merge, 0 where its line holds none. -/
def mergePlace (t : Task) : Int64 :=
  (placesFrom (fun step => step.phase == Merging) t.line 1).headD 0

def typedStaleStep (step : LineStep) (testing : Bool) : Bool :=
  !step.owner && step.phase != Accepting &&
    (step.phase == Reviewing || step.type == TypeReview || testing && (step.phase == Testing || step.type == TypeTesting))

/-- The steps of `t`'s line, before its merge, selected by type: the steps of the type review, the owner's acceptance
aside, and with `testing` the steps of the type testing too. -/
def typedStalePlaces (t : Task) (testing : Bool) : List Int64 :=
  placesFrom (typedStaleStep · testing) t.line 1 |>.filter (· < mergePlace t)

/-- The places before `t`'s merge whose current pass at the head the merge waits for on a plan whose tasks attest: the
approval's own step, the reviewer's (`rolePlace t Reviewer`: the merger merges only on a standing approval, A8, and only
that step's run gives it again, `reviewOn` at `reviewRerun`), and each step place at which the gate reads attested
inputs (`isStepPlace`, `attestedInputs` non-empty; `attesterCovered`), with `testing` off only the steps of the type
review. -/
def gateStalePlaces (s : State) (t : Task) (testing : Bool) : List Int64 :=
  (placesFrom (fun _ => true) t.line 1).filter fun p =>
    p < mergePlace t && isStepPlace t p &&
      (p == rolePlace t Reviewer || !(attestedInputs s t p).isEmpty && (testing || (stepAt t p).1.type == TypeReview))

/-- The steps of `t` before its merge whose pass a reset of the approval makes stale and that run again in place there
(INFRA-3570 R13, R24; LEGION's Q3, a dismissal and a change of base: "The review step runs again in place"; Q1, the
approver's own commit; with `testing`, Q9: "A non-forward commit at the merge reruns the tester and reviewer in place").

They are exactly the steps whose current pass at the head the merge waits for, so the two rules cannot drift (LEGION
2026-12-18 18:37Z: "exactly those whose current pass at the head the merge's gate waits for"; 18:41Z: keep the plan
reviews the gate counts; Main applied both, as one definition):
- on a plan whose tasks attest (`s.attests`), the approval's own step and the gate's own places (`gateStalePlaces`).
  The merge waits for both: the approval (A8; without the reviewer's run again it never stands again, a stall that
  `S3Sheet.GateTie` found, where the reviewer's step reads no attested inputs, being before the last
  implementation step or of another type) and the gate. A planner-role review the gate counts is among them: R24 says a
  step of type testing or review attests, and a plan step runs at its role's phase (Go `plan/plan.go:664-668`), so a
  planner-role review attests (Go `record/attestations.go:18-19`; `attestedInputs`, `Attest.lean:118-125`), and the gate
  waits for its current pass (`attesterCovered`, `Attest.lean:650-661`, read by `mergeAttested`). A narrower selection
  leaves the merge waiting on a stale step that never runs again; a broader one runs again a step the merge never waits
  for (a tester before the last implementation step);
- on a plan without attestations the merge's gate is the approval itself (A8), so the steps it waits for are the review
  steps and, on a non-forward commit, the testers (`typedStalePlaces`). `attestedInputs` reads nothing there, so the
  gate's places would owe no rerun and the merger would hold for ever at an approval that reads no. -/
def stalePlaces (s : State) (t : Task) (testing : Bool) : List Int64 :=
  if s.attests then gateStalePlaces s t testing else typedStalePlaces t testing

/-- `t`'s reruns joined with `stale`, each place once, in line order. -/
def joinReruns (t : Task) (stale : List Int64) : List Int64 :=
  placesFrom (fun _ => true) t.line 1 |>.filter fun p => t.reruns.contains p || stale.contains p

/-- The stale-step instruction matches `core/workflow/words_review.go:35–37`. -/
def rerunWords (t : Task) (why : String) : String :=
  s!"Task {t.id} waits at its merge: {why}. Your step's pass went stale. Run the step again at the task's head; " ++
  "the merger can merge once the stale steps pass again."

/-- S3 (point 3): the held start of a stale step whose agent is busy, keyed to the step's own place (`view` is the task
as it stood there): its row entered, its owed start withdrawn, and its wait. -/
def holdRerun (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) : Stepping :=
  let entered := enteredRow st.s view step
  let st1 := if entered.2 then { st with s.rows := putRow st.s.rows entered.1 } else st
  let st1 := mootOwed st1 (fun o => o.task == view.id && o.place == view.«at» && o.role == step.role)
    Core.EntrySuperseded
  waitAgent st1 view step { (default : Owe) with claim, reason } st1.«at»

/-- S3 (points 1-3): the start of a stale step at its own place: the entry of a move's (`enterReady`), or its held
start where its agent is busy (`holdRerun`). -/
def rerunStart (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) : Stepping :=
  if agentBusy st.s view step claim then holdRerun st view step claim reason
  else enterReady st view step claim false default reason default false default

/-- S3 (LEGION, 2026-12-17 23:31Z, points 1-3): the first stale step of the task at `ti` runs again in place while the
task stands at its merge (`rerunStart`, on the task as it stood at that place). The task itself stays at its merge and
waits for nothing: every task is kept as it stood. The task's running agent is forgotten first, as a move's entry
forgets it (`enter`): a rerun before this one ended, or this start replaces one that has not run, and the start
remembers its own agent (`enterReady`) or holds for it, as the record reads the task then (the loader's rerun
occupant). -/
def oweRerun (st : Stepping) (ti : Nat) (why : String) : Stepping :=
  let t := st.s.tasks.getD ti default
  match t.reruns.head? with
  | none => st
  | some place =>
    if (stepAt t place).2 && standing t == Merging then
      { rerunStart (forgetRunningAgent st t.id) { t with «at» := place } (stepAt t place).1 (claimOf st.s t place)
          (rerunWords t why) with s.tasks := st.s.tasks }
    else st

def approvalRerunUnavailable : String := "no reviewer step can run again before this merge"
def missingPriorApproval : String := "no recorded approval names the prior head"

/-- Give the exact hold reason when no reviewer can run; otherwise explain how to regain approval. -/
def holdWhy (pr : PullRequest) (t : Task) : String :=
  if rolePlace t Reviewer != 0 && !pr.approval.yes then
    if pr.resetWhy == approvalRerunUnavailable then pr.resetWhy else
      let why := if pr.resetWhy == "" then "" else s!" ({pr.resetWhy})"
      s!"its approval reads no{why}; a review that approves the head sets it to yes"
  else if !t.reruns.isEmpty then "a step whose pass went stale runs again"
  else s!"the approval reads yes at head {pr.head}"

/-- Go's `rerunDelivered` (`core/workflow/approval.go:340-357` at CoreDeletions-2's c4ff4dda): the start of `t`'s step at
`place` was delivered: the run of that step's role there of the highest entry stands, `s` owes no start of that step at
that entry or a later one, and no start of `t` waits for its agent at that place (a held start raises no entry, so the
highest run is an earlier one). An owe of a later entry is a start owed after that run (a new commit's), which no run
has taken yet: the run before it is not the place's start (Go c4ff4dda, `approval.go:354`: `o.Entry >= run.Entry`). -/
def rerunDelivered (s : State) (t : Task) (place : Int64) : Bool :=
  let (step, ok) := stepAt t place
  if !ok || s.agentWaiters.any (fun w => w.task == t.id && w.place == place) then false
  else
    let (run, ran) := entryRun s.runs t.id place step.role
    ran && run.given &&
      !s.owed.any (fun o => o.task == t.id && o.place == place && o.role == step.role && decide (run.entry ≤ o.entry))

/-- Go's `supersedeReruns`: the starts of `t`'s reruns that have not run are withdrawn as superseded by a reset
(`core.EntrySuperseded`): each start owed at a rerun place, and each start held for its agent at a rerun place off the
task's own (`rerunWaits`), through the withdrawal a task's held starts take (`withdrawAgentWaits`). A run already
delivered is not withdrawn here: at the first place of the joined reruns `rerunAgain` decides whether it stands, and a
report of one at a later place is judged by the existing rules (not current: rule 10, spent, moving no decision; Main's
ruling of 2026-12-20 07:2xZ). -/
def supersedeReruns (st : Stepping) (t : Task) : Stepping := Id.run do
  let mut st := st
  for place in t.reruns do
    let (step, ok) := stepAt t place
    if ok then
      st := mootOwed st (fun o => o.task == t.id && o.place == place && o.role == step.role) Core.EntrySuperseded
  return withdrawAgentWaits st (fun w => w.task == t.id && t.reruns.contains w.place && w.place != t.«at»)
    Core.EntrySuperseded

/-- Replace stale starts, except that a delivered first run may stand when its head did not change. -/
def rerunAgain (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  let st := bindMergePull st ti
  let before := st.s.tasks.getD ti default
  let joined := joinReruns before stale
  let delivered := match joined.head? with
    | none => false
    | some first => before.reruns.contains first && rerunDelivered st.s before first
  let st := supersedeReruns st before
  let st := { st with s.tasks := putTask st.s.tasks ti
    { before with reruns := joined, rerunWhy := if joined.isEmpty then "" else why } }
  if newCommit || !delivered then oweRerun st ti why else st

def legacyReviewPlace (t : Task) (merge : Int64) : Int64 × Bool :=
  let place := rolePlace t Reviewer
  if !isStepPlace t place || place >= t.«at» then (0, false)
  else (place, place < merge && typedStaleStep (stepAt t place).1 false)

def markApprovalRerunUnavailable (st : Stepping) : Stepping :=
  if st.s.pullRequest.resetWhy == approvalRerunUnavailable then st
  else { st with s.pullRequest.resetWhy := approvalRerunUnavailable, s.pullRequest.mergerTold := "" }

/-- An older record can recover approval at a forward merge only from an approving completion at the prior head. -/
def carryLegacyApproval (st : Stepping) (ti : Nat) (fromHead : String) (discarded : Bool := false) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if pr.task != t.id || pr.state != PullRequestOpen || pr.approval.yes then
    return st
  let atMerge := standing t == Merging
  let merge := mergePlace t
  let (place, eligible) := legacyReviewPlace t merge
  if place == 0 || !atMerge && (!discarded || t.«at» >= merge) then
    return st
  if !eligible then
    return markApprovalRerunUnavailable st
  if !discarded && (pr.resetWhy != "" || !t.reruns.isEmpty) then
    return st
  if completionApproves (rowAt st.s.rows t.id place Reviewer) fromHead then
    return { st with s.pullRequest.approval := { yes := true, head := fromHead } }
  if t.reruns.contains place then
    return st
  let st := { st with s.pullRequest.resetWhy := missingPriorApproval }
  return if atMerge then rerunAgain st ti missingPriorApproval [place] false else st

def discardUnbackedApproval (st : Stepping) (t : Task) : Bool × Stepping :=
  let a := st.s.pullRequest.approval
  if st.s.pullRequest.task != t.id || !a.yes ||
      st.s.rows.any (fun row => row.task == t.id && completionApproves row a.head) then
    (false, st)
  else (true, { st with s.pullRequest.approval := default })

def checkMergerApproval (st : Stepping) (ti : Nat) : Bool × Stepping :=
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if standing t == Merging && pr.state == PullRequestOpen && taskOwnsApproval t pr then
    let (discarded, st) := discardUnbackedApproval st t
    if discarded then (true, carryLegacyApproval st ti pr.head true) else (false, st)
  else (false, st)

/-- Tell the merger once for each head and permission, using the checked approval. -/
def tellMergerApproval (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if standing t != Merging || pr.state != PullRequestOpen || !taskOwnsApproval t pr then return st
  let needsReview := rolePlace t Reviewer != 0
  if needsReview && !pr.approval.yes && pr.resetWhy == "" && t.reruns.isEmpty then return st
  let merges := t.reruns.isEmpty && (!needsReview || pr.approval.yes)
  let status := if merges then "merge" else "hold"
  let told := status ++ "@" ++ pr.head
  if pr.mergerTold == told then return st
  let mut st := { st with s.pullRequest.mergerTold := told }
  let merger := claimOf st.s t t.«at»
  let reviewStuck := needsReview && !pr.approval.yes && pr.resetWhy == approvalRerunUnavailable
  if merger == "" && !reviewStuck then return st
  let words :=
    if !merges then mergeHoldWords pr (holdWhy pr t)
    else if needsReview then mergeMayWords pr pr.head
    else s!"No stale step remains for pull request {prName pr.repo pr.number}: merge head {pr.head} only."
  if reviewStuck then
    st := (emit st { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», why := words } }).2
  if merger != "" then
    st := (emit st { (default : Effect) with
      kind := EffectRoleMessage, message := { «to» := merger, role := Merger, body := words } }).2
  return st

/-- The merger can use a saved approval only after checking its completion evidence. -/
def tellMerger (st : Stepping) (ti : Nat) : Stepping :=
  tellMergerApproval (checkMergerApproval st ti).2 ti

/-- Materialize deferred approval recovery at the merge, before the entry decides whether to take it. -/
def prepareDeferredApprovalRerun (st : Stepping) (ti : Nat) (t : Task) : Task × Stepping := Id.run do
  let pr := st.s.pullRequest
  if t.state != TaskRunning || standing t != Merging || !t.reruns.isEmpty ||
      !taskOwnsApproval t pr || pr.approval.yes || pr.resetWhy == "" || pr.resetWhy == approvalRerunUnavailable then
    return (t, st)
  let mut reruns := []
  if pr.resetWhy == missingPriorApproval then
    if pr.state != PullRequestOpen && pr.state != PullRequestMerged then return (t, st)
    let (place, eligible) := legacyReviewPlace t (mergePlace t)
    if place == 0 then return (t, st)
    if !eligible then return (t, markApprovalRerunUnavailable st)
    reruns := [place]
  else
    if rolePlace t Reviewer == 0 || pr.state != PullRequestOpen then return (t, st)
    reruns := stalePlaces st.s t true
  if reruns.isEmpty then return (t, st)
  let t := { t with reruns, rerunWhy := pr.resetWhy }
  return (t, { st with s.tasks := putTask st.s.tasks ti t })

/-- S3: after a task's entry at `step`, a task that reaches its merge with steps whose pass went stale on the way runs
the first of them again in place there, and its merger holds (INFRA-3570 R24: "once the last step of the task passed";
R13; A8). -/
def afterEntry (st : Stepping) (t : Task) (step : LineStep) : Stepping :=
  if step.phase != Merging then st
  else
    let ti := (taskIndex st.s.tasks t.id).1
    let carries := !t.reruns.isEmpty
    let st := if carries then oweRerun st ti (st.s.tasks.getD ti default).rerunWhy else st
    let (changed, st) := checkMergerApproval st ti
    if changed || carries || st.s.pullRequest.resetWhy == approvalRerunUnavailable then tellMergerApproval st ti else st

/-- A sign-off is of one visit (INFRA-6532 S4, the visit guard): the entry of `t` into its owner's acceptance clears
the completion of each row of that place and the step's role, a sign-off of an earlier visit, so no settle reads it as
this visit's (`signedOff`), and the store deletes the place's sign-off on the save (Go's `enter`,
`core/workflow/step.go`; `saveRows`, `corerun/workflowcore/save.go`). The loader gives one row per task, place and
role (`rows` skips the architect phase's rows, `load.go:520-522`, and every core write goes through `putRow`;
`corerun/workflowcore`'s TestTheLoaderGivesOneRowPerAcceptanceKey), so there is one such row; clearing every row of
the key, as Go does, reads neither that invariant nor the rows' order, and no proof takes it as a premise. Any other
entry is left. -/
def clearSignOff (st : Stepping) (t : Task) : Stepping :=
  let step := (stepAt t t.«at»).1
  if step.phase != Accepting then st
  else { st with s.rows := st.s.rows.map fun row =>
    if row.task == t.id && row.place == t.«at» && row.role == step.role then { row with completed := 0 } else row }

/-! The proofs of `enter` read its first step through these: `clearSignOff` writes the rows alone. -/

theorem clearSignOff_eq (q : Stepping) (t : Task) : ∃ rows, clearSignOff q t = { q with s.rows := rows } := by
  unfold clearSignOff
  dsimp only
  repeat' split
  all_goals first | exact ⟨q.s.rows, rfl⟩ | exact ⟨_, rfl⟩

/-- `clearSignOff` writes nothing where `t`'s step is not its owner's acceptance. -/
theorem clearSignOff_of_ne (q : Stepping) (t : Task) (ha : (stepAt t t.«at»).1.phase ≠ Accepting) :
    clearSignOff q t = q := by
  have ha' : ((stepAt t t.«at»).1.phase != Accepting) = true := by simpa using ha
  unfold clearSignOff
  simp only [ha', ↓reduceIte]

theorem clearSignOff_s (q : Stepping) (t : Task) :
    clearSignOff q t = { q with s.rows := (clearSignOff q t).s.rows } := by
  obtain ⟨rows, h⟩ := clearSignOff_eq q t
  rw [h]

theorem clearSignOff_tasks (q : Stepping) (t : Task) : (clearSignOff q t).s.tasks = q.s.tasks := by
  rw [clearSignOff_s]

theorem clearSignOff_effects (q : Stepping) (t : Task) : (clearSignOff q t).effects = q.effects := by
  rw [clearSignOff_s]

theorem clearSignOff_at (q : Stepping) (t : Task) : (clearSignOff q t).«at» = q.«at» := by
  rw [clearSignOff_s]

theorem clearSignOff_attests (q : Stepping) (t : Task) : (clearSignOff q t).s.attests = q.s.attests := by
  rw [clearSignOff_s]

theorem clearSignOff_runs (q : Stepping) (t : Task) : (clearSignOff q t).s.runs = q.s.runs := by
  rw [clearSignOff_s]

theorem clearSignOff_entries (q : Stepping) (t : Task) : (clearSignOff q t).s.entries = q.s.entries := by
  rw [clearSignOff_s]

theorem clearSignOff_owed (q : Stepping) (t : Task) : (clearSignOff q t).s.owed = q.s.owed := by
  rw [clearSignOff_s]

theorem clearSignOff_runningAgents (q : Stepping) (t : Task) :
    (clearSignOff q t).s.runningAgents = q.s.runningAgents := by
  rw [clearSignOff_s]

/-- Where `clearSignOff` writes: at an acceptance, each row of `t` at its place and its step's role, its completion
cleared; else it writes nothing. -/
theorem clearSignOff_rows (q : Stepping) (t : Task) :
    (clearSignOff q t).s.rows =
      if ((stepAt t t.«at»).1.phase == Accepting) = true then
        q.s.rows.map fun row =>
          if row.task == t.id && row.place == t.«at» && row.role == (stepAt t t.«at»).1.role then
            { row with completed := 0 } else row
      else q.s.rows := by
  unfold clearSignOff
  by_cases ha : (stepAt t t.«at»).1.phase = Accepting
  · simp only [ha, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, beq_self_eq_true]
  · have ha' : ((stepAt t t.«at»).1.phase != Accepting) = true := by simpa using ha
    have ha'' : ((stepAt t t.«at»).1.phase == Accepting) = false := by simpa using ha
    simp only [ha', ha'', ↓reduceIte, Bool.false_eq_true]

private theorem forgetRunningAgent_only (q : Stepping) (task : String) :
    ∃ ra, forgetRunningAgent q task = { q with s.runningAgents := ra } := by
  unfold forgetRunningAgent
  split
  · exact ⟨q.s.runningAgents, rfl⟩
  · dsimp only
    split
    · exact ⟨_, rfl⟩
    · exact ⟨q.s.runningAgents, rfl⟩

/-- The first step of `enter` writes the running agents and the rows alone. -/
theorem clearSignOff_forget_eq (st : Stepping) (t : Task) :
    ∃ ra rows, clearSignOff (forgetRunningAgent st t.id) t = { st with s.runningAgents := ra, s.rows := rows } := by
  obtain ⟨ra, hf⟩ := forgetRunningAgent_only st t.id
  obtain ⟨rows, h⟩ := clearSignOff_eq (forgetRunningAgent st t.id) t
  exact ⟨ra, rows, by rw [h, hf]⟩

/-- Go's `enter` and `enterFresh`: the start is fresh where `fresh` (`Owe.fresh`). The retry of a step no run has
entered passes the retry's Fresh (`retryJudge`); every move enters with `fresh` false. -/
def enter (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice)
    (fresh : Bool := false) : Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let (ti, found) := taskIndex st.s.tasks t.id
  let st := if found then bindMergePull st ti else st
  let t := if found then st.s.tasks.getD ti default else t
  let st := clearSignOff st t
  let (holds, st) := holdsStart st t movedBack carried ended reason
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let ti := (taskIndex st.s.tasks t.id).1
  let t := st.s.tasks.getD ti default
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason, fresh } st.«at»
    return tellEnded st ended
  let (prepared, ready) := if step.phase == Merging then prepareDeferredApprovalRerun st ti t else (t, st)
  return afterEntry (enterReady ready prepared step claim movedBack carried reason ended false default fresh) prepared step

/-- Go's `moveOn`: the run of the step it left ends as `worked` says, passed unless the caller named
another result. A task that moves on, or finishes past its last place, leaves its place: each start still owed to it
there is mooted, no longer wanted, before the move writes it (LEGION's decision of 2026-12-19 04:37:14Z, #10082
design row 3: no obligation outlives its task's standing). -/
def moveOnWithApproval (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (approvedHead : String) (approvedPull : Int64) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if approvedHead != "" && (pr.state == "" || pr.number != approvedPull || pr.task == t.id) then
    st := (emit st { (default : Effect) with
      kind := EffectBindApproval
      bind := { task := t.id, head := approvedHead, entry := worked.entry, pullRequest := approvedPull } }).2
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

def moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping :=
  moveOnWithApproval st ti carried ended worked "" 0

/-- Go's backward search, in `returnAttested`, of the effects from `from` on for the last `owe_task`
of `id`, which then carries `why`. -/
def oweFailedFrom (effects : List Effect) («from» : Nat) (id : String) (why : FailedInput) : List Effect := Id.run do
  let mut found : Option Nat := none
  let mut i := 0
  for e in effects do
    if i >= «from» && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      found := some i
    i := i + 1
  match found with
  | none => return effects
  | some at_ => return effects.set at_ { effects.getD at_ default with owe.failed := why }

/-- One effect as `markAccepted` writes it: a start of task `id`, an `owe_task` or an `await_agent`, carries
`accepted`; any other effect is left. -/
def acceptedMark (id : String) (accepted : Int64) (e : Effect) : Effect :=
  if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
    { e with owe.accepted := accepted }
  else e

/-- The owner's sign-off names the step it accepted (INFRA-6532 S4; LEGION, 2026-12-18 00:59Z and 01:16Z): each start
of task `id` among the effects from `from` on, the `owe_task` of the step the sign-off's move enters or the
`await_agent` that holds it for its busy agent, carries `accepted`, the place of the step the sign-off accepted. The
move emits one of them at most; the held start the state keeps for that agent keeps 0. -/
def markAccepted (effects : List Effect) («from» : Nat) (id : String) (accepted : Int64) : List Effect :=
  effects.take «from» ++ (effects.drop «from»).map (acceptedMark id accepted)

/-- The attestation settle's move of task `t` out of its step of phase `p`, `moved`, whose effects began at `owed`: a
move out of the owner's acceptance is a sign-off, whose start names the place of the step it accepted (`markAccepted`,
the place before the acceptance); any other move is left. -/
def acceptedMove (p : Phase) (t : Task) (owed : Nat) (moved : Stepping) : Stepping :=
  if p == Accepting then { moved with effects := markAccepted moved.effects owed t.id (t.«at» - 1) } else moved

/-- A task the verifying guard holds where it would move: one that passed, or that runs and waits for its attestation
(Go's `waitVerifying` condition). -/
def holdable (t : Task) : Bool := t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation

/-- Go's `waitVerifying` (`attest.go`): the task at `ti`, where it passed or runs waiting for its attestation, waits for
the verifying that holds its rejoin or its return (`WaitVerifying`), so its next move, the end of that verifying, is
read from the task. Any other task keeps its wait. The settle that finds no task verifying ends the wait
(`releaseVerifying`; LEGION's rule and ruling (a)). -/
def waitVerifying (st : Stepping) (ti : Nat) : Stepping :=
  if (!holdable (st.s.tasks.getD ti default) || (st.s.tasks.getD ti default).wait == WaitVerifying) = true
  then st
  else { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitVerifying } }

def releaseVerifying (st : Stepping) : Stepping := Id.run do
  if aTaskVerifies st.s.tasks then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if t.wait != WaitVerifying then
      continue
    let t := { t with wait := if t.state == TaskPassed then "" else WaitAttestation }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return st

def releasedTask (t : Task) : Task :=
  if (t.wait != WaitVerifying) = true then t
  else { t with wait := if (t.state == TaskPassed) = true then "" else WaitAttestation }

/-- Go's `returnInput`: the input `id` goes back to `place`, its last implementing place, running, its
Pass raised, and that place entered moved back, its owed start carrying `why`. An input that leaves its place for
it leaves no start owed there: each is mooted, no longer wanted (`leftFrom`, LEGION 2026-12-19 04:37:14Z). Since S3
it also leaves behind the stale steps it owed where it stood (`reruns := []`), as every other return out of the merge
does (Q2: "that return leaves the merge"; LEGION 2026-12-18 16:54Z for the rejoin, the same rule): its steps run
again in order on the way back from `place`. -/
def returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  let (ii, _) := taskIndex st.s.tasks id
  let mut input := st.s.tasks.getD ii default
  if aTaskVerifies st.s.tasks then
    return waitVerifying st ii
  st := leftFrom st input place
  input := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1,
                        reruns := [], rerunWhy := "" }
  st := { st with s.tasks := putTask st.s.tasks ii input }
  let owed := st.effects.length
  st := enter st input true carried "" default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  return st

/-- Go's `returnInputs`: each input of `ids` that is `revocable` (its steps passed: passed, verifying or done, and its
work is not on main by its own pull request: a merge into another issue's branch is no merge of it, spec v105) and has
an implementing place returns there (`returnInput`), its owed start carrying `base` with its id and passed head. It
becomes done again only as any task does, through `finishAttested`. -/
def returnInputs (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  for id in ids do
    let (ii, _) := taskIndex st.s.tasks id
    let input := st.s.tasks.getD ii default
    let place := lastImplementation input
    if !revocable input || place == 0 then
      continue
    st := returnInput st id place { base with input := id, head := input.passedHead } carried
  return st

/-- Go's `returnAttested`. A failure that holds no failed input of its run's entry and join attempt claims nothing
(`false`, the stepping unchanged): the failure falls to `returnPlace` in `returnWork`, and the step runs again, or the
first implementation step before it is entered (LEGION's decision of 2026-12-16 11:25Z). Else the task waits for
attestation and each revocable failed input goes back to its last implementation step (`returnInputs`): the status
change of the owner's model, which `enter` starts, with no rerun of the task at the same failing head. LEGION's
decision of 2026-12-16 16:46Z (INFRA-3570), on the owner's comment
dispatch://INFRA-3570/comment/55f56ed3-548c-4b43-b08d-b4ed7da355a1; a failure every failed input of which is on main
by its own pull request never reaches here, since `attestationOf` refuses it (FAILED_INPUTS_ON_MAIN). The tasks that
need a failed input are told its failed head only where it can go back: an input whose work is on main (`onMain`) is
told to nobody (main's `returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). -/
def returnAttested (st : Stepping) (ti : Nat) (carried : Handoff) (reason : String := "") : Bool × Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t t.«at»).length == 0 then
    return (false, st)
  let role := (stepAt t t.«at»).1.role
  let row := rowAt st.s.rows t.id t.«at» role
  let (entry, _) := entryRun st.s.runs t.id t.«at» role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length == 0 then
    return (false, st)
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  let reviewBody := if carried == (default : Handoff) then reason else row.decision.body
  st := returnInputs st failed { (default : FailedInput) with
    task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody } carried
  return (true, st)

/-- Go's `returnPlace`: the place a fail of `t`'s step returns the work to: `returnTo` where the report
names a step; else the first step before it of the type implementation (`returnTarget`); else the step
itself, which runs again. -/
def returnPlace (t : Task) (returnTo : Int64) : Int64 :=
  if returnTo > 0 then returnTo
  else
    let target := returnTarget t
    if target != 0 then target else t.«at»

/-- Go's `returnWork` (`core/workflow/step.go:367-395` at CoreDeletions-2's c4ff4dda). A return to another place than
the task's leaves its place: each start still owed to it there is mooted, no longer wanted, before the return writes it
(`leftFrom`, LEGION 2026-12-19 04:37:14Z); a return to its own place, the step run again, leaves nothing, and its entry
withdraws the start owed there as any entry does. The return leaves its step's wait behind and sets the task running
(Go 3b377c07, `step.go:389`): a passed task off main that a request for changes returns runs again at the place it
reaches. -/
def returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttested st ti carried reason
  if returned then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let target := returnPlace t returnTo
  if target == 0 then
    return st
  st := leftFrom st t target
  t := { t with wait := "", state := TaskRunning }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  t := { t with «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The word of a stuck round's cause and head in its told mark (N2; INFRA-3570 spec v109, R27, "A stuck round":
"Legion tells the owner once for each head and cause"). -/
def stuckWord (r : Round) : String :=
  (if r.cause == .stuckUndecided then "undecided" else if r.cause == .stuckApprovedOtherCode then "other-code"
   else "merge-state") ++ "@" ++ r.head

/-- S3: the task at `ti` leaves its merge's reruns: a step that ran again there failed, or a request for changes
returned it (LEGION's Q2: "that return leaves the merge"). -/
def clearReruns (st : Stepping) (ti : Nat) : Stepping :=
  { st with s.tasks := putTask st.s.tasks ti
    { st.s.tasks.getD ti default with reruns := [], rerunWhy := "" } }

/-- S3 (LEGION, 2026-12-17 23:31Z, point 2): the stale step at `place` passed again in place at the merge. Its run ends
passed, so the task no longer holds that step's agent (S3OnMain's finding of 2026-12-20 10:58Z: kept, two tasks'
crossed reruns each waited for the other's finished agent), it leaves the task's reruns, and the next stale step runs.
With none left the merge already made of the task's own pull request is taken here (`takesMergeNow`), since the move
that would have taken it ran before that merge (CoreDeletions-2's bc1627a4, CHECK's stall of 2026-12-20 22:09Z; Go
`approval.go:224-247` at bc1627a4); else the merger is told (A8). -/
def rerunPassed (st : Stepping) (ti : Nat) (place : Int64) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if t.reruns.head? != some place then return st
  let rest := t.reruns.drop 1
  let t := { t with reruns := rest, rerunWhy := if rest.isEmpty then "" else t.rerunWhy }
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := forgetRunningAgent st t.id
  let st := (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultPassed } }).2
  let (step, ok) := stepAt t t.«at»
  if ok && takesMergeNow st.s t then
    return takeMerge st t step (claimOf st.s t t.«at») default
  return tellMerger (oweRerun st ti t.rerunWhy) ti

/-- `settleRound`'s round stuck other than on the merge state (doc.go:746-755): a review deferred or owed a merge
forward waits; else the owner hears the review is stuck, once for each head and cause, by a mark on the decision it is
stuck on (N2; INFRA-3570 spec v109, R27, "A stuck round"), with the summary of the fact that caused it (`by_`). The
reviewer's own answer (`byAnswer`) tells each time it leaves the round stuck, and no deferral or owed merge forward holds
it back (the engine's `reviewersAnswer`). -/
def stuckRound (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping := Id.run do
  let mut st := st
  let answered := by_ == byAnswer
  let stuck := st.s.pullRequest
  if r.other == 0 && r.cause == .stuckUndecided && stuck.state != "" && !answered then
    if row.decision.deferred != default then
      if deferredFor row stuck then
        return st
      st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
    if reviewedConflictingHead row stuck && owedMergeForward st.s stuck Reviewing then
      return st
  let word := stuckWord r
  let row := rowAt st.s.rows row.task row.place row.role
  let d := if r.other > 0 then (st.s.linked.getD (r.other - 1) default).decision else row.decision
  if !answered && d.stuck.contains word then
    return st
  let d := if d.stuck.contains word then d else { d with stuck := d.stuck ++ [word] }
  if r.other > 0 then
    let linked := st.s.linked
    st := { st with s.linked := linked.set (r.other - 1) { linked.getD (r.other - 1) default with decision := d } }
  else
    st := { st with s.rows := putRow st.s.rows { row with decision := d } }
  let mut topic := ""
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    topic := roleTopicPrefix ++ reviewer
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := by_,
      why := r.reason, topic } }).2
  return st

/-- The round's answer that moves no task: at the reviewer's completion it opens the round (`openRound`, LEGION
2026-12-17 23:07Z); a round settled at another fact (S3's widened pull_request event) opens nothing, the completion's
round already stands for it. -/
def tellStuck (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping :=
  if r.cause == .stuckMergeState then tellStuckMergeState st t row r by_ else stuckRound st t row r by_

def tellDeferredReviewExpired (st : Stepping) (t : Task) (row : Row) («at» : Core.Time) : Stepping :=
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundStuck then tellStuck st t row r byDeferredReviewExpired else st

def roundOpens (st : Stepping) (ti : Nat) (by_ : String) : Stepping :=
  if by_ == byCompletion then openRound st ti else st

def heldInput (s : State) (ti : Nat) : Bool :=
  let t := s.tasks.getD ti default
  let (step, found) := stepAt t t.«at»
  if !found || !aTaskVerifies s.tasks then false
  else
    let entry := (entryRun s.runs t.id t.«at» step.role).1
    (failedInputs s t t.«at» entry.entry).any fun id =>
      let input := (taskOf s.tasks id).1
      input.state == TaskPassed && input.wait == WaitVerifying

/-- Settles the round of the task at `ti` on `row`, its review step's row, at time `at`; `by_` names the fact that
caused it, which a notice carries (INFRA-3570 spec v109, R27). Each exit that moves no task opens the round at the
reviewer's completion (`roundOpens`, LEGION 2026-12-17 23:07Z). S3 changes three things: a round stuck on any cause is
told once for each head and cause (`stuckRound`, N2); a request for changes on work that is on main (`onMain`, LEGION
2026-12-18 00:51Z and 03:00Z) returns nothing, the reviewer is told once that the failure is main's (`tellRejection`,
22:48Z and 22:52Z), and at the reviewer's completion the step passes (N4, 23:05Z; R7: "its step passes"), while at any
other fact nothing moves, as main's engine applied no such rejection (Go `review.go:411-420` at ee7c1f79, 8594292a);
and the round of a review step that runs again at the merge ends there with no move of the task (point 2 of 23:31Z).
At such a rerun "its step passes" means that run passes, so the rerun is read before the work on main (LEGION
2026-12-18 15:32Z): the rejected rerun on work already on main is `rerunPassed`, the reviewer is still told once that
the failure is main's, the next stale step runs, and the merger is told only once every stale step passed again (R24's
order; A8). A rejection that returns no work (`rejectedAttestation`) tells the reviewer what `rejectionTell` says
(`tellRejection`), the clarification of a decided rejection that names no failed input included outside the reviewer's
completion: the engine at 3e5132c7 asked it inside its `rejectedAttestation`, where that returned no work
(`workflow/attestation.go:449-455`). -/
def settleRound (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) (returnTo : Int64 := 0) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if onMain t then
      -- The failure is main's. Outside the reviewer's completion nothing moves, as main's engine applied no such
      -- rejection (2b8147d7 `workflow/attestation.go:541-575`): the reviewer is told once, approves, then passes the
      -- step. At the completion the run passes: at a rerun that is `rerunPassed`, the next stale step runs, and the
      -- merger is told once they all passed (LEGION 2026-12-18 15:32Z); elsewhere the task moves on (N4).
      let told := tellRejection st t row r.other by_
      if by_ != byCompletion then
        return told
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOn told ti carried ended worked
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return roundOpens (tellRejection st t row r.other by_) ti by_
    if reviewRerun t then
      -- A failure returns from the merge; normal entry runs the invalidated steps in order.
      st := clearReruns st ti
    st := returnWork st ti returnTo carried r.body ended worked
    return if heldInput st.s ti then waitVerifying st ti else st
  else if r.outcome == .roundApproved then
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return roundOpens st ti by_
    if reviewRerun t then
      return rerunPassed st ti row.place worked
    return moveOnWithApproval st ti carried ended worked row.decision.head st.s.pullRequest.number
  else if r.outcome == .roundStuck then
    return roundOpens (tellStuck st t row r by_) ti by_
  return roundOpens st ti by_

/-- Go's `rejoinAttester` (`attest.go`): the task at `ti`, which attests and implements nothing, goes back to its first
attesting step to read its inputs' corrected work: a pass is counted, the task's owed tasks are withdrawn, and the
step's start waits for the join of its needs at the next attempt. The rejoin enters that step, so it clears the step's
round as an entry does (`clearRejoinedRound`: as `enteredRow` does, and at the reviewer's step every linked pull
request's decision), but its row keeps of the report it held the completion's time and verdict, which the settle's
rejoin reads (`rejoinedRow`). So a decision recorded before the rejoin neither passes nor rejects the new join, and a
person's approval waits for a report given on it (LEGION 2026-12-19 11:30:16Z). The join is a return out of wherever
the task stood, so a task that stood at its merge leaves its owed reruns behind (`reruns := []`), as every other return
out of the merge does (Q2; LEGION 2026-12-18 16:54Z: "the rejoin out of the merge clears the reruns ... its steps all
run again in order from the first attesting place"). A task that held an open round obligation (`round ≠ 0`) leaves its
round with it: the core moots that episode (kind `round`, `roundSubject`, by `NoLongerWanted`, R7's moot close, which
the composed route gives the table) and clears `round` (INFRA-6532 spec R7, revised 2026-12-19: the round obligation is
open only while the round runs unanswered). It moves a task and calls into `review.go`, so it stands here. -/
def rejoinAttester (st : Stepping) (ti : Nat) (carried : Bool := false) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  if aTaskVerifies st.s.tasks then
    return waitVerifying st ti
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  if t.round != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectMoot
      moot := { kind := ObligationRound, subject := roundSubject st.s.issue t.id, episode := t.round,
                by_ := Core.NoLongerWanted } }).2
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1,
                joinAttempt := t.joinAttempt + 1, reruns := [], rerunWhy := "", round := 0 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase,
              «from» := if carried then "" else «from», reason := if carried then "" else rejoinReason, carried } }).2
  return st

/-- The attestation pass finishes eligible tasks, rejoins stale joins, and moves tasks whose attestation wait can clear.
A review releases only on an approval of its own completed run; a merge stays in place while a stale step is rerunning.
The selected review run names the pull request to bind, so a different pull request cannot inherit the approval. -/
def settlePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    -- A stale join rejoins an attester whose own work is on main too, as main's engine does
    -- (`workflow/attestation.go:672-677` at 3161ca6b; LEGION 2026-12-18 20:16Z): the rejoin runs its attesting step
    -- again and sends none of its merged work back, since it implements nothing (`MergedNeverBack.lean`). A first
    -- start is a start, not a return (LEGION's decision with CHECK, 2026-12-18 15:28Z): a task before its first step
    -- (`«at» = 0`) waits for the engine's start (`workflow.startReady`), and this clause leaves it.
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 then
      if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
        st := rejoinAttester st ti true
      continue
    let rejected := waitingReviewRejected settled.evidence step.phase t row
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
    let approved := reviewAttestationApproved step.phase row entry ran
    if step.phase == Reviewing && !onMain t &&
        (!reviewAttestationStands settled.pullRequest t row || !approved) then
      continue
    -- A merge cannot leave its place until every owed rerun passes again.
    if step.phase == Merging && !t.reruns.isEmpty then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
<<<<<<< HEAD
    let (ended, worked) := moveEnding st.s t step.phase row entry
    st := acceptedMove step.phase t st.effects.length
      (moveOnWithApproval st ti
        { word, version := row.version, role := row.role, session := row.session, head := row.commit,
          verdict := row.verdict, summary := row.summary, body := row.report } ended worked
        (settledApprovalHead approved row entry) entry.pullRequest)
||||||| merged common ancestors
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
=======
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report,
                         record := row.record } ended worked
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  return st

/-- Whether one of the holds on the issue's acceptance holds it (`acceptanceHoldOf`, the one reader of the holds, in the
order doc.go:646-647 gives them): an issue beneath it still in the workflow, a root that rests on its approval, an open
Dispatch child. Each refuses a sign-off (the engine's `acceptanceHeld` and `signOffRefusal`,
`workflow/engine.go:3704-3730, 3951-3958`). -/
def signOffHeld (s : State) : Bool :=
  (acceptanceHoldOf s).2.2

/-- Whether `t` stands signed off at its owner's acceptance: running there with no wait, the acceptance's row
completed (the owner's sign-off, which the loader presents as that row: `corerun/workflowcore/load.go:458-475`). Go's
`SignedOff` (`core/workflow/settle.go`); an acceptance that is the task's first step is signed off too. -/
def signedOff (s : State) (t : Task) : Bool :=
  let (step, ok) := stepAt t t.«at»
  ok && t.state == TaskRunning && t.wait == "" && step.phase == Accepting &&
    (rowAt s.rows t.id t.«at» step.role).completed != 0

/-- The report the sign-off of `t`'s acceptance hands on: the report of the step before it, the step the owner
accepted, read as `lastReport` reads a step's report; none where the acceptance is `t`'s first step, as on the line of
a task that implements nothing whose one step is the owner's acceptance (Go's `acceptedReport`,
`core/workflow/settle.go`). -/
def acceptedReport (s : State) (t : Task) : Handoff :=
  let place := t.«at» - 1
  let (step, before) := stepAt t place
  if !before then default
  else
    let row := rowAt s.rows t.id place step.role
    let (word, writer) := handoffOf step.phase
    let word := if writer != step.role then "" else word
    { word, version := row.version, role := row.role, session := row.session, head := row.commit,
      verdict := row.verdict, summary := row.summary, body := row.report }

/-- Go's `settleSignOffs` (`core/workflow/settle.go`), the owner's sign-off pass (INFRA-6532 S4). Where the tree does not
linger and no hold on the acceptance holds it (`signOffHeld`), each task signed off (`signedOff`), in task order, moves
on carrying the report of the step it accepted (`acceptedReport`), the run of its acceptance ended passed, with no
phase-finished notice (the engine's `noticeFor` tells none of a sign-off, `workflow/engine.go:4802-4803`), and the start
of the step it enters names the place of the step it accepted (`acceptedMove` from the acceptance, `markAccepted`). On
a plan that attests the move is `moveOn`'s too: `passAttested` writes the task's passed and joined heads and holds a
task that merges at the merge's gate, where it waits for its attestation at the acceptance (the review of
cybermonklabs/legion#11047, M1: the core takes the sign-off's move on every plan). A hold refuses every sign-off, and a
task that stands anywhere else is left. Each round of the attestation settle begins with this pass (`attestRound`). -/
def settleSignOffs (st : Stepping) : Stepping := Id.run do
  if st.s.lingers || signOffHeld st.s then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !signedOff st.s t then
      continue
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (_, worked) := endingOf st.s t Accepting row entry
    st := acceptedMove step.phase t st.effects.length (moveOn st ti (acceptedReport st.s t) default worked)
  return st

/-- One round of Go's loop in `settleAttestations`: the owner's sign-off pass (`settleSignOffs`), then the whole pass
of the attestation settle (`settlePass`). -/
def attestRound (st : Stepping) : Stepping :=
  settlePass (settleSignOffs st)

/-- Go's loop in `settleAttestations`: the round again, at most `fuel` rounds, returning early when a round changes
nothing. A round changes nothing where it emits no effect, makes no task done and sets no task waiting for a verifying
(`verifyingWaits`): every other write of a round comes with an effect it emits (`SettleFixpoint.settle_pass_quiet`). -/
def settleRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := attestRound st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else settleRounds fuel next

/-- Go's `settleAttestations`: the round (`attestRound`: the owner's sign-off pass, then the attestation pass) repeated,
reaching a fixpoint in at most one round more than the task count (`SettleFixpoint.settle_bound_rounds`) and returning early
when a round changes nothing. A task a round's own moves made finishable, rejoinable or releasable is settled in the
same settle, a sign-off's move, which records the accepted step's head and can leave a task that needs it with a join
no longer current, is followed by the pass that joins that task again (CHECK's S4OnMain witness of 2026-12-20 11:55Z,
`Witnesses/SignOffSettleUnfixed.lean`), and the settle's result is a fixpoint of the round
(`SettleFixpoint.settle_fixpoint`), also where the bound is reached right after a round that changed something. -/
def settleAttestations (st : Stepping) : Stepping :=
  settleRounds (st.s.tasks.length + 1) st

/-- LEGION's rulings of 2026-12-18 16:29Z and 17:48Z (INFRA-3570): a held completion's pull request that can change no
more and does not hold its commit (closed without merging, or merged, into any branch, at another head) ends the hold
of the task at `ti` as the refusal the completion would have had then (`reason`, the words of that refusal). The
task, its wait cleared and its pass count raised, enters its place again moved back, carrying no report, since the
refusal is of the one it held, so the implementer's start is owed again with `reason`, and the held run `worked` ends
failed, returned to that place. -/
def endHold (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let t := { t with wait := "", pass := t.pass + 1 }
  let mut st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true default reason default
  return (emit st { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := t.«at» } }).2

/-- The pull request `pr` merged to main: merged, and not into another issue's branch. -/
def mergedToMain (pr : PullRequest) : Bool :=
  pr.state == PullRequestMerged && !pr.mergedIntoIssueBase

/-- The head that holds the work of `t`, a task whose work is on main, at its own pull request's event `pr`: the merged
head where `pr` merged to main, else the head of its own pull request where that merged to main, else its passed head,
which a person merged outside the pull request (`onMain`). -/
def mainHead (t : Task) (pr : PullRequest) : String :=
  if mergedToMain pr then pr.head else if onMainByOwnPullRequest t then t.pullHead else t.passedHead

/-- LEGION's ruling of 2026-12-18 20:12Z (INFRA-3570): the hold of a task whose work is on main ends by applying the
task's step as work on main (R7: no more work is asked of a merged task, LEGION 15:49Z). The task at `ti` moves on as
a report's move does (`carried`, the held completion as the record holds it, so the runner finds its row; `ended`,
`worked`), and its passed head is the head on main (`head`). Where that head moves, the loader's ancestry fact of the
head before it falls, as `passAttested` drops it where it writes a passed head (WF-OM1: the loader computes the fact
from the passed head, and gives it again at the next load). The held commit, on no merged head, stays in the
implementer's row (`Row.commit`), the carried report (`Handoff.head`) and the run's end (`worked.commit`), where the
loader reads it for the close's unmerged heads. -/
def applyOnMain (st : Stepping) («at» : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (head : String) : Stepping :=
  let st := moveOn { st with s.movedAt := «at» } ti carried ended worked
  let t := st.s.tasks.getD ti default
  let t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
  { st with s.tasks := putTask st.s.tasks ti t }

/-- What happened to the task's own pull request, as an event of the copy carries it, for the approval's resets: a
review (`reviewOn` reads it of a review that decides, R27 "Who decides", or of a dismissal), or a change of the pull
request from `old` to `new` whose new head holds a new commit that is no merge of main where `work`
(`PullRequestEvent.newWork`). -/
inductive OwnEvent where
  | review (rv : Review)
  | change (old new : PullRequest) (work : Bool)

/-- New work resets approval unless the head returns to the exact commit already approved.
The review branch is used only to plant the former GitHub reset behavior. -/
def resetBy : OwnEvent → Option (String × Bool)
  | .review rv =>
    if rv.state == "dismissed" then some ("a review was dismissed", false)
    else if rv.state == DecisionChangesRequested then some ("a request for changes", false)
    else none
  | .change old new work =>
    if work && new.head != old.head &&
        !(old.approval.yes && old.approval.head != "" && new.head == old.approval.head) then
      some ("the head changed without a forward merge of main", true)
    else none

/-- The task's own pull request as the implementing gate's own event leaves it (INFRA-3570 spec v117, R13; the owner's
answer to D7): the pull request the event carries, with the fields the core alone writes kept from `old` (its approval,
why it last reset, the merger's mark and the reviews it consumed, as `changeOn` keeps them), and its approval set to no,
with why, where the change is a reset event (`resetBy`). No step goes stale here: the task returns through its review.
-/
def gatePull (old : PullRequest) (p : PullRequestEvent) : PullRequest :=
  let pr := { p.pullRequest with approval := old.approval, resetWhy := old.resetWhy, mergerTold := old.mergerTold,
                                 seenAt := old.seenAt, seenId := old.seenId }
  match resetBy (.change old pr p.newWork) with
  | some (why, _) => if old.approval.yes then { pr with approval := default, resetWhy := why } else pr
  | none => pr

/-- The implementing gate's own event (S1): the task's own pull request takes the place of the state's (`gatePull`).
At implementing, the implementer's record at the head moves the task on; off implementing the merger is told what the
pull request now reads (A8, `tellMerger`, as `changeOn` tells it), so a merge of main at the merge moves its mark to the
new head. -/
def pullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := gatePull s.pullRequest p }
  let (ti, found) := taskIndex s.tasks p.task
  if !found then
    return (st.s, [])
  if standing (s.tasks.getD ti default) != Implementing then
    st := tellMerger st ti
    return (st.s, st.effects)
  let t := s.tasks.getD ti default
  -- A passed task holds no completion, on main or not: its own pull request's event moves nothing and tells nothing
  -- (`standing` reads a passed task at its implementation step as implementing, while main's engine read it as done,
  -- `record.PhaseAt`, and never raised the event for it).
<<<<<<< HEAD
  if stepsPassed t then
||||||| merged common ancestors
  if !found || standing (s.tasks.getD ti default) != Implementing || stepsPassed (s.tasks.getD ti default) then
=======
  if !found || stepsPassed (s.tasks.getD ti default) then
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    return (st.s, [])
<<<<<<< HEAD
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
||||||| merged common ancestors
  let t := s.tasks.getD ti default
  -- The row of the step t stands at, as the settle reads it, and that step's run: another step's completion moves no
  -- step.
  let row := stepRow s t
  if row.commit == "" && row.record == "" then
=======
  let t := s.tasks.getD ti default
  let stands := standing t
  if stands != Implementing && stands != StepPhase then
    return (st.s, [])
  -- The row of the step t stands at, as the settle reads it, and that step's run: another step's completion moves no
  -- step.
  let row := stepRow s t
  if !implementationCompletion t stands row.verdict || (row.commit == "" && row.record == "") then
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    return (st.s, [])
  let pr := p.pullRequest
  -- LEGION 2026-12-18 16:29Z and 17:48Z: a pull request that can change no more holds no completion; one closed without
  -- merging, or merged at another head, ends the hold as the refusal the completion would have had then. LEGION
  -- 20:12Z: where the task's work is on main, it ends by applying the task's step as work on main.
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers then
      if onMain t || mergedToMain pr then
<<<<<<< HEAD
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
||||||| merged common ancestors
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
=======
        let (word, _) := handoffOf stands
        let (ended, worked) := endingOf s t stands row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report, record := row.record } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
<<<<<<< HEAD
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
||||||| merged common ancestors
          (endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2
=======
          (endingOf s t stands row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf stands
      st := { st with s.movedAt := «at» }
<<<<<<< HEAD
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
||||||| merged common ancestors
      let (entry, _) := entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role
      let (ended, worked) := endingOf s t Implementing row entry
=======
      let (entry, _) := entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role
      let (ended, worked) := endingOf s t stands row entry
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report,
                           record := row.record } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row pr
  return (st.s, st.effects)

/-! ## S3: the review round on every pull-request event, the review event, and the approval

`pull_request` widens to "a pull request of task T changed as the round reads it" (the plan of
`plan-one-decider-runner.md`, 1.4 row 3): the engine raises it once for each fact, after the fact's writes, and decides
nothing of it. Its `cause` names the fact: `review` (a review event, LEGION's Q5), and any other word a change of the
pull request it carries, which a notice it causes names (INFRA-3570 spec v109, R27). The core settles the round wherever
the task's round stands (`roundAfter`), keeps the yes/no approval of the task's own pull request (`Approval`; spec v117,
R13; the owner's answer to D7), and keeps the round's wait on GitHub as one obligation (N1). -/

/-- The causes of a widened `pull_request` event the round reads by name (Go `core/workflow/types.go:524-535` at
CoreDeletions-2's 1d26d7c0): a review event, a merge-state read, a failed merge-state read, a change of the draft flag
alone and a push to the branch. Only the review round reads the last four (`roundOnly`). Any other cause is a change of
the pull request, which names the notice it causes. -/
def CauseReview : String := "review"
def CauseMergeState : String := "merge_state"
def CauseMergeStateUnread : String := "merge_state_unread"
def CauseDraft : String := "draft"
def CausePush : String := "push"

def CauseDeferredReviewExpired : String := "deferred_review_expired"

/-- The summary of the fact `by_` in a round's notice: the engine's words for a read of GitHub's merge state
(`byMergeState`), a failed read of it (`byMergeStateUnread`), a change of the draft flag alone (`byDraft`) and a push to
the branch (`byPush`), any other summary as it is. Used only for the summary: `roundAfter` reads the cause itself to end
a deferred technical read (Go `summaryOf`, `core/workflow/approval.go:652-664` at 1d26d7c0). -/
def summaryOf (by_ : String) : String :=
  if by_ == CauseMergeState then byMergeState
  else if by_ == CauseMergeStateUnread then byMergeStateUnread
  else if by_ == CauseDraft then byDraft
  else if by_ == CausePush then byPush
  else by_

/-- The cause names a change only the review round reads: GitHub's merge-state answer, a failed read of it, a change of
the draft flag alone, or a push to the branch, which records only the head on its way. Main's engine raised the core no
event of these: its round read them where it stood, and the implementing gate's event was raised only at opened,
reopened, synchronize, merge and close (Go `roundOnly`, `core/workflow/approval.go:666-673` at 1d26d7c0). -/
def roundOnly (cause : String) : Bool :=
  cause == CauseMergeState || cause == CauseMergeStateUnread || cause == CauseDraft || cause == CausePush

/-- Ten seconds between GitHub's clock and the daemon's (INFRA-3570 spec v109, R27, "A review of an earlier run"; the
engine's `answerSkew`), in runner milliseconds. -/
def answerSkew : Int64 := 10000

def HeadChecksConcluded : String := "concluded"

/-- The approval of the task at `ti` resets to no, `why` (INFRA-3570 spec v117, R13: "An event that resets the approval
sets it to no when the event happens"), wherever the task stands. Where the task stands at its merge, the steps of
`stale` run again (`rerunAgain`; `newCommit` is `resetBy`'s testing flag, a new commit that is no merge of main); a task
anywhere else gets no reruns (Go `core/workflow/approval.go:306-314` at S3's c4ff4dda, from 095e77b9: CHECK's ruling of
2026-12-20 17:21Z on its S3OnMain finding `joining_gains_reruns`, `Faults/ResetJoinsWaiting.lean`). As `resetOn`'s
branch for an approval that already reads no requires: a task that left its merge to wait for its join runs its steps
again from its first attesting place, so reruns joined there would run the same steps a second time once it is back at
its merge. A reset moves no work back (R13: "That step runs again at the new head while the task stays at its merge").
An approval that reads no is left as it is. -/
def resetApproval (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  if !st.s.pullRequest.approval.yes then st
  else
    let reset := { st with s.pullRequest.approval := default, s.pullRequest.resetWhy := why }
    if standing (st.s.tasks.getD ti default) == Merging then rerunAgain reset ti why stale newCommit else reset

/-- The approval of the task at `ti` resets where the event `x` of its own pull request is a reset event (`resetBy`),
with the stale steps that event names (`resetApproval`). Where the approval already reads no, a new commit that is no
merge of main still makes the steps it names stale at the merge and supersedes a rerun that ran on the old commit
(`rerunAgain`, the reason kept as `resetWhy`): a run's report counts only for the commit that run reviewed. Any other
event changes nothing here. -/
def resetOn (st : Stepping) (ti : Nat) (x : OwnEvent) : Stepping :=
  match resetBy x with
  | some (why, testing) =>
    let stale := stalePlaces st.s (st.s.tasks.getD ti default) testing
    if st.s.pullRequest.approval.yes then resetApproval st ti why stale testing
    else
      let t := st.s.tasks.getD ti default
      if testing && standing t == Merging then
        let why := if st.s.pullRequest.resetWhy == "" then why else st.s.pullRequest.resetWhy
        rerunAgain { st with s.pullRequest.resetWhy := why } ti why stale true
      else st
  | none => st

/-- A decision taken back: its review is no decision any more; its told marks stay. -/
def takenBack (d : ReviewDecision) : ReviewDecision :=
  { (default : ReviewDecision) with toldHead := d.toldHead, toldState := d.toldState, told := d.told, stuck := d.stuck }

def resetForReplacement (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if !replacedAtMerge t || pr.state == "" || pr.task != t.id || pr.repo != t.pullRepo ||
      pr.number != t.pullNumber then
    return (false, st)
  let why := s!"pull request {prName t.pullRepo t.pullNumber} replaced pull request {prName t.pullRepo t.mergePull} and holds no approval of its own"
  let newCode := t.mergePullHead == "" || t.mergePullHead != pr.head
  let restart := newCode || t.reruns.head?.any fun p =>
    let step := (stepAt t p).1
    step.phase == Reviewing || step.type == TypeReview
  let mut st := { st with s.tasks := putTask st.s.tasks ti
    { t with mergePull := t.pullNumber, mergePullHead := t.pullHead },
    s.pullRequest.approval := default, s.pullRequest.resetWhy := why }
  let place := rolePlace t Reviewer
  if place != 0 then
    let (row, found) := rowOf st.s.rows t.id place Reviewer
    if found && row.decision.state != "" then
      st := { st with s.rows := putRow st.s.rows { row with decision := takenBack row.decision } }
  return (true, tellMergerApproval (rerunAgain st ti why (stalePlaces st.s t newCode) restart) ti)

/-- The index in `linked` of the pull request `repo`#`number`. -/
def linkedIndex (linked : List PullRequest) (repo : String) (number : Int64) : Nat × Bool :=
  match linked.findIdx? (fun pr => pr.repo == repo && pr.number == number) with
  | some i => (i, true)
  | none => (0, false)

/-- The newest deciding review a pull request consumed, by GitHub's order. -/
def reviewFresh (pr : PullRequest) (rv : Review) : Bool :=
  rv.id == 0 || rv.submitted > pr.seenAt || rv.submitted == pr.seenAt && rv.id > pr.seenId

def seenBy (pr : PullRequest) (rv : Review) : PullRequest :=
  if rv.id == 0 || !reviewFresh pr rv then pr else { pr with seenAt := rv.submitted, seenId := rv.id }

/-- R13 v117: a review that decides a round (A1) and approves the head of the task's pull request sets its approval to
yes; an approving review of another head sets nothing. A request for changes resets an approval that reads yes
(`resetBy`), with no step stale: the round returns the task (A5(d)). -/
def startApproval (st : Stepping) (d : ReviewDecision) (rv : Review) : Stepping :=
  let pr := st.s.pullRequest
  if d.state == DecisionApproved then
    if d.head == "" || d.head != pr.head then st
    else { st with s.pullRequest.approval := { yes := true } }
  else if pr.approval.yes && (resetBy (.review rv)).isSome then
    { st with s.pullRequest.approval.yes := false,
              s.pullRequest.resetWhy := ((resetBy (.review rv)).getD ("", false)).1 }
  else st

/-- The decision `d` of a review of `pr` is written on each pull request of the round it decides (INFRA-3570 spec
v109, R27, "A review round"; the engine's `decideEach`): on `pr` itself, and, where `pr` is in the round, on each other
member of the round at the head it was given at (the rule sheet's W2: "Where that pull request is in the round, it also
decides each other member of the round at the same head"). The round is the engine's: the task's own pull request and
each linked one that merges in it, a linked draft not (`mergesInRound`, as `reviewRound` reads it; the engine's
`decideEach`, `workflow/review.go:1203-1207` at 3e5132c7). So a review of a linked draft decides that draft alone, and
no review decides a linked draft through its head. The task's own is the review step's row's, where Legion's own review
of the entry that stands, its task given, also moves the commit the step read (R11; R27, "The commit that a review
read"). Told marks stay with the run. -/
def decideEach (st : Stepping) (t : Task) (rv : Review) (d : ReviewDecision) (own : Bool) (li : Nat) (linked : Bool)
    (entry : Run) : Stepping := Id.run do
  let mut st := st
  let inRound := own || linked && mergesInRound (st.s.linked.getD li default) false
  let shares := fun (other : PullRequest) (member : Bool) =>
    inRound && member && d.head != "" && other.state == PullRequestOpen && other.head == d.head
  if own || shares st.s.pullRequest true then
    let place := rolePlace t Reviewer
    let row := rowAt st.s.rows t.id place Reviewer
    let mut row := { row with decision := { d with toldHead := row.decision.toldHead, toldState := row.decision.toldState,
                                                   told := row.decision.told, stuck := row.decision.stuck } }
    -- Only the entry that stands with its task given moves the commit (`Run.given`, the loader's
    -- `Given: run.Entry.Task != ""`, `corerun/workflowcore/load.go:666` on `origin/infra-3570/s3-review-round` at
    -- 8ebab77c; `reviewHistory` reads `given` for the same purpose). The store's generation clear empties the entry's
    -- task and keeps its number until the promotion raises the next entry (`record/store_generation.go:385-388` at
    -- 3e5132c7), so a review from before a re-admission that names the cleared entry is of another run and moves
    -- nothing (R27: "A review of another run moves nothing"; the deleted engine's `reviewedCommitStays`, which keeps
    -- the commit where the run holds no entry's task, `workflow/review.go:1262-1265` at 3e5132c7).
    if own && rv.byApp && rv.entry != 0 && rv.entry == entry.entry && entry.given then
      row := { row with reviewedHead := rv.head,
                        reviews := put row.reviews { claim := rv.claim, head := rv.head, entry := rv.entry }
                          fun x y => compare x.claim y.claim }
    st := { st with s.rows := putRow st.s.rows row }
  let mut i := 0
  for other in st.s.linked do
    if linked && i == li || shares other (mergesInRound other false) then
      let od := other.decision
      st := { st with s.linked := st.s.linked.set i { other with decision := { d with toldHead := od.toldHead,
                                                                                      toldState := od.toldState,
                                                                                      told := od.told, stuck := od.stuck } } }
    i := i + 1
  return st

/-- The review event (LEGION's Q5): who decides, of which run, and what it decides (INFRA-3570 spec v109, R27, "Who
decides", "A review of an earlier run", "A review round"; the round settles after, `roundAfter`), and the approval it
sets or resets (A1, A5(c), A5(d); Q3, N8; spec v117, R13). -/
def reviewOn (st : Stepping) (ti : Nat) (rv : Review) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let own := st.s.pullRequest.state != "" && rv.repo == st.s.pullRequest.repo && rv.number == st.s.pullRequest.number
  let (li, linked) := linkedIndex st.s.linked rv.repo rv.number
  if !own && !linked then return st
  let place := rolePlace t Reviewer
  let (entry, ran) := entryRun st.s.runs t.id place Reviewer
  -- A dismissal takes back the decisions its review gave and resets the approval (A5(c); Q3: "GitHub's stale-review
  -- dismissal included"; R13 v117: "a dismissal").
  if rv.state == "dismissed" then
    if rv.id == 0 then return st
    let mut st := st
    let row := rowAt st.s.rows t.id place Reviewer
    if row.decision.review == rv.id then
      st := { st with s.rows := putRow st.s.rows { row with decision := takenBack row.decision } }
    let mut i := 0
    for other in st.s.linked do
      if other.decision.review == rv.id then
        st := { st with s.linked := st.s.linked.set i { other with decision := takenBack other.decision } }
      i := i + 1
    if own then
      st := resetOn st ti (.review rv)
    return st
  if rv.state != DecisionApproved && rv.state != DecisionChangesRequested then return st
  let pr := if own then st.s.pullRequest else st.s.linked.getD li default
  -- A review of an earlier run decides nothing; one the review App posts while the step waits for its agent is
  -- consumed (R27, "A review of an earlier run"). A person's review with no submission time (`submitted` 0, which the
  -- decoder makes on purpose) has no time to read against the run's start, and counts as of this run, as the engine's
  -- `earlierRound` counts it (`review.SubmittedAt.IsZero()` answers not earlier).
  let consume := fun (st : Stepping) =>
    if own then { st with s.pullRequest := seenBy st.s.pullRequest rv }
    else { st with s.linked := st.s.linked.set li (seenBy pr rv) }
  if rv.byApp && t.wait == WaitAgent then return consume st
  if rv.byApp && rv.entry != 0 && ran && rv.entry != entry.entry then return st
  if !rv.byApp && rv.submitted != 0 && entry.raisedAt != 0 && rv.submitted + answerSkew < entry.raisedAt then return st
  if !reviewFresh pr rv then return st
  -- Who decides: the review Legion posted for the step's agent at the head its record holds, or a person with write
  -- access (R27, "Who decides"). Only a review that decides is consumed: one that decides nothing (a person without
  -- write access, a review the review App posted for another claim or for none) leaves the pull request's marks as they
  -- were, so a deciding review submitted before it and delivered after it still decides (S3 rule sheet W1(c): "newer
  -- than the newest deciding review already consumed"; R27: "Of two reviews that decide one run, the later one
  -- decides"; the engine refused the author before it consumed, `workflow/review.go:1111-1127` and `:1159` at
  -- 3e5132c7). Legion's own posted at a head the pull request has left is consumed and set aside at that head, and the
  -- round's undecided notice names it (W1(a); LEGION 2026-12-18 22:53Z, `Witnesses/LinkedOldHead.lean`).
  if rv.byApp then
    -- Under `review_on_github: comment` the reviewer's verdict at its completion decides its round, so no review of the
    -- review App decides, the reviewer's own included (Go `reviewOn`, `core/workflow/approval.go:563-567` at
    -- CoreDeletions-2's 20f9ea3c; #9843's rule, moved from the engine's `DecidesRound` into the core).
    if pr.commentReviews then return st
    let reviewer := reviewerClaim st.s t
    if reviewer == "" || rv.claim != reviewer then return st
    if rv.head != pr.head then
      let st := consume st
      let why := s!"it was submitted at {rv.head}, not the head {pr.head}"
      if own then
        let row := rowAt st.s.rows t.id place Reviewer
        if row.decision.state == "" then
          return { st with s.rows := putRow st.s.rows { row with decision.refused := why } }
      else if pr.decision.state == "" then
        -- The refusal is written on the linked pull request as the consumption just left it, so the newest deciding
        -- review it consumed stays marked (`seenAt`, `seenId`; INFRA-3570 spec v109, R27: "Of two reviews that decide
        -- one run, the later one decides, in GitHub's order"), as the task's own pull request keeps its marks here.
        let cur := st.s.linked.getD li default
        return { st with s.linked := st.s.linked.set li { cur with decision.refused := why } }
      return st
  else if !rv.canWrite then return st
  let st := consume st
  -- After the round, a request for changes resets the approval (R13 v117). At the merge it returns the task as R24
  -- says (A5(d); Q2: "that return leaves the merge, and the open retro keeps running"); before the merge its review step
  -- runs again at the merge (`resetApproval`); any other review decides nothing (N8). On work already on main it
  -- returns nothing: the failure is main's, and the reviewer is told so once (`tellRejection`; LEGION 2026-12-18
  -- 07:39Z, S3 rule 1: a request for changes on work already on main passes the step; 15:32Z). A review given while
  -- the task is held from its round's place decides that round as at a standing round (`roundHeld`; the engine's
  -- `reviewRoundStands`), and the release's retry settles it (`roundAfter`).
  if !roundStands t && !roundHeld t then
    if own && rv.state == DecisionChangesRequested && st.s.pullRequest.approval.yes then
      if standing t != Merging then
        return resetOn st ti (.review rv)
      if onMain t then
        return tellRejection (startApproval st default rv) t (rowAt st.s.rows t.id place Reviewer) 0 byOtherReview
      let st := startApproval st default rv
      let (merger, _) := entryRun st.s.runs t.id t.«at» Merger
      let st := clearReruns st ti
      return returnWork st ti 0 default rv.body default
        { (default : StepRecord) with task := t.id, place := t.«at», role := Merger, claim := merger.claim,
                                      entry := merger.entry }
    return st
  let d : ReviewDecision := { (default : ReviewDecision) with
    state := rv.state, head := rv.head, body := rv.body, person := !rv.byApp, review := rv.id, entry := entry.entry,
    base := rv.base }
  let st := decideEach st t rv d own li linked entry
  -- R13 v117: the review approves the own pull request where it decides it: its own review, or one of another member
  -- of the round at its head (W2; `decideEach`), never one of a linked draft.
  let own' := own || mergesInRound pr own && d.head != "" && st.s.pullRequest.state == PullRequestOpen &&
    st.s.pullRequest.head == d.head
  if own' then return startApproval st d rv
  return st

/-- A change of a pull request of the task, as the event carries it: the task's own (`State.ownsPullRequest`, which the core
derives from `State.PullRequest`; S1) takes the place of the state's, the fields the core alone writes kept (its
approval, why it last reset, the merger's mark and the reviews it consumed, LEGION's Q5), its approval resets where
the new head holds a new commit that is no merge of main (`resetOn`, R13 v117), and the merger is told what it now reads
(A8, `tellMerger`: a merge of main at the merge moves the merger's mark to the new head); a linked one takes its place
among `Linked`, its decision kept and taken back where it no longer stands at the head (INFRA-3570 spec v109, R27,
"Linked pull requests"; N5). -/
def changeOn (st : Stepping) (ti : Nat) (p : PullRequestEvent) : Stepping := Id.run do
  let pr := p.pullRequest
  let t := st.s.tasks.getD ti default
  if pr.task == t.id && st.s.pullRequest.task == t.id && st.s.ownsPullRequest pr then
    let moved := st.s.pullRequest.head != pr.head
    let (unbacked, st) := if moved || standing t == Merging then discardUnbackedApproval st t else (false, st)
    let old := st.s.pullRequest
    let st := { st with s.pullRequest := { pr with approval := old.approval, resetWhy := old.resetWhy,
                                                   mergerTold := old.mergerTold, seenAt := old.seenAt,
                                                   seenId := old.seenId } }
    let freshWork := p.newWork && moved
    let st := if freshWork then resetOn st ti (.change old st.s.pullRequest true) else st
    let fromHead := if freshWork then "" else old.head
    let st := if unbacked || moved && !p.newWork then carryLegacyApproval st ti fromHead unbacked else st
    return tellMergerApproval st ti
  let (li, found) := linkedIndex st.s.linked pr.repo pr.number
  if !found then return st
  let old := st.s.linked.getD li default
  let pr := { pr with decision := old.decision, seenAt := old.seenAt, seenId := old.seenId }
  let pr := if pr.decision.state != "" && !approvalStands pr false pr.decision.head then
    { pr with decision := takenBack pr.decision } else pr
  return { st with s.linked := st.s.linked.set li pr }

/-- The round obligation of the task at `ti` ends where it is open (`round ≠ 0`) and the round no longer runs
unanswered (INFRA-6532 spec R7, revised 2026-12-19), the negation of `openRound`'s guard: the round comes to wait on
GitHub's merge state (`roundWaits`; "A round that waits on GitHub's merge-state answer holds no obligation: it is on the
controller's hourly list", INFRA-3570 ask d5dc55fd), the task left its round (`roundStands` false: a decision at the
head moved or returned it, R7's "the round is answered by a decision at the head"), or the task no longer runs free at
it (`roundDue` false: a decision whose failed inputs return keeps it at its review waiting for their attestation). The
core moots that episode (kind `round`, `roundSubject`, the task's `round`) by `NoLongerWanted`, R7's moot close (the
leaf's one Close outcome of kind `round`, `answered`, is the reviewer's next report, which the composed route closes),
and clears the task's `round`; the composed route gives the table that Moot (`Daemon.coreEffect`). -/
def endRound (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.round != 0 && !(roundDue st ti && roundStands t && !roundWaits st.s t) then
    let st := (emit st { (default : Effect) with
      kind := EffectMoot
      moot := { kind := ObligationRound, subject := roundSubject st.s.issue t.id, episode := t.round,
                by_ := Core.NoLongerWanted } }).2
    { st with s.tasks := putTask st.s.tasks ti { t with round := 0 } }
  else st

/-- Frees the task to open another episode and returns the previous episode for the report to close. -/
def clearRound (st : Stepping) (ti : Nat) : Core.EffectID × Stepping :=
  if (st.s.tasks.getD ti default).round == 0 then (0, st)
  else ((st.s.tasks.getD ti default).round,
    { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with round := 0 } })

/-- The episode `clearRound` answers is the task's `round` (0 where it held none). -/
theorem clearRound_fst (st : Stepping) (ti : Nat) : (clearRound st ti).1 = (st.s.tasks.getD ti default).round := by
  unfold clearRound
  cases h : ((st.s.tasks.getD ti default).round == 0)
  · rfl
  · exact (by simpa using h : (st.s.tasks.getD ti default).round = 0).symm

/-- The stepping `clearRound` leaves: unchanged where the task held no episode, else the stepping the old `clearRound`
left, the task's `round` cleared and nothing else written. -/
theorem clearRound_snd (st : Stepping) (ti : Nat) :
    (clearRound st ti).2 =
      if (st.s.tasks.getD ti default).round == 0 then st
      else { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with round := 0 } } := by
  unfold clearRound
  cases h : ((st.s.tasks.getD ti default).round == 0) <;> rfl

/-- After a pull-request event, the round of the task at `ti` settles where it stands (INFRA-3570 spec v109, R27; the
engine's re-ask of the round at each fact), with `by_` the fact's summary, and then its obligation ends where the round
may no longer hold one (`endRound`: a round that waits on GitHub holds none). A read of GitHub's merge state ends a
deferred technical read first where the read itself answers it (R27, "A report at a conflicting head": "A read that
GitHub would merge from, or one that confirms the conflict once the head's checks concluded, ends that wait"), so the
round tells its undecided notice once: the read answers `MERGEABLE`, or it answers `CONFLICTING` at the head the record
holds conflicting (`conflictRound`) with the head's checks concluded. At a read of the merge state the event's pull
request is the read's (`changeOn` put it in place), so its `mergeability` is this read's answer; the conflict the record
already held is not enough, since a read that answers `UNKNOWN` keeps that mark and confirms nothing (the engine's
`decide`, `workflow/review.go:310-329, 424`).

The core asks no read of the merge state here, at any fact (CoreDeletions-2's 4acf7572; Go `approval.go:676-701` at
ee7c1f79): the engine's `askMergeState` asks each read a fact owes until S3b moves the read request to the core
(`read_merge_state`), and two askers would read GitHub twice. -/
def roundAfter (st : Stepping) (ti : Nat) (by_ : String) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let mut st := st
  if !st.s.lingers then
    let place := rolePlace t Reviewer
    let mut row := rowAt st.s.rows t.id place Reviewer
    let pr := st.s.pullRequest
    let standingRound := roundStands t
    let view := if t.wait == WaitVerifying then { t with wait := "" } else t
    let readEnds := roundStands view && by_ == CauseMergeState && taskOwnsApproval t pr && deferredFor row pr &&
      (pr.mergeability == MergeabilityMergeable ||
        conflictRound pr && pr.mergeability == MergeabilityConflicting && pr.headChecks == HeadChecksConcluded)
    if readEnds then
      row := withoutDeferred row
      st := { st with s.rows := putRow st.s.rows row }
    if standingRound then
      let (word, writer) := handoffOf Reviewing
      let word := if writer != row.role then "" else word
      let (entry, _) := entryRun st.s.runs t.id place Reviewer
      let (ended, worked) := endingOf st.s { view with «at» := place } Reviewing row entry
      st := settleRound st ti row (summaryOf by_) st.«at»
        { word, version := row.version, role := row.role, session := row.session, head := row.commit,
          verdict := row.verdict, summary := row.summary, body := row.report } ended worked
    else if readEnds then
      let round := reviewRound st.s view row st.«at»
      return if round.outcome == .roundStuck then tellStuck st t row round (summaryOf by_) else st
  return endRound st ti

/-- GitHub reviews are not workflow verdicts and must not reach round settlement. -/
def roundEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if p.cause == CauseReview then return (s, [])
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if p.cause == CauseDeferredReviewExpired then
    let pr := p.pullRequest
    let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
    if s.lingers || !taskOwnsApproval t pr || !deferredFor row pr then return (s, [])
    let row := withoutDeferred row
    let st : Stepping := { s := { s with rows := putRow s.rows row }, effects := [], «at» }
    let st := if owedMergeForward st.s pr Reviewing then st else tellDeferredReviewExpired st t row «at»
    return (st.s, st.effects)
  if roundOnly p.cause && !roundStands t && !roundHeld t then
    let pr := p.pullRequest
    let view := { t with wait := "" }
    let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
    let answers := p.cause == CauseMergeState && taskOwnsApproval t pr && deferredFor row pr &&
      (pr.mergeability == MergeabilityMergeable ||
        conflictRound pr && pr.mergeability == MergeabilityConflicting && pr.headChecks == HeadChecksConcluded)
    if t.wait != WaitVerifying || s.lingers || !roundStands view || !s.ownsPullRequest pr || !answers then
      return (s, [])
  if standing t == Implementing then
    return pullRequestEvent s «at» p
  let st : Stepping := { s, effects := [], «at» }
  let st := changeOn st ti p
  let st := if onMain t && stepsPassed t then st else roundAfter st ti p.cause
  return (st.s, st.effects)

/-- Go's `Step` at a `pull_request` event: the implementing gate's own event, or the widened one (S3). -/
def pullRequestStep (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  if p.cause == CauseReview then (s, [])
  else
    let st : Stepping := { s, effects := [], «at» }
    let st := match taskIndex s.tasks p.task with
      | (ti, true) => (resetForReplacement st ti).2
      | (_, false) => st
    let (s', effects) := if p.cause == "" then pullRequestEvent st.s «at» p else roundEvent st.s «at» p
    (s', st.effects ++ effects)

/-- The task `id` runs at `place` and waits for nothing: the one case where a report behind its role's entry sends
that entry again (LEGION, 2026-12-16 16:31Z, on INFRA-6532's finding that the re-owe reached a task waiting for its
agent while another task held it). A task in any wait — for its agent, its children, an attestation or a join — gets
the refusal alone, and the release of its wait owes a fresh entry. -/
def runsFreeAt (tasks : List Task) (id : String) (place : Int64) : Bool :=
  (taskIndex tasks id).2 && (tasks.getD (taskIndex tasks id).1 default).state == TaskRunning &&
    (tasks.getD (taskIndex tasks id).1 default).wait == "" && (tasks.getD (taskIndex tasks id).1 default).«at» == place

/-- Go's `runsStep`: the task `t`, running at `step` at its place, runs that step: it does not wait for its agent (a
held start, which raises no run while the agent is busy), and no start of it there is owed above the run the record
holds there (`supersedingEntry`: a refused start, whose run the record does not hold). LEGION's decision of
2026-12-19 (#10082 design row 3, option (iii)): a task whose owed start has no run makes no role current, as main,
which stops such a task, never counts it. A task that runs no run and is owed nothing (a carried task) still runs its
step. -/
def runsStep (s : State) (t : Task) (place : Int64) (step : LineStep) : Bool :=
  let entry := (entryRun s.runs t.id place step.role).1.entry
  t.wait != WaitAgent && supersedingEntry s.owed t.id place step.role entry == entry

/-- The phase alone does not authorize completion at a different place or against another task's run
(`core/workflow/step.go:883–891,936–964`). -/
def reportPlaced (s : State) (t : Task) (place : Int64) (r : Report) : Bool :=
  !activePlace t t.id t.«at» ||
    (activePlace t t.id place && (!(stepAt t place).2 || runsStep s t place (stepAt t place).1) &&
      (!(reportedRun s r).2 || (reportedRun s r).1.role != r.role ||
        activePlace t (reportedRun s r).1.task (reportedRun s r).1.place))

/-- Go's `runsAt` (doc.go): some running task stands at `p` with `role` on its place and runs that step (`runsStep`). -/
def runsAt (s : State) (p : Phase) (role : String) : Bool := Id.run do
  for t in s.tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && t.state == TaskRunning && step.phase == p && step.role == role && runsStep s t t.«at» step then
      return true
  return false

/-- The role or its run can identify a review even when the report uses `StepPhase`. -/
def effectiveReview (t : Task) (place : Int64) (entry : Run) (r : Report) : Bool :=
  r.role == Reviewer || (stepAt t place).1.type == TypeReview || entry.reviewType

def completionLinked (decides : Bool) (initial : List PullRequest) (t : Task) (entry : Run)
    (decision : ReviewDecision) : List PullRequest := Id.run do
  if !decides || !roundStands t || entry.role != Reviewer || !worksLinks t then return initial
  let mut linked := initial
  for read in entry.linkedPulls do
    let (i, found) := linkedIndex linked read.repo read.number
    if found && read.head != "" then
      let pr := linked.getD i default
      let d := { takenBack pr.decision with
        state := decision.state, head := read.head, body := decision.body, entry := entry.entry }
      linked := linked.set i { pr with decision := d }
  return linked

/-- A completion replaces the decision but preserves the round's notification deduplication marks. -/
def reviewDecision (old : ReviewDecision) (entry : Run) (r : Report) : ReviewDecision :=
  { takenBack old with
    state := if r.verdict == VerdictFail then DecisionChangesRequested else DecisionApproved,
    head := r.commit, body := r.body, entry := entry.entry }

def rerunEntryRaised (s : State) (t : Task) (place : Int64) (entry : Run) : Bool :=
  !s.agentWaiters.any (fun w => w.task == t.id && w.place == place) &&
    !s.owed.any (fun o => o.task == t.id && o.place == place && o.role == entry.role && o.entry > entry.entry)

def reviewRefusal (ran : Bool) (entry : Run) (r : Report) (raised : Bool := true) :
    Option (Int64 × String × String) :=
  if !ran || !entry.given || r.claim == "" || r.claim != entry.claim then
    some (403, "VERDICT_CALLER_FORBIDDEN", "only the claim of the running review step can report its verdict")
  else if entry.entry == 0 || r.entry != entry.entry || !raised then
    some (409, "HANDOFF_STALE_ENTRY", "this verdict is not of the review step's current run")
  else if r.commit == "" then
    some (400, "VERDICT_COMMIT_REQUIRED", "a review verdict must name the commit it reviewed")
  else if r.verdict != VerdictPass && r.verdict != VerdictFail then
    some (400, "REVIEWER_VERDICT_REQUIRED", "a review completion must report approve or changes")
  else none

def reviewAlreadyDecided (decides : Bool) (d : ReviewDecision) (entry : Run) : Bool :=
  decides && d.entry == entry.entry && d.state != "" && d.review == 0 && !d.person

def reviewAlreadyDecidedWords (d : ReviewDecision) : String :=
  let verdict := if d.state == DecisionChangesRequested then "changes" else "approve"
  s!"This review run already recorded {verdict} at commit {d.head}. A new verdict requires a new review run. Nothing was recorded."

def reviewAdmission (reviews ran decides : Bool) (row : Row) (entry : Run) (r : Report) (raised : Bool := true) :
    Option (Int64 × String × String) :=
  match if reviews then reviewRefusal ran entry r raised else none with
  | some refusal => some refusal
  | none =>
    if reviewAlreadyDecided decides row.decision entry then
      some (409, "REVIEW_ALREADY_DECIDED", reviewAlreadyDecidedWords row.decision)
    else none

def reportReturnSite (t : Task) (place : Int64) (rerun reviews current : Bool) (r : Report) : Int64 :=
  if rerun && reviews && r.verdict == VerdictFail then place
  else if current then t.«at»
  else stepOfRole t r.role

def reviewPullMoved (pr : PullRequest) (entry : Run) : Bool :=
  entry.pullRequest != 0 && entry.pullRequest != pr.number

def reviewHeadMoved (pr : PullRequest) (r : Report) : Bool :=
  pr.state != "" && pr.head != "" && (r.commit != pr.head || pr.state == PullRequestOpen && codeOnItsWay pr)

def reviewBasisRefusal (decides : Bool) (pr : PullRequest) (entry : Run) (r : Report)
    (bound : Bool := true) : Option (String × String) :=
  if decides && (!bound || reviewPullMoved pr entry) then
    some ("REVIEW_PULL_REQUEST_MOVED", "the review run names a different pull request; nothing was recorded")
  else if decides && reviewHeadMoved pr r then
    some ("REVIEW_HEAD_MOVED",
      s!"the review reported {r.commit}, but that is no longer the pull request's standing head; nothing was recorded")
  else none

def reviewRow (decides : Bool) (row : Row) (entry : Run) (r : Report) : Row :=
  if decides then { row with decision := reviewDecision row.decision entry r } else row

def completionPull (decides : Bool) (pr : PullRequest) (task : String) (r : Report) : PullRequest :=
  if decides && pr.state != "" && pr.task == task && pr.head == r.commit then
    if r.verdict == VerdictPass then { pr with approval := { yes := true, head := r.commit } }
    else { pr with approval := default, resetWhy := "the reviewer requested changes" }
  else pr

def completionApproval (decides : Bool) (pr : PullRequest) (task : String) (r : Report) : Approval :=
  (completionPull decides pr task r).approval

/-- The report would write the row of an acceptance (INFRA-3570 S4, the acceptance report guard): the place of the
row it resolved (`row`: the reporting task's, or, through the role's highest-entry run, another task's) is an
Accepting step on that task's line. Only the owner's sign-off completes an acceptance's row, so a worker's report to
it is refused, whatever its role, active or not. The row of the reporting task reads that task; only the fallback
reads the other task by its id (Go's `report`, `core/workflow/step.go`). -/
def writesAcceptance (s : State) (t : Task) (row : Row) : Bool :=
  let u := if row.task == t.id then t else (taskOf s.tasks row.task).1
  let (step, ok) := stepAt u row.place
  ok && step.phase == Accepting

/-- Go's `report` (`step.go`). It tests no key Applied holds and no write of the route: the runner's contracts make
both unreachable (LEGION, 2026-12-18 23:12Z, INFRA-6532 (a) and (b)), all cited at 0d2156a2.

- The key: the report's `key` is the runner's event key (`ReportOf(key, fact)`, `corerun/workflowcore/report.go:16-17`,
  called with the apply's key at `completion.go:41`). The runner answers a key an earlier apply spent with that apply's
  stored result, `Repeat`, before it loads or steps anything (`corerun/apply.go:198-206`), and a report spends its key
  exactly where the step added it to `applied` (`Spent`, `workflowcore.go:198-212`). The loader leaves `applied` empty
  (`load.go:34-37`). So no step meets a key `applied` holds, and the retry against `applied` (`step.go:81-86`) is gone.
- The write: `ReportOf` sets `Write` to `WriteWritten` or leaves it `WriteNone` (`report.go:22-24`), so the
  refusals of `key_reused` and `failed` (`step.go:87-92`) are gone with those values, and with them every read of
  `Write`: the copy's `Report` holds no such field (`Types.lean`). -/
def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  if r.returnTo < 0 then
    return refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo)
  if r.serving == 0 then
    let (ti, found) := taskIndex s.tasks r.task
    if found then
      return servesNoRun st (s.tasks.getD ti default) r
  else if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := reportPlace s t r
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let (entry, ran) := if place == 0 then roleEntryRun s.runs r.role else (entry, ran)
  if place == 0 && ran then
    row := rowAt s.rows entry.task entry.place r.role
  let reviews := effectiveReview t place entry r
  let mut worker := entry.claim
  let (_, ok) := stepAt t place
  if ok && !ran then
    worker := claimOf s t place
  if t.id != "" && worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  -- LEGION 2026-12-19 04:37:14Z (#10082 design row 3): a report read against a run whose entry is below a start the
  -- core owes the task at that place and role is of a superseded run (the owed start's run the record does not hold,
  -- its role or model gone): refused, unspent, as main, whose stop ends that run, never takes it.
  let superseding := supersedingEntry s.owed t.id place r.role entry.entry
  if superseding > entry.entry then
    return refuse st 409 "HANDOFF_RUN_SUPERSEDED" (runSupersededWords s.issue r.role stands entry.entry superseding)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      let (step, _) := stepAt t entry.place
      let owed : Owe := { (default : Owe) with
        claim := r.claim, role := entry.role, task := entry.task, place := entry.place, phase := step.phase,
        entry := entry.entry, movedBack := entry.movedBack }
      if runsFreeAt s.tasks entry.task entry.place then
        if owes s.owed r.claim entry then
          st := (emit st { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
        else
          st := owe st EffectOweEntry owed
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  -- S3 (LEGION, 2026-12-17 23:31Z, point 2): the report of a stale step that runs again in place while its task stands
  -- at its merge is taken at its own place.
  let rerun := stands == Merging && t.state == TaskRunning && place != t.«at» && t.reruns.head? == some place && ran &&
    entry.given
  if !rerun && reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands || rerun
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if writesAcceptance s t row then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  let lateReview := current && lateReviewReport s t row entry r
  let decides := reviews && current && !lateReview
  if let some (status, code, words) := reviewAdmission reviews ran decides row entry r
      (!rerun || rerunEntryRaised s t place entry) then
    return refuse st status code words
  if r.returnTo > 0 then
<<<<<<< HEAD
    let site := reportReturnSite t place rerun reviews current r
    let words := returnRefusal s.issue t site reported r.returnTo
||||||| merged common ancestors
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
=======
    let words := returnRefusal s.issue t place reported r.returnTo
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  let bound := !rerun || t.mergePull == 0 || entry.pullRequest == t.mergePull && taskOwnsApproval t s.pullRequest
  if let some (code, words) := reviewBasisRefusal decides s.pullRequest entry r bound then
    return refuse st 409 code words
  row := reviewRow decides row entry r
  let decision := row.decision
  let attestingPlace := if rerun then place else t.«at»
  let (kept, code, words) := attestationOfAt s t row entry r attestingPlace current lateReview
  if code != "" then
    return refuse st 409 code words
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if takes && r.body == "" then
    return refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word)
  if !takes && r.body != "" then
    return refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue)
  let endsRetro := current && stands == Retro
  if endsRetro && r.rating == 0 && r.mustRate then
    return refuse st 400 "PLAN_RATING_REQUIRED" (ratingRequiredWords (completionOfWords reported s.issue))
  if !endsRetro && r.rating != 0 then
    return refuse st 400 "PLAN_RATING_UNEXPECTED" (ratingUnexpectedWords (completionOfWords reported s.issue))

<<<<<<< HEAD
  row := { row with reviews := reviewHistory s t row r.role }
||||||| merged common ancestors
  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
=======
  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row }
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  row := if decides then reviewedHead s row entry r else row
  st := { st with s.linked := completionLinked decides s.linked t entry decision,
                  s.pullRequest := completionPull decides s.pullRequest t.id r }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  let deferred := current && s.pullRequest.task == t.id && technicalReadOwed s t row
  if deferred then
    row := { row with decision.deferred := deferredStuck s.pullRequest row }
  st := { st with s.rows := putRow st.s.rows row }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == entry.task && o.place == entry.place && o.role == r.role &&
    o.entry == entry.entry) Core.Advanced
  if current && s.attests then
    st := keepAttestations st ti r kept
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
      st := mergerCompleted st r entry
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return settleStep st
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report,
                             record := row.record }
  if lateReview then
    let (run, _) := reportedRun s r
    st := tellLateReview st ti run.entry carried row
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role,
          claim := row.claim, entry := entry.entry, record := row.record } }).2
    return settleStep st
  let phase := if rerun then (stepAt t place).1.phase else stands
  let (ended, worked) := endingOf s (if rerun then { t with «at» := place } else t) phase row entry
  let pr := s.pullRequest
<<<<<<< HEAD
  -- A step that runs again in place at the merge records its pass and moves nothing, at every phase (LEGION
  -- 2026-12-17 23:31Z, point 2: "a pass records and moves nothing, a fail returns the task as R24 says"): its pass is
  -- `rerunPassed`, never `moveOn`, so the task does not leave its merge while a rerun is owed (16:27Z).
  let answeredRound := if phase == Reviewing then t.round else 0
  if phase == Planning || phase == Retro then
    st := if rerun then rerunPassed st ti place worked else moveOn st ti carried ended worked
  else if phase == Implementing then
||||||| merged common ancestors
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
=======
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if implementationCompletion t stands r.verdict then
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
<<<<<<< HEAD
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if rerun then
      st := rerunPassed st ti place worked
||||||| merged common ancestors
      st := tellPullRequestAtAnotherHead st t r.commit pr
=======
      st := tellPullRequestAtAnotherHead st t row pr
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
<<<<<<< HEAD
  else if phase == Testing || phase == StepPhase then
||||||| merged common ancestors
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
=======
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead row entry r) }
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.verdict == VerdictPass then
      st := if rerun then rerunPassed st ti place worked else moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      if rerun && onMain t then
        -- At a rerun in place at the merge, on work already on main, R7's "its step passes" means that run passes
        -- (LEGION 2026-12-18 15:32Z (b)): the failure is main's, nothing returns, and the next stale step runs.
        st := rerunPassed st ti place worked
      else
        if rerun then
          -- A fail of a step that runs again at the merge returns the task as R24 says (point 2); the return leaves
          -- the merge (Q2), and the approval reads no.
          st := clearReruns st ti
        st := returnWork st ti r.returnTo carried "" ended worked
  else if phase == Reviewing then
    st := settleRound (clearRound st ti).2 ti row byCompletion «at» carried ended worked r.returnTo
    st := endRound st ti
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  -- The deferred technical read is the one read of GitHub's merge state the core asks (4acf7572; Go `step.go:295-299` at
  -- ee7c1f79); every other read stays the engine's (`askMergeState`) until S3b moves the read request.
  if deferred then
    st := (emit st { (default : Effect) with
      kind := EffectReadMergeState
      read := { repo := pr.repo, number := pr.number } }).2
  return settleAnsweredRound st (roundSubject s.issue t.id) answeredRound
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
    (st.s, st.effects)

  settleAnsweredRound (st : Stepping) (subject : String) (answeredRound : Core.EffectID) : State × List Effect :=
    let st := settleAttestations st
    let st := if answeredRound == 0 then st else
      (emit st { (default : Effect) with
        kind := EffectClose
        close := { kind := ObligationRound, subject, episode := answeredRound, outcome := Core.Answered } }).2
    (st.s, st.effects)

/-- One pass of the held starts from the stepping `st` (Go's start loop of `agentAvailable`, `agent_wait.go:245-285` on
S3's line `infra-3570/s3-review-round`): each held start of the generation that may start (`agentWaitReady`), in queue
order, starts. -/
def startPass (st : Stepping) (generation : Int64) (point : Option WorkPoint) : Stepping := Id.run do
  let mut st := st
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    let wrongPoint := point.any fun p => p.episode != w.episode || p.subject != agentWaitSubject st.s.issue w
    if w.episode == 0 || w.generation != generation || invalidAgentWait st.s w != "" || wrongPoint ||
        !agentWaitReady st.s i then
      i := i + 1
      continue
    let (ti, _) := taskIndex st.s.tasks w.task
    let t := st.s.tasks.getD ti default
    -- S3 (point 3): a stale step's held start starts at its own place; its task stays at its merge.
    let rerun := rerunWaits t w.place
    let step := (stepAt t (if rerun then w.place else t.«at»)).1
    let close : Core.Close := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
                                outcome := Core.Started }
    st := (emit st { (default : Effect) with kind := EffectClose, close }).2
    st := removeAgentWait st i
    if rerun then
      let st' := enterReady st { t with «at» := w.place } step w.claim w.start.movedBack w.start.report w.start.reason
        default true w.start.failed
      st := { st' with s.tasks := st.s.tasks }
      continue
    let t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (holds, st') := holdsStart st t w.start.movedBack w.start.report default w.start.reason
    st := st'
    if holds then
      st := rememberHeldRetroAgent st t.id
      continue
    let t := st.s.tasks.getD ti default
    st := enterReady st t step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
      w.start.fresh
  return st

/-- A pass from `before` to `after` freed a running agent: an occupant `before` holds is not among `after`'s. A start
puts its task's occupant in place of the one the task held (`rememberRunningAgent`, by task), so S3's start of a stale
step at its own place, whose task waits for nothing and may hold an agent, frees that agent. -/
def freesAgent (before after : State) : Bool :=
  before.runningAgents.any fun o => !after.runningAgents.contains o

/-- LEGION's ruling of 2026-12-19 11:23:24Z (INFRA-6532, on the merge of S3 with #10082's head 878283a5): the start
pass runs again while a pass freed an agent, so a held start the pass went past while its agent was busy starts once
a later start in the same pass freed that agent. A pass that frees no agent, or starts nothing, is the last. Each pass
that runs again started at least one held start, so the queue is shorter by one at least (`agentWaiters.length`, the
measure; `startPasses_enough`), and `fuel` past the queue's length is never spent. -/
def startPasses (generation : Int64) (point : Option WorkPoint) : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let st' := startPass st generation point
    if freesAgent st.s st'.s && st'.s.agentWaiters.length < st.s.agentWaiters.length then
      startPasses generation point fuel st'
    else st'

def agentAvailable (s : State) (at_ : Core.Time) (generation : Int64)
    (point : Option WorkPoint) : State × List Effect := Id.run do
  if generation != s.generation then return (s, [])
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if point.isNone then
    let mut i := 0
    for _ in s.agentWaiters do
      let w := st.s.agentWaiters.getD i default
      if w.episode != 0 then
        let by_ := invalidAgentWait st.s w
        if by_ != "" then
          st := mootAgentWait st i by_
          continue
      i := i + 1
  if st.s.lingers then return (st.s, st.effects)
  st := startPasses generation point (st.s.agentWaiters.length + 1) st
  return (st.s, st.effects)

/-- Go's `awaitAgent` (`agent_wait.go`), the core's answer to a start the engine hands it (its `Start`
door), free or busy. Its guard is unchanged: the start's task runs at its place and the step there is
the start's Role, Phase and Claim; where a valid core-owned wait of that task, place and Generation
stands, nothing changes. Where the core already owes a start of that task at that place and role on
that claim, nothing changes either: that owe is the live start, and judging it again would send the
same work twice. Otherwise the core decides as a move's entry decides (`enter`): where no claim of
the agent holds it and no earlier waiter does (`agentBusy`), it owes the start at once, as the
release of its wait owes it (`agentAvailable`: `enterReady` with `fromAgentWait`); else it waits for
the agent as before. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t start.place
  if !ok || t.«at» != start.place || t.state != TaskRunning || step.role != start.role || step.phase != start.phase ||
      claimOf s t start.place != start.claim then
    return (s, [])
  let mut since := at_
  for w in s.agentWaiters do
    if w.generation != s.generation || w.task != t.id || w.place != t.«at» then
      continue
    if w.episode != 0 && invalidAgentWait s w == "" then
      return (s, [])
    if w.episode == 0 then
      since := w.since
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if !startBusy s t step start.claim then
    if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
      return (s, [])
    st := enterReady st t step start.claim start.movedBack start.report start.reason default true start.failed
      start.fresh
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

/-! ## The move back, the retry and the lost worker

Go's `requests.go`: the three requests the workflow core takes, each a rule of the core and no hold. A move back
(`backward`) is a return of the task its requester works:
it is judged by the report's place check and moves by the report's return, and a move by an attesting step returns its
own task alone. A retry (`retry`) is the one restart of a step's worker: it re-sends the entry the step stands on, or
keeps the start held for a busy agent, fresh where it asks for a fresh session. A lost worker (`workerLost`) owes the
entry of its claim's step again, with its open, so the issue's architect is told while no session works it. -/

/-- Go's `noPlan`: the issue holds no plan rows: its one task has no id. -/
def noPlan (s : State) : Bool := s.tasks.length == 1 && (s.tasks.getD 0 default).id == ""

/-- Go's `mergeTask`: the first task whose line holds the merge, which a move back that reads no other task is of; 0
where none does (the engine's `mergingScopeOn`, whose error is the guard's refusal here). -/
def mergeTask (tasks : List Task) : Nat := Id.run do
  let mut i := 0
  for t in tasks do
    if t.line.any (fun step => step.phase == Merging) then
      return i
    i := i + 1
  return 0

/-- Go's `claimRunTask`: the task of `claim`'s run of the highest entry, "" where it runs none. -/
def claimRunTask (runs : List Run) (claim : String) : String := Id.run do
  if claim == "" then return ""
  let mut latest : Option Run := none
  for run in runs do
    if run.claim == claim && latest.all (fun l => run.entry > l.entry) then
      latest := some run
  match latest with
  | some run => return run.task
  | none => return ""

/-- Go's `actStanding`: where a task stands for an act on it, as the engine's scope reads it (`TaskScope.at`): a
passed task, which waits for its attestation, stands done. -/
def actStanding (t : Task) : Phase := if t.state == TaskPassed then Done else standing t

/-- Go's `backwardScope`: the index of the task a move back is of, and its refusal (`code` "" for none): the owner's,
from accepting, on the task it names or the one task there; a phase worker's on the task its route names, else the
task of its claim's run; else the task that merges. An issue with no plan rows is its one task. -/
def backwardScope (s : State) (b : Backward) : Nat × Refusal := Id.run do
  if noPlan s then
    if b.task != "" then
      return (0, { status := 409, code := "TASK_NOT_AT_PHASE", words := taskOfNoPlanWords s.issue b.task })
    return (0, default)
  if b.role == Architect then
    if b.task != "" then
      let (ti, ok) := taskIndex s.tasks b.task
      if !ok then
        return (0, { status := 409, code := "TASK_NOT_AT_PHASE", words := taskNotAtPhaseWords s.issue b.task "" Accepting })
      let stands := actStanding (s.tasks.getD ti default)
      if stands != Accepting then
        return (0, { status := 409, code := "TASK_NOT_AT_PHASE", words := taskNotAtPhaseWords s.issue b.task stands Accepting })
      return (ti, default)
    let ids := (s.tasks.filter fun t => actStanding t == Accepting).map (·.id)
    if ids.length == 1 then
      return ((taskIndex s.tasks (ids.headD "")).1, default)
    if ids.length > 1 then
      return (0, { status := 409, code := "TASK_REQUIRED", words := taskRequiredWords s.issue ids Accepting })
    return (mergeTask s.tasks, default)
  let task := if b.task != "" then b.task else claimRunTask s.runs b.by_
  if task != "" then
    let (ti, ok) := taskIndex s.tasks task
    if ok then return (ti, default)
  return (mergeTask s.tasks, default)

/-- Go's `earlierPlaces`: the places from `p` on of the steps `line` holds, each the place after the one before, that
run as `to` and are positive places before `at`, lowest first. -/
def earlierFrom («at» : Int64) (to : Phase) : List LineStep → Int64 → List Int64
  | [], _ => []
  | step :: rest, p => (if step.phase == to && 0 < p && p < «at» then [p] else []) ++ earlierFrom «at» to rest (p + 1)

/-- A repeated destination phase is ambiguous. Return its two nearest earlier places in plan order. -/
def backwardPlace (t : Task) (stands to : Phase) : Int64 × List Int64 :=
  if !(stepAt t t.«at»).2 || (stepAt t t.«at»).1.phase != stands then (0, [])
  else
    let found := earlierFrom t.«at» to t.line 1
    if found.length == 1 then (found.headD 0, [])
    else if found.length >= 2 then (0, found.drop (found.length - 2))
    else (0, [])

/-- Go's `backwardReturnFits`: the step `n` a move back names is an earlier step of `t`, which stands at a step of a
plan: where `backwardReturnRefusal` answers no words. -/
def backwardReturnFits (t : Task) (n : Int64) : Bool :=
  t.id != "" && t.«at» != 0 && (stepAt t t.«at»).2 && !(n > stepCount t) && n < t.«at»

/-- Go's `backwardReturnRefusal`: the report's place check (`returnRefusal`) of a move back that names step `n`, read
at the place `t` stands at, in the move's own words: "" where `n` is an earlier step of `t`.
A task of a plan at no act stands at no step. Each step is named as the engine's `returnStep`
names it: by its plan's word (`stepWord`), and in the list of the task's steps as its plan writes it, with its key
(`stepListWord`, `plan.Words`). -/
def backwardReturnRefusal (issue : String) (t : Task) (stands : Phase) (n : Int64) : String := Id.run do
  if t.id != "" && t.«at» == 0 then
    return backwardAtNoActWords n t.id issue
  if t.id == "" then
    return backwardReturnNoPlanWords n issue
  if !(stepAt t t.«at»).2 then
    let mut words : List String := []
    let mut p : Int64 := 1
    for step in t.line do
      if isStepPlace t p then
        words := words ++ [stepListWord step]
      p := p + 1
    return backwardReturnNoStepWords n t.id issue stands (" ".intercalate words)
  let site := t.«at»
  let mut sent := s!"step {site} ({stepWord (stepAt t site).1})"
  if (stepAt t site).1.phase == Retro then
    sent := "retro"
  else if (stepAt t site).1.phase == Merging then
    sent := "merge"
  let steps := stepCount t
  if n > steps then
    return backwardReturnPastWords n t.id issue steps sent
  else if n >= site then
    return backwardReturnNotBeforeWords n (stepWord (stepAt t n).1) t.id issue sent
  return ""

/-- Go's `moveBack`: the move back of the task at `ti` to `target`, as the end of a failed step's return moves it
(`returnWork`), with no return of the inputs: its count of returns raised
once, the place entered moved back with the move's reason, and the run it left ended failed, returned to `target`. -/
def moveBack (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (ended : Notice) (worked : StepRecord) :
    Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  t := { t with wait := "", «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true default reason ended
  st := (emit st { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := target } }).2
  return st

/-- What a move back decides: a refusal, which changes nothing, or the index of the task it moves and the place it
moves that task to. A refusal by a fence against a record that moved since its requester read it, or of a claim that
does not work the step (Go's `backwardFenced`), is unspent, so the same request is judged again (`Refusal.unspent`);
every other refusal spends its fact (Go's `backwardRefused`). -/
inductive BackwardJudged where
  | refused (r : Refusal)
  | applied (ti : Nat) (target : Int64)
  deriving DecidableEq, Repr, Inhabited

/-- Go's `backwardRoles`: the roles running the step `t` stands at, as the move back's guard reads them: the role of
that step where `t` runs there, at a place of `stands`; none else. -/
def backwardRoles (t : Task) (stands : Phase) : List String :=
  if (stepAt t t.«at»).2 && t.state == TaskRunning && (stepAt t t.«at»).1.phase == stands then
    [(stepAt t t.«at»).1.role]
  else []

/-- Go's `backwardEntry`: the run a move back of `role` is of: the role's run at the place of `t` its step stands at,
else the role's run of the highest entry. -/
def backwardEntry (s : State) (t : Task) (role : String) : Run × Bool :=
  if rolePlace t role == 0 then roleEntryRun s.runs role else entryRun s.runs t.id (rolePlace t role) role

/-- Go's `backwardWorker`: the claim that works the step a move back of `role` is of. -/
def backwardWorker (s : State) (t : Task) (role : String) : String :=
  if (backwardEntry s t role).2 then (backwardEntry s t role).1.claim else claimOf s t (rolePlace t role)

/-- Go's `backwardGuard`: the guard of a move back of the task at `ti` to `target`, `two` the two nearest earlier
places that run as step where `to` is step and is no one place, in the engine's order (`backwardRefusal`, then
`backward`'s own refusals): a target named; two earlier steps that run as step; an earlier place that serves the move;
the requester running the task's step; the task's work not on main (no step changes a task
whose work is on main, except to close it; read by the copy's one predicate of it, `onMain`, which is also true of a
task whose passed head a person merged outside its pull request, so
`MergedNeverBack.NoneSentBack` holds of the move back too); the tree not lingering; a worker's move of the entry its
role stands on, by the claim that works the step. The two earlier steps are named by their plans' words (`stepWord`),
as the engine's `backwardRefusal` names them. -/
def backwardGuard (s : State) (b : Backward) (ti : Nat) (target : Int64) (two : List Int64) : BackwardJudged :=
  let t := s.tasks.getD ti default
  let stands := actStanding t
  let roles := backwardRoles t stands
  if b.to == "" then .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardNoToWords b.role s.issue }
  else if two.length == 2 && roles.length > 0 then
    .refused
      { status := 409, code := "BACKWARD_REFUSED",
        words := backwardTwoWords t.id s.issue (two.headD 0) (stepWord (stepAt t (two.headD 0)).1) (two.getLastD 0)
          (stepWord (stepAt t (two.getLastD 0)).1) stands b.to (theRoles roles) }
  else if target == 0 && two.length != 2 then
    .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardUnservedWords stands b.to b.role s.issue }
  else if !roles.contains b.role then
    .refused
      { status := 409, code := "BACKWARD_REFUSED",
        words := backwardNotTheRoleWords stands s.issue
          (if roles.length == 0 then "no role's" else theRoles roles ++ "'s") b.role b.to }
  else if onMain t then
    .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardMergedWords b.role s.issue b.to }
  else if s.lingers then
    .refused { status := 409, code := "TREE_LINGERING", words := backwardLingeringWords s.tree b.role b.to s.issue }
  else if b.entry != 0 && b.entry < (backwardEntry s t b.role).1.entry then
    .refused
      { status := 409, code := "BACKWARD_REFUSED",
        words := backwardStaleWords s.issue b.role stands (backwardEntry s t b.role).1.entry b.entry }
  else if b.role != Architect && b.by_ != "" && t.id != "" && backwardWorker s t b.role != "" &&
      b.by_ != backwardWorker s t b.role then
    .refused
      { status := 409, code := "BACKWARD_REFUSED",
        words := backwardNotTheWorkerWords b.by_ b.role s.issue (backwardWorker s t b.role), unspent := true }
  else .applied ti target

/-- Go's `backwardJudge`: what a move back (`request_backward_move`) decides. The architect's is fenced on the
generation and the run of accepting its route read; its ownership is the runner's common fence.
Then the task is read (`backwardScope`), a parent waiting on its children refused, and the
step `returnTo` names judged by the report's place check, else the one earlier place that runs
as `to`; then the guard (`backwardGuard`). The step `returnTo` names is named by its plan's word (`stepWord`), as the
engine's `backwardReturn` names it. -/
def backwardJudge (s : State) (b : Backward) : BackwardJudged :=
  if b.role == Architect && b.generation != 0 && b.generation != s.generation then
    .refused
      { status := 409, code := "BACKWARD_STALE_GENERATION",
        words := backwardStaleGenerationWords s.issue b.generation s.generation, unspent := true }
  else if b.role == Architect && b.run != s.openStep then
    .refused
      { status := 409, code := "BACKWARD_STALE_ENTRY", words := backwardStaleEntryWords s.issue b.run s.openStep,
        unspent := true }
  else if (backwardScope s b).2.code != "" then .refused (backwardScope s b).2
  else
    let ti := (backwardScope s b).1
    let t := s.tasks.getD ti default
    let stands := actStanding t
    if stands == AwaitingChildren then
      .refused { status := 409, code := waitingOnChildren, words := waitingRefusalWords s t b.role }
    else if b.returnTo > 0 && b.to != "" then
      if !backwardReturnFits t b.returnTo then
        .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardReturnRefusal s.issue t stands b.returnTo }
      else if (stepAt t b.returnTo).1.phase != b.to then
        .refused
          { status := 409, code := "BACKWARD_REFUSED",
            words := backwardReturnPhaseWords b.returnTo b.returnTo (stepWord (stepAt t b.returnTo).1) t.id
              (stepAt t b.returnTo).1.phase b.to }
      else backwardGuard s b ti b.returnTo []
    else backwardGuard s b ti (backwardPlace t stands b.to).1 (backwardPlace t stands b.to).2

/-- Go's `applyBackward`: a move back of the task at `ti` to `target` that nothing refuses. A move out of the retro or
the merge first carries the open defects of the task's generation (`carry_defects`, before the start that names them);
the task returns to the place (`moveBack`), its owner is told the
phase-finished notice in the move's words, and the reason is posted on the issue, but where the move holds the start
for the issue's open children: there the wait, named by the move's words, stands in for the move. A move back out of
the merge ends no retro beside it. -/
def applyBackward (st : Stepping) (ti : Nat) (target : Int64) (b : Backward) : Stepping :=
  let s := st.s
  let t := s.tasks.getD ti default
  let stands := actStanding t
  let here := (stepAt t t.«at»).1
  let ending := endingOf s t stands (rowAt s.rows t.id t.«at» here.role) (backwardEntry s t b.role).1
  let toPhase := (stepAt t target).1.phase
  let ended := { ending.1 with summary := "", verdict := "", why := backwardNoticeWords toPhase here.role b.reason }
  let st := { st with s.movedAt := st.«at» }
  let st := if stands == Retro || stands == Merging then
      (emit st { (default : Effect) with
        kind := EffectCarryDefects, step := { (default : StepRecord) with task := t.id, place := t.«at», role := here.role } }).2
    else st
  let st := moveBack st ti target b.reason ended ending.2
  if (st.s.tasks.getD ti default).state == TaskAwaitingChildren then st
  else (emit st { (default : Effect) with
    kind := EffectPost, message := { to := "", role := b.role, body := backwardMoveReason stands toPhase b.role b.reason } }).2

/-- Go's `backward`: a move back (`request_backward_move`): its refusal changes nothing, else it moves
(`applyBackward`). -/
def backward (s : State) («at» : Core.Time) (b : Backward) : State × List Effect :=
  match backwardJudge s b with
  | .refused r => refuse { s, effects := [], «at» } r.status r.code r.words r.unspent
  | .applied ti target =>
    let st := applyBackward { s, effects := [], «at» } ti target b
    (st.s, st.effects)

/-- Go's `retryRole`: the role a retry reads as the one working `t`'s `step`: the retro's role, the implementer, for a
parent held for its children, which waits before its retro on either line (the retro at its own place, and beside the
merge, where it stands at its merge); else the step's own role. -/
def retryRole (t : Task) (step : LineStep) : String :=
  if t.state == TaskHeldForChildren then Implementer else step.role

/-- Go's `retryScope`: the task a retry is of: the task it names, else the task of its claim's run of its role of the
highest entry, else the first task whose step at its place its role works (`retryRole`: running, or held before its
retro); else the first task, whose works check refuses it. -/
def retryScope (s : State) (r : Retry) : Nat := Id.run do
  if r.task != "" then
    let (ti, ok) := taskIndex s.tasks r.task
    if ok then return ti
  if r.claim != "" then
    let mut latest : Option Run := none
    for run in s.runs do
      if run.claim == r.claim && run.role == r.role && latest.all (fun l => run.entry > l.entry) then
        latest := some run
    if let some run := latest then
      let (ti, ok) := taskIndex s.tasks run.task
      if ok then return ti
  let mut i := 0
  for t in s.tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && (t.state == TaskRunning || t.state == TaskHeldForChildren) && retryRole t step == r.role then
      return i
    i := i + 1
  return 0

/-- What a retry or a lost worker decides: a refusal, which changes nothing; nothing; the start of the task at `ti`
held again from `since` as `start`; `o`, the entry its step stands on, owed with its open, or re-sent where the core
owes it already; the start of the task at `ti`'s step entered as a move enters it, fresh where `fresh`, where no run of
that step was ever entered; or, for a lost worker at its bound, no owe and the issue's architect told that the restarts
stopped. `lost`, where set, is the point of the lost worker the core keeps (`State.lostWorkers`), with a re-owe or a
stop, and `limit` the bound it was judged under. -/
inductive Restart where
  | refused (status : Int64) (code words : String)
  | nothing
  | rehold (ti : Nat) (start : Owe) (since : Core.Time)
  | reowe (o : Owe) (lost : Option LostWorker)
  | resend (o : Owe)
  | enter (ti : Nat) (fresh : Bool) (reason : String)
  | stopped (o : Owe) (lost : LostWorker) (limit : Int64)
  /-- A retry whose step an open child holds: the start of the task at `ti` held for the children, `reason` the
  retry's. -/
  | awaitChildren (ti : Nat) (reason : String)
  deriving DecidableEq, Repr, Inhabited

/-- The points of a lost worker of `p`'s claim at `p`'s task, place and entry (Go's condition in `lostAtRun` and
`keepLost`). -/
def sameRun (q p : LostWorker) : Bool :=
  q.claim == p.claim && q.task == p.task && q.place == p.place && q.entry == p.entry

/-- Go's `lostAtRun`: the number of the points the state keeps of lost workers of `p`'s claim at `p`'s task, place and
entry, whenever each fell: the count has no time window, since a worker that never reaches ready fails about hourly,
its supervisor holding each restart until the oldest of the claim's failed launches is an hour old. A new run of the
step counts from none. -/
def lostAtRun (s : State) (p : LostWorker) : Int64 :=
  Int64.ofNat (s.lostWorkers.filter fun q => sameRun q p).length

/-- Go's `keepLost`: adds the point `p`, where set, to the lost workers the state keeps, numbered after every point the
state keeps of the same claim at the same task, place and entry (`LostWorker.n`). -/
def keepLost (st : Stepping) : Option LostWorker → Stepping
  | none => st
  | some p =>
    let n := st.s.lostWorkers.foldl (fun n q => if sameRun q p && q.n ≥ n then q.n + 1 else n) p.n
    { st with s.lostWorkers := st.s.lostWorkers ++ [{ p with n }] }

/-- Go's `restartOut`: what a retry's or a lost worker's decision does. A start held again is held as a hand-off of a
busy agent's start holds it (`awaitAgent`): the task's owes at its place and role withdrawn, its running agent
forgotten, and the start waiting for its agent (`waitAgent`), whose earlier wait it ends. A lost worker's re-owe and
stop keep its point first. -/
def restartOut (s : State) («at» : Core.Time) : Restart → State × List Effect
  | .refused status code words => refuse { s, effects := [], «at» } status code words
  | .nothing => (s, [])
  | .rehold ti start since =>
    let t := s.tasks.getD ti default
    let step := (stepAt t t.«at»).1
    let st := mootOwed { s, effects := [], «at» } (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role)
      Core.EntrySuperseded
    let st := forgetRunningAgent st t.id
    let st := waitAgent st t step start since
    (st.s, st.effects)
  | .reowe o lost =>
    let st := keepLost { s, effects := [], «at» } lost
    let st := owe st EffectOweEntry o
    (st.s, st.effects)
  | .resend o =>
    let st := (emit { s, effects := [], «at» } { (default : Effect) with kind := EffectOweEntry, owe := { o with resent := true } }).2
    (st.s, st.effects)
  | .enter ti fresh reason =>
    let st := Workflow.enter { s, effects := [], «at» } (s.tasks.getD ti default) false default reason default fresh
    (st.s, st.effects)
  | .stopped o lost limit =>
    let st := keepLost { s, effects := [], «at» } (some lost)
    let st := (emit st { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := s.owner, kind := NoticeRestartsStopped, task := o.task, place := o.place, role := o.role,
        phase := o.phase, why := restartsStoppedWords s.issue o limit } }).2
    (st.s, st.effects)
  | .awaitChildren ti reason =>
    let t := s.tasks.getD ti default
    let step := (stepAt t t.«at»).1
    let st := Workflow.awaitChildren { s, effects := [], «at» } ti t false default
      { (default : Notice) with phase := step.phase, role := step.role, why := reason } reason
    (st.s, st.effects)

/-- Go's `heldStartIn`: over the held starts `ws`, the last of generation `gen`, task `task` and place `place`: the
time it waits since, the start it holds, and whether it is a core-owned start held fresh; `acc` where none is. -/
def heldStartIn (gen : Int64) (task : String) (place : Int64) :
    List AgentWaiter → Core.Time × Owe × Bool → Core.Time × Owe × Bool
  | [], acc => acc
  | w :: ws, acc => heldStartIn gen task place ws
      (if w.generation == gen && w.task == task && w.place == place then
        (w.since, w.start, w.episode != 0 && w.start.fresh)
      else acc)

/-- Go's `heldStart`: the wait the task `t` holds for its agent at its place in the state's generation, as a retry reads
it: the time it waits since, the start it holds, and whether that start is a core-owned start held fresh; where none
stands, the retry's time and a start of `worker` with the retry's reason. -/
def heldStart (s : State) (t : Task) (worker reason : String) («at» : Core.Time) : Core.Time × Owe × Bool :=
  heldStartIn s.generation t.id t.«at» s.agentWaiters («at», { (default : Owe) with claim := worker, reason }, false)

/-- Go's `stepWorker`: the claim that works `t`'s step of `role` at its place: the claim of its run there, else the
claim its line gives. -/
def stepWorker (s : State) (t : Task) (role : String) : String :=
  if (entryRun s.runs t.id t.«at» role).2 then (entryRun s.runs t.id t.«at» role).1.claim else claimOf s t t.«at»

/-- Go's `retryOwe`: the entry `t`'s step of the retry's role stands on, owed again to its worker, with the retry's
reason and Fresh. -/
def retryOwe (s : State) (t : Task) (step : LineStep) (r : Retry) : Owe :=
  { (default : Owe) with
    claim := stepWorker s t r.role, role := r.role, task := t.id, place := t.«at», phase := step.phase,
    entry := (entryRun s.runs t.id t.«at» r.role).1.entry, movedBack := (entryRun s.runs t.id t.«at» r.role).1.movedBack,
    reason := r.reason, fresh := r.fresh }

/-- Go's `retryJudge`: what the one restart of the worker of a step decides.
The role must work the task's step (`PHASE_NOT_RESTARTED`), as `retryRole` reads it; a parent held
before its retro is refused as its hold says, to the implementer, on either line; a lingering tree moves nothing; a retry
asked for one claim is refused where another claim
works the step now. A start held for a busy agent stays held: a fresh retry holds it again fresh, from the time it waits
since, where it was not fresh (Fresh := old ∨ new), and a plain retry, or a fresh one of a start held fresh, changes
nothing. A task that runs free at its step has the entry its step stands on owed again to the step's worker, raising no
entry: re-sent where the core owes it already, so one owe stands for it, else owed with its open, fresh where the retry
asks for a fresh session (`Owe.fresh`, which the sessions core reads at the start). Where no run of that step was ever
entered (a store from before runs), the retry owes the step's start as a move's entry does (`enter`: a new entry, its
owe with its open, fresh as the retry asks), as the engine's restart of the phase did.
An open child that holds the step's phase holds the retried start for the children first (`childrenHold`,
`awaitChildren`), its reason the retry's, as the engine's retry of the phase did. A task that waits for its join or its
attestation is refused. -/
def retryJudge (s : State) («at» : Core.Time) (r : Retry) : Restart :=
  let ti := retryScope s r
  let t := s.tasks.getD ti default
  let step := (stepAt t t.«at»).1
  let works := (stepAt t t.«at»).2 && retryRole t step == r.role &&
    (t.state == TaskRunning || t.state == TaskHeldForChildren)
  if s.outOfWorkflow || !works then .refused 409 "PHASE_NOT_RESTARTED" (phaseNotRestartedWords r.role s.issue (stoodAt t))
  else if t.state == TaskHeldForChildren then .refused 409 "HELD_FOR_CHILDREN" (retryHeldParentWords s t)
  else if s.lingers then .refused 409 "TREE_LINGERING" (restartLingeringWords s.tree r.role s.issue)
  else if r.claim != "" && isIssueKey s.issue && stepWorker s t r.role != r.claim then
    .refused 409 "PHASE_NOT_RESTARTED" (stepMovedWords r.role s.issue (stepWorker s t r.role) r.claim)
  else if t.wait == WaitAgent then
    if !r.fresh || (heldStart s t (stepWorker s t r.role) r.reason «at»).2.2 then .nothing
    else .rehold ti { (heldStart s t (stepWorker s t r.role) r.reason «at»).2.1 with
        claim := claimOf s t t.«at», role := step.role, task := t.id, place := t.«at», phase := step.phase, fresh := true }
      (heldStart s t (stepWorker s t r.role) r.reason «at»).1
  else if !runsFreeAt s.tasks t.id t.«at» then
    .refused 409 "PHASE_NOT_RESTARTED" (phaseNotRestartedWords r.role s.issue (stoodAt t))
  else if childrenHold { s, effects := [], «at» } t step.phase then .awaitChildren ti r.reason
  else if !(entryRun s.runs t.id t.«at» r.role).2 || (entryRun s.runs t.id t.«at» r.role).1.entry == 0 then
    .enter ti r.fresh r.reason
  else if owes s.owed (stepWorker s t r.role) (entryRun s.runs t.id t.«at» r.role).1 then
    .resend (retryOwe s t step r)
  else .reowe (retryOwe s t step r) none

/-- Go's `retry`. -/
def retry (s : State) («at» : Core.Time) (r : Retry) : State × List Effect := restartOut s «at» (retryJudge s «at» r)

/-- Go's `lostRun`: the run of `w`'s claim in `w`'s role of the highest entry. -/
def lostRun (s : State) (w : WorkerLost) : Option Run := Id.run do
  let mut latest : Option Run := none
  for run in s.runs do
    if run.claim == w.claim && run.role == w.role && latest.all (fun l => run.entry > l.entry) then
      latest := some run
  return latest

/-- Go's `workerLostJudge`: the session of a step's worker ended with none running at `at`:
where its claim's run is the one the step stands on, at a place of that role where the task runs free, and the
core owes no task for that entry, the entry is owed again to the claim with its open, so the obligation of a task owed
to a desired worker with no running session stands, told to the issue's architect. Each such end is a
point the core keeps (`State.lostWorkers`): once `w.limit` of them, this one counted, fall at that claim's run,
whenever each fell, the entry is not owed again, and the architect is told that the restarts stopped. A limit of 0 bounds
nothing. Nothing else changes: no hold, no new entry, and in a lingering tree or an issue out of the workflow nothing at
all. -/
def workerLostJudge (s : State) («at» : Core.Time) (w : WorkerLost) : Restart :=
  if s.lingers || s.outOfWorkflow || w.claim == "" then .nothing
  else match lostRun s w with
    | none => .nothing
    | some run =>
      let t := s.tasks.getD (taskIndex s.tasks run.task).1 default
      if run.entry == 0 || (entryRun s.runs run.task run.place w.role).1.entry != run.entry ||
          !runsFreeAt s.tasks run.task run.place || owes s.owed w.claim run || !(stepAt t run.place).2 ||
          (stepAt t run.place).1.role != w.role then .nothing
      else
        let o : Owe := { (default : Owe) with
          claim := w.claim, role := w.role, task := run.task, place := run.place, phase := (stepAt t run.place).1.phase,
          entry := run.entry, movedBack := run.movedBack }
        let point : LostWorker :=
          { claim := w.claim, task := run.task, place := run.place, entry := run.entry, «at», n := 1 }
        if w.limit > 0 && lostAtRun s point + 1 ≥ w.limit then .stopped o point w.limit
        else .reowe o (some point)

/-- Go's `workerLost`. -/
def workerLost (s : State) («at» : Core.Time) (w : WorkerLost) : State × List Effect :=
  restartOut s «at» (workerLostJudge s «at» w)

/-- Go's `stepStanding` (`settle.go`). -/
def stepStanding (t : Task) : Int64 × Bool :=
  if (t.state != TaskRunning && t.state != TaskHeld) || t.wait != "" then (0, false)
  else if !(stepAt t t.«at»).2 then (0, false)
  else (t.«at», true)

/-- Go's `runOver` (`core/workflow/settle.go:206-227` at c2101c3a): `starting` is the place a start runs again, where a
settle before a start names one. Since c2101c3a the loader no longer marks the run of an ordinary stale step
`retroOpen` (`corerun/workflowcore/settle_inputs.go:52-58`, `rerunOpen` deleted), so the allowance below alone keeps
that run, under the standing and linger checks: a lingering tree whose merge cannot land ends it
(`TestSettleEndsOrdinaryRerunWhenMergeCannotLand`; `Faults/RerunRunMarked.lean`). -/
def runOver (s : State) (r : OpenRun) (starting : Option StartPlace) : Bool :=
  if starting.any (fun p => r.task == p.task && r.place == p.place) then true
  else if r.retroOpen then false
  else if r.generation != s.generation then true
  else
    let (ti, ok) := taskIndex s.tasks r.task
    if !ok then true
    else
      let t := s.tasks.getD ti default
      let (place, stands) := stepStanding t
      -- The run of the stale step that runs again in place while the task stands at its merge (its first rerun place)
      -- is not over (Go `settle.go` runOver at CoreDeletions-2's fa84a527; S3OnMain's finding of 2026-12-20 11:25Z).
      let rerun := stands && (stepAt t place).1.phase == Merging && t.reruns.head? == some r.place
      if !stands || place != r.place && !rerun then true
      else s.lingers && ((stepAt t place).1.phase != Merging || s.mergeCannotLand)

/-- Go's `endedInStep` (`settle.go`): an end_step of `r`'s task and place among the first `settled`
effects, those written before `endOverRuns` began. -/
def endedInStep (st : Stepping) (r : OpenRun) (settled : Nat) : Bool :=
  r.generation == st.s.generation && (st.effects.take settled).any fun e =>
    e.kind == EffectEndStep && e.step.task == r.task && e.step.place == r.place

/-- Go's `restarts` in `endOverRuns` (`settle.go`): `r` is the run a start of `starting` runs again at its own entry
(the engine's `startAgainAt`, the rule LEGION accepted at 2026-12-17T02:45Z): of `starting`'s task, place, role and
entry, that entry not 0. The new run carries the entry, so its owed task stays owed. -/
def restartsEntry (starting : Option StartPlace) (r : OpenRun) : Bool :=
  starting.any fun p =>
    p.entry != 0 && r.task == p.task && r.place == p.place && r.role == p.role && r.entry == p.entry

/-- Go's `endOverRuns` (`settle.go`). -/
def endOverRuns (st : Stepping) (starting : Option StartPlace) : Stepping := Id.run do
  let settled := st.effects.length
  let mut st := st
  let mut kept : List OpenRun := []
  for r in st.s.openRuns do
    if !runOver st.s r starting then
      kept := kept ++ [r]
      continue
    if endedInStep st r settled then
      continue
    if r.entry > 0 && !restartsEntry starting r then
      st := mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd
    st := (emit st { (default : Effect) with
      kind := EffectEndStep
      step := { (default : StepRecord) with
        task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
        result := ResultStopped, generation := r.generation } }).2
  if kept.length != st.s.openRuns.length then
    st := { st with s.openRuns := kept }
  return st

/-- Go's `lastReport` (`settle.go`). -/
def lastReport (s : State) (t : Task) : Handoff :=
  let place := stepCount t
  let (step, ok) := stepAt t place
  if !ok then default
  else
    let row := rowAt s.rows t.id place step.role
    let (word, writer) := handoffOf step.phase
    let word := if writer != step.role then "" else word
    { word, version := row.version, role := row.role, session := row.session, head := row.commit,
      verdict := row.verdict, summary := row.summary, body := row.report, record := row.record }

/-- Go's `releaseHeldRetro` (`settle.go`). -/
def releaseHeldRetro (st : Stepping) : Stepping := Id.run do
  if st.s.outOfWorkflow || st.s.lingers || st.s.treeWaits then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !(stepAt t t.«at»).2 || t.state != TaskHeldForChildren then
      continue
    if !(heldBefore t).2 then
      continue
    let (hold, holds) := retroHoldOf st.s t
    if holds then
      st := holdRetro st ti t hold default
      continue
    let t := { t with state := TaskRunning, retroHeldMovedBack := false }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := { st with s.movedAt := st.«at» }
    st := enter st t false (lastReport st.s t) "" default
  return st

/-- Go's `joinCarried` (`settle.go`). -/
def joinCarried (st : Stepping) : Stepping := Id.run do
  if st.s.lingers then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    let (step, ok) := stepAt t t.«at»
    if !ok || t.state != TaskRunning || t.wait != WaitJoin || !t.joinUnqueued || t.agentHeldByChildren then
      continue
    let t := { t with joinUnqueued := false }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := (emit st { (default : Effect) with
      kind := EffectJoin
      join := { (default : Join) with
        task := t.id, attempt := t.joinAttempt, role := step.role, place := t.«at», phase := step.phase,
        carried := true } }).2
  return st

/-- Go's `passMoved` (`settle.go`): `t`'s pass went stale: `t` passed or waits at its merge's gate
(`waitsAtMergeGate`), a read of its own joined head, the head of its last own pass, stands (`readStands`), and a commit
that is no merge of main moved its own pull request off that head (`movedFrom`), so no read of that head makes it
current (`passedHeadCurrent`) and its steps run again. -/
def passMoved (s : State) (t : Task) : Bool :=
  (t.state == TaskPassed || waitsAtMergeGate t) && readStands s t && movedFrom t t.joinedHead

/-- Go's `returnsLacking`: the settle's last pass returns task `t` of `s`: the plan attests, the tree does not linger,
`t`'s own pull request did not merge to main (it would stand as on main, `standsOnMain`, or as merged at the merge's
gate, `mergeAttested`), and `t` passed or waits for attestation at that gate. The pass returns it when its head
lacks an input, or when it implements and either cannot be read or its pass went stale (`passMoved`). -/
def returnsLacking (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    (readLacksInput s t || implements t && unreadable s t || implements t && passMoved s t)

/-- Go's `rejoinsUnread`: the settle's last pass rejoins task `t` of `s` (`rejoinAttester`: a new join, its own step
runs again): the plan attests, the tree does not linger, `t`'s own pull request did not merge to main (it stands as on
main and holds no task, or as merged at the merge's gate), `t` passed, or merges and waits for attestation at the
merge's gate, implements nothing, and either cannot be read or its pass went stale (`passMoved`). -/
def rejoinsUnread (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    !implements t && (unreadable s t || passMoved s t)

/-- Go's `lackingWhy`: what the return of `t` of `s` carries to its implementer, as the task `u` the stepping holds of
its id. Where its head's read lacks inputs (`readLacksInput`), its joined head and each input that head does not
contain (`lackingInputs`), which the start names for its implementer to merge; where its pass went stale
(`passMoved`), its joined head and the head its pull request moved to (`moved`); else no read can serve it
(`unreadable`): its passed head, marked as having no run in this generation (`unread`). -/
def lackingWhy (s : State) (t u : Task) : FailedInput :=
  if readLacksInput s t then
    { (default : FailedInput) with task := t.id, place := t.«at», input := t.id, head := u.joinedHead,
                                   lacking := lackingInputs s t }
  else if passMoved s t then
    { (default : FailedInput) with task := t.id, place := t.«at», input := t.id, head := u.joinedHead, moved := t.pullHead }
  else
    { (default : FailedInput) with task := t.id, place := t.«at», input := t.id, head := u.passedHead, unread := true }

/-- Go's `forwardWaits` (`settle.go`): the head at which a pass of `t` waits for the read of whether only merges of main
lead from it to the head `t`'s open pull request holds (`forwardDue`), and whether one does: on a plan that attests,
in a tree that does not linger, of a task whose work is not on main, its joined head where it passed or waits at its
merge's gate (the gate reads it, `passedHeadCurrent`), and its review's approved head where it waits for its
attestation at a review (the settle reads it, `settleAttestations`). -/
def forwardWaits (s : State) (t : Task) : String × Bool :=
  if !s.attests || s.lingers || onMain t then ("", false)
  else if t.state == TaskPassed || t.state == TaskRunning && waitsAtMergeGate t then
    (t.joinedHead, forwardDue t t.joinedHead)
  else if t.state != TaskRunning || t.wait != WaitAttestation || !(stepAt t t.«at»).2 ||
      (stepAt t t.«at»).1.phase != Reviewing then ("", false)
  else
    let step := (stepAt t t.«at»).1
    let row := rowAt s.rows t.id t.«at» step.role
    if !approvedOnReport row then ("", false)
    else (row.decision.head, forwardDue t row.decision.head)

/-- Go's `returnLacking`, the settle's last pass: each task of the state the pass begins with (`s0`) that the pass
returns (`returnsLacking`) goes back to its last implementation step by the return of a failed input (`returnInput`):
it runs again, its count of returns raised, and its start, the ordinary start of that step, is owed or held carrying
its own head as the one that failed, so its implementer brings the input in, or makes the head the current generation
can read. A task that merges reaches its gate again only through a read of its new head. If a task in `s0`
verifies, the pass holds an eligible return instead. An eligible rejoin with a nonempty line goes through
`rejoinAttester`. A task whose own pull request merged to main stays. If neither branch is selected, the pass
asks a due read of whether only merges of main lead to the task's pull request head, once per step. -/
def returnLacking (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      if aTaskVerifies s0.tasks then
        st := waitVerifying st (taskIndex st.s.tasks t.id).1
      else
        st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if rejoinsUnread s0 t && !u.line.isEmpty then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
    else if (forwardWaits s0 t).2 then
      st := readForward st t (forwardWaits s0 t).1
  return st

/-- A stale step is started by an owe, a held start or an open run in the current generation. -/
def rerunStarted (s : State) (t : Task) (place : Int64) : Bool :=
  s.owed.any (fun o => o.task == t.id && o.place == place) ||
    s.agentWaiters.any (fun w => w.generation == s.generation && w.task == t.id && w.place == place) ||
    s.openRuns.any (fun r => r.generation == s.generation && r.task == t.id && r.place == place)

/-- One task of Go's `oweCarriedReruns`: the task at `ti`, standing at its merge with reruns, whose first stale step
nothing starts in the state's generation (`rerunStarted`), has that step started again in place (`oweRerun`, as the
merge's entry owes it), with the approval's last reset as its reason. -/
def oweCarriedRerun (st : Stepping) (ti : Nat) : Stepping :=
  let (reset, next) := resetForReplacement st ti
  if reset then next else
    let t := st.s.tasks.getD ti default
    match t.reruns.head? with
    | none => st
    | some place =>
      if standing t != Merging || rerunStarted st.s t place then st
      else oweRerun st ti t.rerunWhy

/-- Go's `oweCarriedReruns` (`settle.go` at ee7c1f79; CHECK's S3OnMain finding of 2026-12-20 18:16Z): a re-admission
carries a task's reruns into a new generation, while the end of the old generation's runs and of its held and owed
starts (`endOverRuns`, the agent wait's withdrawal) leaves none of the rerun's own starts standing, so without this the
task stays idle at its merge with its merger told to hold. Each task in turn (`oweCarriedRerun`); a start keeps every
task as it stood, so each reads its task as the pass began. -/
def oweCarriedReruns (st : Stepping) : Stepping :=
  (List.range st.s.tasks.length).foldl oweCarriedRerun st

/-- Release verification waits, settle sign-offs and attestations, end spent runs, release held retros, restart
carried joins and reruns, then return work whose input read cannot be served. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (oweCarriedReruns (joinCarried (releaseHeldRetro
    (endOverRuns (settleAttestations (releaseVerifying st)) none))))
  (st.s, st.effects)

/-- Go's `settleStart` (`settle.go`): the run end alone, before a start runs `starting` again. -/
def settleStart (s : State) (at_ : Core.Time) (starting : StartPlace) : State × List Effect :=
  let st := endOverRuns { s, effects := [], «at» := at_ } (some starting)
  (st.s, st.effects)

/-- The indices of the tasks that stand at their owner's acceptance (`taskStandingOf`), in task order. -/
def acceptingTasks (s : State) : List Nat :=
  (List.range s.tasks.length).filter fun i => taskStandingOf s (s.tasks.getD i default) == Accepting

/-- The task a sign-off of `task` acts on, "" where the call names none, as the engine's `actScope` finds it
(`workflow/scope.go:752-798`): its index, or the refusal's code and words. A named task of a run with no plan rows (the
loader's one task with no id), a named task the plan does not hold, or one that stands elsewhere: TASK_NOT_AT_PHASE; no
named task and none at the acceptance: SIGNOFF_OUTSIDE_ACCEPTING, naming the issue's standing (engine.go:3948-3949);
no named task and two or more there: TASK_REQUIRED. -/
def signOffTaskOf (s : State) (task : String) : Except (String × String) Nat :=
  if task != "" then
    if s.tasks.length == 1 && (s.tasks.getD 0 default).id == "" then
      .error ("TASK_NOT_AT_PHASE", taskOfNoPlanWords s.issue task)
    else if !(taskIndex s.tasks task).2 then
      .error ("TASK_NOT_AT_PHASE", taskNotAtPhaseWords s.issue task "" Accepting)
    else if taskStandingOf s (s.tasks.getD (taskIndex s.tasks task).1 default) != Accepting then
      .error ("TASK_NOT_AT_PHASE",
        taskNotAtPhaseWords s.issue task (taskStandingOf s (s.tasks.getD (taskIndex s.tasks task).1 default)) Accepting)
    else .ok (taskIndex s.tasks task).1
  else
    match acceptingTasks s with
    | [] => .error ("SIGNOFF_OUTSIDE_ACCEPTING", signOffOutsideWords s.issue (issueStanding s))
    | [i] => .ok i
    | ids => .error ("TASK_REQUIRED", taskRequiredWords s.issue (ids.map fun i => (s.tasks.getD i default).id) Accepting)

/-- The task whose start the issue's wait on its open children holds: the first task awaiting its children. -/
def waitOwner (s : State) : Task :=
  (s.tasks.find? (·.state == TaskAwaitingChildren)).getD default

/-- The SIGNOFF_JOIN_WAITING words: the owner signed off task `task` at its acceptance while its step waits for the join
of its needs (Go's `signOffJoinWaitingWords`, `core/workflow/words_signoff.go`). -/
def signOffJoinWaitingWords (task issue : String) : String :=
  s!"task {task} of {issue} stands at accepting, and the task waits for the join of its needs; sign it off once that join lands; this sign-off changed nothing"

/-- The judgement of the owner's sign-off of `task`, "" where the call names none, in the engine's order (Go's
`signOffJudged`, `core/workflow/signoff.go`): a refusal's code and words, or "" and the index of the task it accepts.
First the issue's wait on its open children (WAITING_ON_CHILDREN, `waitingRefusal`, where the issue stands in
awaiting_children); then the task (`signOffTaskOf`); then a task whose step waits for the join of its needs
(SIGNOFF_JOIN_WAITING: the move would clear the wait, so the merge and the retro would start on a branch that never
took the needs' work; LEGION, 2026-12-19 11:10:53Z); then the first hold on the acceptance (`acceptanceHoldOf`). -/
def signOffJudged (s : State) (task : String) : String × String × Nat :=
  if issueStanding s == AwaitingChildren then
    (waitingOnChildren, signOffWaitingWords s.issue (waitOwner s) s.openChildren, 0)
  else
    match signOffTaskOf s task with
    | .error (code, words) => (code, words, 0)
    | .ok ti =>
      if (s.tasks.getD ti default).wait == WaitJoin then
        ("SIGNOFF_JOIN_WAITING", signOffJoinWaitingWords (s.tasks.getD ti default).id s.issue, ti)
      else if (acceptanceHoldOf s).2.2 then
        ((acceptanceHoldOf s).1,
          signOffHoldWords (acceptanceHoldOf s).1 s.issue (acceptanceHoldOf s).2.1 (heldAcceptanceBack (s.tasks.getD ti default)),
          ti)
      else ("", "", ti)

/-- The acceptance's row of `t` signed off at `at_`: the row as the state holds it, completed at `at_` where it holds no
completion. -/
def signedOffRow (s : State) (t : Task) (at_ : Core.Time) : Row :=
  let row := rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role
  if row.completed == 0 then { row with completed := at_ } else row

/-- The owner's sign-off of `task` (`EventSignOff`, INFRA-6532 S4; Go's `signOff`, `core/workflow/signoff.go`):
refused, 409, by its judgement (`signOffJudged`), changing nothing but the effect counter; otherwise the acceptance's
row completes at the event's time, keeping a completion it holds (the store's `MarkSignedOff` keeps the first moment),
and the attestation settle runs (`settleAttestations`), each of its rounds beginning with the settle's sign-off pass: one
rule, with one guard, for the event and the `Settle`. An acceptance that is the task's first step accepts no step's
report and hands on none (`acceptedReport`). -/
def signOff (s : State) (at_ : Core.Time) (task : String) : State × List Effect :=
  let j := signOffJudged s task
  if j.1 != "" then refuse { s, effects := [], «at» := at_ } 409 j.1 j.2.1
  else
    let t := s.tasks.getD j.2.2 default
    let st := settleAttestations
      { s := { s with rows := putRow s.rows (signedOffRow s t at_) }, effects := [], «at» := at_ }
    (st.s, st.effects)

/-- Go's `Step`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestStep s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settle s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else if e.kind == EventSignOff then signOff s e.«at» e.signOffTask
  else if e.kind == EventBackward then backward s e.«at» e.backward
  else if e.kind == EventRetry then retry s e.«at» e.retry
  else if e.kind == EventWorkerLost then workerLost s e.«at» e.workerLost
  else (s, [])

end Workflow
