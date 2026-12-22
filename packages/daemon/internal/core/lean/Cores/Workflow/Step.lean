import Cores.Workflow.Techread
import Cores.Workflow.Tree
import Cores.Workflow.Merger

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
`place`, keyed to that place: `t` itself waits for nothing. Since a0b5c07f (Go `rerunWaits`, `core/workflow/approval.go:10-17`,
commit 94eeafa5) also while it is held there: a hold keeps the rerun's held start as it keeps a step's
(`invalidAgentWait`), and the agent's wait starts it only once the task runs again. -/
def rerunWaits (t : Task) (place : Int64) : Bool :=
  (t.state == TaskRunning || t.state == TaskHeld) && t.wait == "" && (stepAt t t.«at»).1.phase == Merging &&
    t.reruns.head? == some place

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

/-- Go's `waitAgent`: `start` names the start's Claim, MovedBack, Report, Reason and Failed; `since` is the wait's
Since. -/
def waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : Stepping := Id.run do
  let mut st := mootAgentTask st t.id Core.EntrySuperseded
  let claim := start.claim
  let o : Owe := { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, movedBack := start.movedBack,
    report := start.report, reason := start.reason, failed := start.failed }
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
`plan/validate_steps.go:280-284`). The engine's own read covers each step of a join (`stepAgentsForStart`,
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

/-! ## S3's f1 (Go c2101c3a..08819779): the pull request a task's merge stands on, and why its reruns are owed -/

/-- Go's `withoutReruns` (`core/workflow/approval.go:200-204` at 08819779): `t` holding no reruns, and so no reason for
them (`Task.rerunWhy`). Every write that empties `reruns` goes through it (`clearReruns`, the last `rerunPassed`,
`bindReruns`, `returnInput`, `rejoinAttester`), so `rerunWhy` is `""` wherever `reruns` is empty
(`Faults/RerunWhyKept.lean`). -/
def withoutReruns (t : Task) : Task := { t with reruns := [], rerunWhy := "" }

/-- Go's `boundToOwn` (`core/workflow/approval.go:296-300` at 08819779): `t` with its merge bound to its own pull request
(`Task.mergePull`), whose head the bound row's is then (`Task.mergePullHead`). -/
def boundToOwn (t : Task) : Task := { t with mergePull := t.pullNumber, mergePullHead := t.pullHead }

/-- Go's `bindMergePull` (`core/workflow/approval.go:286-294` at 08819779): the task at `ti`, standing at its merge and
bound to no pull request, is bound to its own open one (`boundToOwn`), the pull request whose approval its merge reads
from then on. `enter` binds it where it enters its merge (`Faults/EntryBindsNoMerge.lean`), `rerunAgain` where its
approval resets there (`Faults/ResetBindsNoMerge.lean`). -/
def bindMergePull (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.mergePull != 0 || t.pullNumber == 0 || t.pullState != PullRequestOpen || standing t != Merging then st
  else { st with s.tasks := putTask st.s.tasks ti (boundToOwn t) }

/-- `bindMergePull` changes nothing where it binds nothing: the task is bound already, has no own pull request, its own
pull request is not open, or it does not stand at its merge. -/
theorem bindMergePull_of_not (st : Stepping) (ti : Nat)
    (h : ((st.s.tasks.getD ti default).mergePull != 0 || (st.s.tasks.getD ti default).pullNumber == 0 ||
      (st.s.tasks.getD ti default).pullState != PullRequestOpen || standing (st.s.tasks.getD ti default) != Merging) =
        true) :
    bindMergePull st ti = st := by
  unfold bindMergePull
  dsimp only
  rw [if_pos h]

/-- Go's `ReplacedAtMerge` (`core/workflow/approval.go:302-315` at 08819779): `t` stands at its merge bound to a pull
request (`Task.mergePull`) while its own pull request (`Task.pullNumber`) is another one that stands open or merged to
main: a replacement opened on the task's branch, which no binding chose. The record gives the task the bound pull
request as its own while that one stands open or merged as the issue's own (the record's `mergeStandsOn`), so another
one is its own only once the bound one closed unmerged, merged into another issue's branch or its row is gone, and the
core alone decides to bind the merge to it (`resetForReplacement`). A task bound to none, as one that stood at its merge
before the upgrade, has no replacement. The loader reads it to load the replacement's row for a settle (workflowcore's
`settleSubject`). -/
def replacedAtMerge (t : Task) : Bool :=
  standing t == Merging && t.mergePull != 0 && t.pullNumber != 0 && t.pullNumber != t.mergePull &&
    (t.pullState == PullRequestOpen || onMainByOwnPullRequest t)

/-- Go's `takesMergeAtMove`: the move of `t` into its merge takes the merge already made: `t`'s own pull request merged
to main (`onMainByOwnPullRequest`, so the merge taken is `t`'s own, which `take_merge` names) and no link holds the
issue's close. LEGION's decision of 2026-12-18 01:51Z (INFRA-3570, on INFRA-6532's 7a(2) finding, planted in
`Faults/MergeTakenOffMain.lean`): the move into a merge decides from the moving task's own pull request, never from the
pull request the loader gives the state, which is the pull request of the task the event names (`load.go`'s
`subjectOf`) and not of a task another task's event moves (the settle's `moveOn`, `settleAttestations`). -/
def takesMergeAtMove (s : State) (t : Task) : Bool :=
  onMainByOwnPullRequest t && !s.closeHeld

/-- The move into `t`'s merge takes a merge already made (`takeMerge`): the task's own pull request merged to main and
no close is held (`takesMergeAtMove`). Since S3 it waits while a stale step of `t` still has to pass again
(`t.reruns`): the merge holds until every owed rerun passed (A8; R24's "in order, so that no step starts before the
steps before it passed again"; LEGION 2026-12-18 16:27Z, after the probe that showed a hand-merged pull request taken
at an entry with a rerun still owed, the task leaving its merge with its reruns dropped). Since 08819779 no merge is
taken of a replacement the task's merge is not bound to yet (`replacedAtMerge`): the merge taken is the one its merge
stands on (`Task.mergePull`), and a replacement's is taken once its reset's stale steps passed (`resetForReplacement`;
Go `takesMergeNow`, `core/workflow/step.go:561-570` at 08819779; `Faults/MergeTakesReplacement.lean`). -/
def takesMergeNow (s : State) (t : Task) : Bool := takesMergeAtMove s t && t.reruns.isEmpty && !replacedAtMerge t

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

def enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (movedBack : Bool)
    (carried : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    Stepping := Id.run do
  let mut st := st
  if !fromAgent then
    st := mootAgentTask st t.id Core.EntrySuperseded
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
  else if step.role == Reviewer then
    let (row, stands) := rowOf st.s.rows t.id t.«at» step.role
    if stands && !row.decision.person && row.decision.state != "" then
      st := { st with s.rows := putRow st.s.rows { row with decision := default } }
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
    reason, failed, fromAgentWait := fromAgent }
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

/-- The steps of `t`'s line, before its merge, selected by type: the steps of the type review, the owner's acceptance
aside, and with `testing` the steps of the type testing too. -/
def typedStalePlaces (t : Task) (testing : Bool) : List Int64 :=
  placesFrom (fun step => !step.owner && step.phase != Accepting &&
    (step.phase == Reviewing || step.type == TypeReview || testing && (step.phase == Testing || step.type == TypeTesting)))
    t.line 1 |>.filter (· < mergePlace t)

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

/-- What the agent of a step that runs again in place at the merge is told (Go `rerunWords`,
`core/workflow/words_review.go:32-35` at c2101c3a). -/
def rerunWords (t : Task) (why : String) : String :=
  s!"Task {t.id} waits at its merge: {why}. Your step's pass went stale. Run the step again at the task's head; " ++
  "the merger can merge once the stale steps pass again."

/-- Why `t`, standing at its merge, owes the review round of its own pull request (Go `replacedWhy`,
`core/workflow/words_review.go:37-43` at 08819779; `resetForReplacement`): that pull request replaced the one its merge
stood on (`Task.mergePull`) and holds no approval of its own. -/
def replacedWhy (t : Task) : String :=
  s!"pull request {prName t.pullRepo t.pullNumber} replaced pull request {prName t.pullRepo t.mergePull} " ++
    "and holds no approval of its own"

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
occupant). Since 08819779 the start is told why the reruns are owed as the task holds it (`Task.rerunWhy`; Go
`oweRerun`, `core/workflow/approval.go:109-129` at 08819779), never the reason of whichever pull request the state
loaded, which can be another task's or a replacement's that never reset (`Faults/RerunToldLoadedWhy.lean`). Since S3's
Q4 (Go `approval.go:111-137` at ea608809) it is the one start of a rerun, so a lingering tree starts no rerun at any of
its callers (the merge's entry, a rerun's pass, a reset that binds reruns, the replacement's reset, the settle's start
of a carried rerun): the guard stands here, first. -/
def oweRerun (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if st.s.lingers then st
  else
    match t.reruns.head? with
    | none => st
    | some place =>
      if (stepAt t place).2 && standing t == Merging then
        { rerunStart (forgetRunningAgent st t.id) { t with «at» := place } (stepAt t place).1 (claimOf st.s t place)
            (rerunWords t t.rerunWhy) with s.tasks := st.s.tasks }
      else st

/-- Why the merger holds, A8 (Go `holdWhy`, `core/workflow/approval.go:129-142` at c2101c3a). Where the task's line has
a reviewer's step (`rolePlace t Reviewer ≠ 0`) and the approval reads no, the words name why it last reset in brackets,
and drop the brackets where it never reset (`resetWhy` empty: an approval can be missing without ever having been
reset). A line with no reviewer's step reads no approval. -/
def holdWhy (pr : PullRequest) (t : Task) : String :=
  if rolePlace t Reviewer != 0 && !pr.approval.yes then
    let why := if pr.resetWhy == "" then "" else s!" ({pr.resetWhy})"
    s!"its approval reads no{why}; a review that approves the head sets it to yes"
  else if !t.reruns.isEmpty then "a step whose pass went stale runs again"
  else s!"the approval reads yes at head {pr.head}"

/-- Go's `tellMerger` (`core/workflow/approval.go:146-183` at 08819779; INFRA-3570 spec v117, R13 and A8): the merger
of the task at `ti`, standing at its merge, is told it may merge the head where no stale step runs again and, on a line
with a reviewer's step (`needsReview`), the approval reads yes; else to hold. It is told once for each head and status
(`PullRequest.mergerTold`). A task at a line with a reviewer's step whose approval reads no, never reset, with no rerun
owed, is told nothing: a pre-upgrade task already at this head has no saved approval, and a fact that leaves no rerun
owed must not give its merger a hold it cannot lift (`approval.go:153-159`). A replacement pull request at the merge is
no such case: its reset (`resetForReplacement`) records why before any merger is told (`approval.go:155-156` at
08819779). A line with no reviewer's step merges on no stale step, in its own words (`approval.go:178-180`). -/
def tellMerger (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if standing t != Merging || pr.state != PullRequestOpen then return st
  let needsReview := rolePlace t Reviewer != 0
  if needsReview && !pr.approval.yes && pr.resetWhy == "" && t.reruns.isEmpty then return st
  let merges := t.reruns.isEmpty && (!needsReview || pr.approval.yes)
  let status := if merges then "merge" else "hold"
  let told := status ++ "@" ++ pr.head
  if pr.mergerTold == told then return st
  let st := { st with s.pullRequest.mergerTold := told }
  let merger := claimOf st.s t t.«at»
  if merger == "" then return st
  let words :=
    if merges then
      if needsReview then mergeMayWords pr pr.head
      else s!"No stale step remains for pull request {prName pr.repo pr.number}: merge head {pr.head} only."
    else mergeHoldWords pr (holdWhy pr t)
  return (emit st { (default : Effect) with
    kind := EffectRoleMessage, message := { «to» := merger, role := Merger, body := words } }).2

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

/-- Go's `rerunEntryRaised` (`core/workflow/approval.go:365-375` at 08819779): `run`, the run of the highest entry at
`place`, is the entry of `t`'s rerun there, as `rerunDelivered` reads a held start and a later owe: no start of the place
waits for its agent, which raises no entry until the agent is free, and no owe of the place names a later entry than
`run`'s, whose run is not raised yet. An owe of `run`'s own entry is that entry's start not yet told delivered; its entry
is raised, so it stands here, though `rerunDelivered` owes it again. `reviewOn` reads it at the reviewer's rerun. -/
def rerunEntryRaised (s : State) (t : Task) (place : Int64) (run : Run) : Bool :=
  !s.agentWaiters.any (fun w => w.task == t.id && w.place == place) &&
    !s.owed.any (fun o => o.task == t.id && o.place == place && o.role == run.role && decide (run.entry < o.entry))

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

/-- Go's `bindReruns` (`core/workflow/approval.go:267-284` at 08819779), `rerunAgain`'s body before 08819779: the steps
of `stale` join the reruns of the task at `ti`, in line order, owed for `why` (`Task.rerunWhy`; none, and no reason,
where the join is empty: `withoutReruns`); the reruns' starts that have not run are withdrawn (`supersedeReruns`), and
the first of the joined reruns runs again in place where the task stands at its merge, whether or not that first place
moved. A run's report counts only for the commit that run reviewed (LEGION 2026-12-20 07:20:53Z): on a new commit
(`newCommit`) a run already delivered at the first place reviewed an older commit, so the start owed there supersedes it
(rule 7a, refused unspent); with no new commit such a run reviewed the commit that stands and is that place's one
start, so nothing more is owed. Whether that run was delivered is read before the withdrawal: read after it, a start
owed or held and then withdrawn reads as delivered, and nothing runs at the first place. -/
def bindReruns (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  let before := st.s.tasks.getD ti default
  let joined := joinReruns before stale
  let delivered := match joined.head? with
    | none => false
    | some first => before.reruns.contains first && rerunDelivered st.s before first
  let st := supersedeReruns st before
  let t := withoutReruns before
  let t := if joined.isEmpty then t else { t with reruns := joined, rerunWhy := why }
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  if newCommit || !delivered then oweRerun st ti else st

/-- Go's `rerunAgain` (`core/workflow/approval.go:259-265` at 08819779): the task at `ti` is bound to its own pull
request at its merge where it is bound to none (`bindMergePull`), `stale` joins its reruns, owed for `why`
(`bindReruns`), and the merger is told (A8). -/
def rerunAgain (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  tellMerger (bindReruns (bindMergePull st ti) ti why stale newCommit) ti

/-- Go's `afterEntry` (`core/workflow/approval.go:187-206` at a0b5c07f): after a task's entry at `step`, a task that
reaches its merge with steps whose pass went stale on the way runs the first of them again in place there, and its merger
holds (INFRA-3570 R24: "once the last step of the task passed"; R13; A8). Since a0b5c07f (commit 250e434d) a reset
recorded before the merge (an approval that reads no with its reason, `resetOn`) runs its stale steps again here too,
as a reset at the merge does (`rerunAgain`), testing ones included, since the core keeps no cause of an earlier reset;
else the merger would hold with nothing to lift it, as no round stands at the merge to set the approval yes again. -/
def afterEntry (st : Stepping) (t : Task) (step : LineStep) : Stepping :=
  if step.phase != Merging then st
  else
    let ti := (taskIndex st.s.tasks t.id).1
    if t.reruns.isEmpty then
      let pr := st.s.pullRequest
      if rolePlace t Reviewer == 0 || pr.state != PullRequestOpen || pr.approval.yes || pr.resetWhy == "" then st
      else rerunAgain st ti pr.resetWhy (stalePlaces st.s t true) true
    else tellMerger (oweRerun st ti) ti

/-- Go's `enter` (`core/workflow/step.go:417-456` at 08819779): `t`'s step starts at the place it stands at, where the
move holds no start there (`holdsStart`). Since 08819779 a task that enters its merge is bound to its own open pull
request there, where it is bound to none (`bindMergePull`, `step.go:426-429`), whether or not its merger's start is
held, and the task is read again after the bind (`Faults/EntryBindsNoMerge.lean`). -/
def enter (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) :
    Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let (bi, bound) := taskIndex st.s.tasks t.id
  let st := if bound then bindMergePull st bi else st
  let t := if bound then st.s.tasks.getD bi default else t
  let (holds, st) := holdsStart st t movedBack carried reason ended
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let t := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason } st.«at»
    return tellEnded st ended
  return afterEntry (enterReady st t step claim movedBack carried reason ended false default) t step

/-- Go's `moveOnWithApproval` (`core/workflow/step.go:332-359` at c2101c3a): the run of the step it left ends as
`worked` says, passed unless the caller named another result. A task that moves on, or finishes past its last place,
leaves its place: each start still owed to it there is mooted, no longer wanted, before the move writes it (LEGION's
decision of 2026-12-19 04:37:14Z, #10082 design row 3: no obligation outlives its task's standing). Since c2101c3a a
move on an approval (`approvedHead` not empty) that the merge's gate does not hold (`passAttested`) first binds that
approval (`EffectBindApproval`, `step.go:344-346`): the task, the approved head, the review run's entry
(`worked.entry`) and the pull request it approved (`approvedPull`). -/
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
  if approvedHead != "" then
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

/-- Go's `moveOn` (`core/workflow/step.go:328-330` at c2101c3a): `moveOnWithApproval` binding no approval. -/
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

/-- A task the verifying guard holds where it would move: one that passed, or that runs and waits for its attestation
(Go's `waitVerifying` condition, `core/workflow/attest.go:1280` at 62f305f0). -/
def holdable (t : Task) : Bool := t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation

/-- Go's `waitVerifying` (`core/workflow/attest.go:1273-1285` at 62f305f0, main's 9b985062): the task at `ti`, where it
passed or runs waiting for its attestation, waits for the verifying that holds its rejoin or its return
(`WaitVerifying`), so its next move, the end of that verifying, is read from the task. Any other task keeps its wait.
The settle that finds no task verifying ends the wait (`releaseVerifying`; LEGION's rule and ruling (a)). -/
def waitVerifying (st : Stepping) (ti : Nat) : Stepping :=
  if (!holdable (st.s.tasks.getD ti default) || (st.s.tasks.getD ti default).wait == WaitVerifying) = true
  then st
  else { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitVerifying } }

/-- Go's `returnInput` (`core/workflow/attest.go:916-951` at 62f305f0): the input `id` goes back to `place`, its last
implementing place, running, its Pass raised, and that place entered moved back, its owed start carrying `why`. An
input that leaves its place for it leaves no start owed there: each is mooted, no longer wanted (`leftFrom`, LEGION
2026-12-19 04:37:14Z). Since S3 it also leaves behind the stale steps it owed where it stood, and since 08819779 their
reason with them (`withoutReruns`; Go `core/workflow/attest.go:912-913` at 08819779), as every other return out of the
merge does (Q2: "that return leaves the merge"; LEGION 2026-12-18 16:54Z for the rejoin, the same rule): its steps run
again in order on the way back from `place`. Go's `returnInput` opens with the verifying guard (`attest.go:929-932`:
while a task verifies, `waitVerifying` and no return); the copy keeps that guard at both callers instead, as main's
copy does: `returnAttested` (`holdInputs`) and `returnLacking`. -/
def returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  let (ii, _) := taskIndex st.s.tasks id
  let mut input := st.s.tasks.getD ii default
  st := leftFrom st input place
  input := { withoutReruns input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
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

/-- The hold of Go's `returnInput` (`core/workflow/attest.go:929-932` at 62f305f0), over the inputs `returnInputs` would
return: while a task verifies nothing returns an input (LEGION's rule and ruling (a)), so each input of the list that
`returnInputs` would send back (`revocable`, with an implementing place: `attest.go:903-909`) stays where it stands, a
passed one waiting for the verifying (`waitVerifying`), a done or verifying one as it was. Every other input is
skipped, as `returnInputs` skips it. -/
def holdInputs (st : Stepping) : List String → Stepping
  | [] => st
  | id :: ids =>
    let ii := (taskIndex st.s.tasks id).1
    let input := st.s.tasks.getD ii default
    holdInputs (if (!revocable input || lastImplementation input == 0) = true then st else waitVerifying st ii) ids

/-- Go's `returnAttested`. A failure that holds no failed input of its run's entry and join attempt claims nothing
(`false`, the stepping unchanged): the failure falls to `returnPlace` in `returnWork`, and the step runs again, or the
first implementation step before it is entered (LEGION's decision of 2026-12-16 11:25Z). Else the task waits for
attestation and each revocable failed input goes back to its last implementation step (`returnInputs`), or, while a task
of the stepping verifies, stays where it stands (`holdInputs`, the hold Go's `returnInput` makes): the status
change of the owner's model, which `enter` starts, with no rerun of the task at the same failing head. LEGION's
decision of 2026-12-16 16:46Z (INFRA-3570), on the owner's comment
dispatch://INFRA-3570/comment/55f56ed3-548c-4b43-b08d-b4ed7da355a1; a failure every failed input of which is on main
by its own pull request never reaches here, since `attestationOf` refuses it (FAILED_INPUTS_ON_MAIN). The tasks that
need a failed input are told its failed head only where it can go back: an input whose work is on main (`onMain`) is
told to nobody (main's `returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). Since
c2101c3a a return that carries no report (`carried` empty: a GitHub rejection before the reviewer's report) gives each
failed input the return's `reason` as its review words, since a linked rejection's words need not be on the attester's
own decision row (Go `core/workflow/attest.go:882-886` at c2101c3a). Go `core/workflow/attest.go:861-914` at 62f305f0:
the merge keeps S3's `reviewBody` (`:898-902`) and main's guard in each `returnInput` (`:911`, `:929-932`); since no
return makes a task verify, and a task that verifies when the first input is reached still verifies at the last, the
copy reads `aTaskVerifies` once, before `waitAttestation` (`verifies`). -/
def returnAttested (st : Stepping) (ti : Nat) (carried : Handoff) (reason : String) : Bool × Stepping := Id.run do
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
  let verifies := aTaskVerifies st.s.tasks
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  let reviewBody := if carried == (default : Handoff) then reason else row.decision.body
  st := if verifies then holdInputs st failed else returnInputs st failed { (default : FailedInput) with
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
returned it (LEGION's Q2: "that return leaves the merge"). Since 08819779 their reason goes with them (`withoutReruns`;
Go `clearReruns`, `core/workflow/approval.go:195-198` at 08819779). -/
def clearReruns (st : Stepping) (ti : Nat) : Stepping :=
  { st with s.tasks := putTask st.s.tasks ti (withoutReruns (st.s.tasks.getD ti default)) }

/-- S3 (LEGION, 2026-12-17 23:31Z, point 2): the stale step at `place` passed again in place at the merge. Its run ends
passed, so the task no longer holds that step's agent (S3OnMain's finding of 2026-12-20 10:58Z: kept, two tasks'
crossed reruns each waited for the other's finished agent), it leaves the task's reruns, and the next stale step runs,
told why the task's reruns are owed (`oweRerun`, `Task.rerunWhy`). With none left their reason goes with them
(`withoutReruns`, Go `approval.go:214-216` at 08819779) and the merge already made of the task's own pull request is
taken here (`takesMergeNow`), since the move that would have taken it ran before that merge (CoreDeletions-2's
bc1627a4, CHECK's stall of 2026-12-20 22:09Z; Go `rerunPassed`, `approval.go:206-227` at 08819779); else the merger is
told (A8). -/
def rerunPassed (st : Stepping) (ti : Nat) (place : Int64) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if t.reruns.head? != some place then return st
  let t := { t with reruns := t.reruns.drop 1 }
  let t := if t.reruns.isEmpty then withoutReruns t else t
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := forgetRunningAgent st t.id
  let st := (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultPassed } }).2
  let (step, ok) := stepAt t t.«at»
  if ok && takesMergeNow st.s t then
    return takeMerge st t step (claimOf st.s t t.«at») default
  return tellMerger (oweRerun st ti) ti

/-- `settleRound`'s round stuck other than on the merge state (doc.go:746-755): a review deferred or owed a merge
forward waits; else the owner hears the review is stuck, once for each head and cause, by a mark on the decision it is
stuck on (N2; INFRA-3570 spec v109, R27, "A stuck round"), with the summary of the fact that caused it (`by_`). The
reviewer's own answer (`byAnswer`) tells each time it leaves the round stuck, and no deferral or owed merge forward holds
it back (the engine's `reviewersAnswer`). -/
def stuckRound (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping := Id.run do
  let mut st := st
  let answered := by_ == byAnswer
  let mut stuck := st.s.pullRequest
  let mut has := st.s.pullRequest.state != ""
  if r.other > 0 then
    stuck := st.s.linked.getD (r.other - 1) default
    has := true
  if r.cause == .stuckUndecided && has && !answered then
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

/-- Go's `tellStuck` (`core/workflow/review.go:468-474` at c2101c3a): a stuck round is told on its merge state
(`tellStuckMergeState`) or else on its other causes (`stuckRound`). -/
def tellStuck (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping :=
  if r.cause == .stuckMergeState then tellStuckMergeState st t row r by_ else stuckRound st t row r by_

/-- Go's `deferredReviewExpired` (`core/workflow/review.go:461-480` at 08819779), which replaced
`tellDeferredReviewExpired` (`Faults/ExpiryKeepsWait.lean`): the expiry of the wait for GitHub's merge state that `t`'s
reviewer's row holds on `pr` (`CauseDeferredReviewExpired`). The engine's timer names the wait by the task, and by the
pull request at the head the wait is of; the row's completion names the rest (`deferredFor`). Where the row holds that
wait, the expiry ends it (`withoutDeferred`), wherever the task stands: the engine spends the expiry's key, so no later
expiry reaches the wait. It then tells the owner why the round stands stuck, where it stands so (`tellStuck`), and moves
no task. An expiry of a wait the row no longer holds, which an answer of GitHub's or a completion already ended or
replaced, decides nothing, and a lingering tree leaves the wait pending. -/
def deferredReviewExpired (st : Stepping) (t : Task) (pr : PullRequest) («at» : Core.Time) : Stepping :=
  let row := rowAt st.s.rows t.id (rolePlace t Reviewer) Reviewer
  if st.s.lingers || !deferredFor row pr then st
  else
    let row := withoutDeferred row
    let st := { st with s.rows := putRow st.s.rows row }
    let r := reviewRound st.s t row «at»
    if r.outcome == .roundStuck then tellStuck st t row r byDeferredReviewExpired else st

/-- Go's `roundOpens` (`core/workflow/review.go:452-457` at c2101c3a): only the reviewer's completion opens a round;
another fact settles the episode it opened. -/
def roundOpens (st : Stepping) (ti : Nat) (by_ : String) : Stepping :=
  if by_ == byCompletion then openRound st ti else st

/-- Go's `heldInput` (`core/workflow/review.go:458-472` at 62f305f0, a9cc8390): an input the step of the task at `ti`
failed at its entry and join attempt (`failedInputs`) stands passed and waits for a verifying while a task verifies:
the hold Go's `returnInput` puts on each input it would return then (`holdInputs` in the copy). -/
def heldInput (s : State) (ti : Nat) : Bool :=
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t t.«at»
  if !ok || !aTaskVerifies s.tasks then false
  else
    let (entry, _) := entryRun s.runs t.id t.«at» step.role
    (failedInputs s t t.«at» entry.entry).any fun id =>
      let input := (taskOf s.tasks id).1
      input.state == TaskPassed && input.wait == WaitVerifying

/-- Go's `settleRound` (`core/workflow/review.go:397-450` at c2101c3a; `:383-456` at 62f305f0): settles the round of
the task at `ti` on `row`, its review step's row, at time `at`; `by_` names the fact that caused it, which a notice
carries (INFRA-3570 spec v109, R27). Each exit that moves no task opens the round at the reviewer's completion
(`roundOpens`, LEGION 2026-12-17 23:07Z). S3 changes three things: a round stuck on any cause is told once for each
head and cause (`tellStuck`, N2); a
request for changes on work that is on main (`onMain`, LEGION 2026-12-18 00:51Z and 03:00Z) returns nothing, the
reviewer is told once that the failure is main's (`tellRejection`, 22:48Z and 22:52Z), and at the reviewer's completion
the step passes (N4, 23:05Z; R7: "its step passes"), while at any other fact nothing moves, as main's engine applied no
such rejection; and the round of a review step that runs again at the merge ends there with no move of the task (point
2 of 23:31Z). At such a rerun "its step passes" means that run passes, so the rerun is read before the work on main
(LEGION 2026-12-18 15:32Z): the rejected rerun on work already on main is `rerunPassed`, the reviewer is still told once
that the failure is main's, the next stale step runs, and the merger is told only once every stale step passed again
(R24's order; A8). A rejection that returns no work (`rejectedAttestation`) tells the reviewer what `rejectionTell`
says (`tellRejection`). Since c2101c3a a rejection that returns work before the reviewer has a handoff to carry (its
row holds neither commit nor record) carries none (`review.go:429-432`), and an approved round moves on binding the
approval of the own pull request at the decision's head (`moveOnWithApproval`, `review.go:443`). A request for changes
on a fact of GitHub (not the reviewer's completion) that holds a passed input for a verifying (`heldInput`, the hold of
Go's `returnInput`) holds the attester too, waiting for that verifying (`waitVerifying`), as main's engine
`returnAttested` does (#11141); at the reviewer's completion it waits for its attestation, as main's core does there
(a9cc8390, `review.go:437-439` at 62f305f0). -/
def settleRound (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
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
      -- Q2: the return leaves the merge, and the stale steps run again in order on the way back; the request for
      -- changes already ended the approval (`reviewOn`, A5(d)).
      st := clearReruns st ti
    -- A GitHub rejection can return work before the reviewer has a handoff to carry (Go `review.go:429-432`).
    let carried := if row.commit == "" && row.record == "" then (default : Handoff) else carried
    st := returnWork st ti 0 carried r.body ended worked
    return if by_ != byCompletion && heldInput st.s ti then waitVerifying st ti else st
  else if r.outcome == .roundApproved then
    if reviewRerun t then
      return rerunPassed st ti (rolePlace t Reviewer) worked
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return roundOpens st ti by_
    return moveOnWithApproval st ti carried ended worked row.decision.head st.s.pullRequest.number
  else if r.outcome == .roundStuck then
    return roundOpens (tellStuck st t row r by_) ti by_
  return roundOpens st ti by_

/-- Go's `releaseVerifying` (`core/workflow/attest.go:1287-1307` at 62f305f0, main's 9b985062), the first pass of a
`Settle`: where no task verifies, each task that waits for
a verifying waits again as it did before the hold: a passed task for nothing, and any other for its attestation, a task
held for its claim since included (record's `HoldTask` keeps a step's wait, and its release makes the task running at
it), so the passes after it do what the verifying held back (LEGION's ruling (a)). -/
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

/-- A task as `releaseVerifying` leaves it: where it waits for a verifying, passed and waiting for nothing, or waiting
for its attestation again; else as it was (one task of `attest.go:1297-1306` at 62f305f0). -/
def releasedTask (t : Task) : Task :=
  if (t.wait != WaitVerifying) = true then t
  else { t with wait := if (t.state == TaskPassed) = true then "" else WaitAttestation }

/-- Go's `rejoinAttester` (`core/workflow/attest.go:1227-1271` at 62f305f0): the task at `ti`, which attests and
implements nothing, goes back to its first
attesting step to read its inputs' corrected work: a pass is counted, the task's owed tasks are withdrawn, and the
step's start waits for the join of its needs at the next attempt. The rejoin enters that step, so it clears the step's
round as an entry does (`clearRejoinedRound`: as `enteredRow` does, and at the reviewer's step every linked pull
request's decision), but its row keeps of the report it held the completion's time and verdict, which the settle's
rejoin reads (`rejoinedRow`). So a decision recorded before the rejoin neither passes nor rejects the new join, and a
person's approval waits for a report given on it (LEGION 2026-12-19 11:30:16Z). The join is a return out of wherever
the task stood, so a task that stood at its merge leaves its owed reruns behind, and since 08819779 their reason with
them (`withoutReruns`; Go `core/workflow/attest.go:1205-1206` at 08819779), as every other return out of the merge does
(Q2; LEGION 2026-12-18 16:54Z: "the rejoin out of the merge clears the reruns ... its steps all
run again in order from the first attesting place"). A task that held an open round obligation (`round ≠ 0`) leaves its
round with it: the core moots that episode (kind `round`, `roundSubject`, by `NoLongerWanted`, R7's moot close, which
the composed route gives the table) and clears `round` (INFRA-6532 spec R7, revised 2026-12-19: the round obligation is
open only while the round runs unanswered). A carried join (`carried`, Go's `Join.Carried`) keeps the start the task's
row holds and names no From or Reason: the settle passes it for a step that never started, whose first join's start
stands for the join that replaces it. While a task verifies (`aTaskVerifies`) it rejoins nothing, carried or not: the
task stays where it stands, and a passed task or one that waits for its attestation records that the verifying holds
it (`waitVerifying`; LEGION's rule and ruling (a)). It moves a task and calls into `review.go`, so it stands here. -/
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
  t := { withoutReruns t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1,
                              joinAttempt := t.joinAttempt + 1, round := 0 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase,
              «from» := if carried then "" else «from», reason := if carried then "" else rejoinReason, carried } }).2
  return st

/-- Go's `approvedOnReport` (`attest.go`): `row` holds an approval that stands on a report: the reviewer's own, or a
person's on a row that holds a report, a commit or a record, as the settle reads a person's approval
(`settleAttestations`) and the round does (`pullRound`). -/
def approvedOnReport (row : Row) : Bool :=
  row.decision.state == DecisionApproved && (!row.decision.person || row.commit != "" || row.record != "")

/-- Go's `settlePass` (`core/workflow/attest.go:1043-1109` at c2101c3a; `:1076-1145` at 62f305f0, where main's 00148293
adds the carried rejoin of a task before its first join, `:1098-1102`), one whole pass of the settle of the
attestations: the finish (`finishAttested`), then, over the tasks the finish left, each stale join rejoined, and each
wait for attestation whose work stands moved on (its merge's gate read on the way), or rejoined where the task
implements nothing and its work was rejected, its reviewer's row holds no report on this join, or its join is no longer
current; since S3 a task at its merge does not move on while a stale step of it still has to pass again (`reruns`).
Since c2101c3a a move on from a review step on an approval binds it to the pull request the selected review run names
(`Run.pullRequest`), the task's preferred one only where no run is found, and binds nothing where that run names none.
Since main's #11265 (854c264e) the carried handoff holds the row's record (`record`). -/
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
    -- A step's work stands once its row completed, or on a reviewer's own approval (doc.go): a row
    -- of any role not completed, or no row at all (the zero row `rowAt` answers), stands not yet.
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      -- A task that implements nothing and waits for attestation before its first join (no joined head, and no run of
      -- its own at its first attesting place), where a request for changes sent an input back (`returnAttested`), has no
      -- report of its own that stands: once its inputs pass again (its join ready), it is rejoined, carried, since its
      -- step never started (LEGION 2026-12-19 11:30:16Z, option (a), INFRA-6532; the skip of the core's
      -- `settlePass` in `core/workflow/attest.go`).
      if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
        st := rejoinAttester st ti true
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    -- A rejected or stale wait rejoins an attester whose own work is on main too, as main's engine does
    -- (`workflow/attestation.go:719` at 6ad3bb3e; LEGION 2026-12-19 02:28:59Z, its 20:16Z rule for this branch): the
    -- rejoin runs its attesting step again and sends none of its merged work back, since it implements nothing. Moved
    -- on instead, such a task passes at its rejected row's head ("" where it never passed), which no finish takes.
    -- A row that holds only the completion a rejoin kept holds no report on this join: the task is joined again,
    -- whatever a person decided, unless its reviewer's own approval decides it (`unreported`; LEGION's ruling (A),
    -- 2026-12-19 12:50:38Z, (2a)'s recovery widened).
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    -- A merged task's wait is not held for its review either: it moves on, and its gate opens on its own merge. A
    -- person's approval waits for its reviewer's report, as the round reads it (`pullRound`): a row the rejoin cleared
    -- holds none (`rejoinedRow`). An approval stands at its head and at each later head to which only merges of main
    -- lead from it (`carriedTo`).
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && carriedTo t row.decision.head &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    -- S3: a task does not leave its merge while a stale step still has to pass again, here as at its entry
    -- (`takesMergeNow`) and at a return (`clearReruns`): LEGION 2026-12-18 16:27Z, "the take waits until every owed
    -- rerun has passed again"; A8; R24's order.
    if step.phase == Merging && !t.reruns.isEmpty then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    -- Only the absence of a run permits using the task's preferred pull request; an approval binds only a pull request
    -- the run named (Go `core/workflow/attest.go:1095-1107` at c2101c3a). The handoff carries the row's record (main
    -- #11265, kept inside S3's `moveOnWithApproval` at ea608809).
    let pull := if ran then entry.pullRequest else t.pullNumber
    let approvedHead :=
      if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
      else ""
    st := moveOnWithApproval st ti { word, version := row.version, role := row.role, session := row.session,
                                     head := row.commit, verdict := row.verdict, summary := row.summary,
                                     body := row.report, record := row.record } ended worked approvedHead pull
  return st

/-- Go's loop in `settleAttestations` (`core/workflow/attest.go:1040-1047` at 62f305f0): the whole pass again, at most
`fuel` passes, returning early when a pass changes nothing. A pass changes nothing where it emits no effect, makes no
task done and sets no task waiting for a verifying (`verifyingWaits`, `attest.go:1193-1204`, main's 9b985062): every
other write of a pass comes with an effect it emits (`SettleFixpoint.settle_pass_quiet`). -/
def settleRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := settlePass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else settleRounds fuel next

/-- Go's `settleAttestations`: the whole pass (`settlePass`) repeated, reaching a fixpoint in at most one pass more than
the task count (`SettleFixpoint.settle_bound`) and returning early when a pass changes nothing. A task the pass's own
moves made finishable, rejoinable or releasable is settled in the same settle, and the settle's result is a fixpoint of
the pass (`SettleFixpoint.settle_fixpoint`), also where the bound is reached right after a pass that changed something. -/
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
from the passed head, and gives it again at the next load). The held commit, on no merged head, stays in the step's
row (`Row.commit`, the implementer's under the loader's contract on lines, `Progress.ImplementerSteps`), the carried
report (`Handoff.head`) and the run's end (`worked.commit`), where the loader reads it for the close's unmerged
heads. -/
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

/-- Go's `resetBy` (`core/workflow/approval.go:231-249` at c2101c3a; INFRA-3570 spec v117, R13 and design row 13, with
the owner's answer to D7, INFRA-3570 ask cb294037): the events that reset the approval of the task's own pull request,
each with why and whether the passes of the testing steps go stale with the review steps' (LEGION's Q9); else none.
The list is this definition and its table cases (`Witnesses/ApprovalBool.lean`) only.

- A head change without a forward merge of main (`work`), except a return to the exact head the approval that reads
  yes approved (`old.approval.head`, since c2101c3a: returning there needs no forward merge from the current head).
- A dismissal.
- A request for changes.

A change of the base branch alone resets nothing, and a merge of main never resets: a merge commit with main among its
parents is a merge of main, which the engine reads from the commits' parents (`newWork`), with no comparison. -/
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

/-- Go's `gatePull` (`core/workflow/held.go:11-18` at c2101c3a): the task's own pull request as the implementing gate's
own event leaves it: the pull request the event carries, with the fields the core alone writes kept from `old` (its
approval, why it last reset, the merger's mark and the reviews it consumed, as `changeOn` keeps them), and its approval
cleared (`Approval{}`: no, and no approved head), with why, where the change is a reset event (`resetBy`). No step goes
stale here: the task returns through its review. -/
def gatePull (old : PullRequest) (p : PullRequestEvent) : PullRequest :=
  let pr := { p.pullRequest with approval := old.approval, resetWhy := old.resetWhy, mergerTold := old.mergerTold,
                                 seenAt := old.seenAt, seenId := old.seenId }
  match resetBy (.change old pr p.newWork) with
  | some (why, _) => if old.approval.yes then { pr with approval := { yes := false, head := "" }, resetWhy := why } else pr
  | none => pr

/-- The implementing gate's own event (S1; Go `pullRequestEvent`, `core/workflow/held.go:20-91` at 62f305f0): the task's
own pull request takes the place of the state's (`gatePull`). At implementing, the record of the step the task stands
at (`stepRow`, main's 86d67ff9), at the head, moves the task on; off implementing the merger is told what the pull
request now reads (A8, `tellMerger`, as `changeOn` tells it), so a merge of main at the merge moves its mark to the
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
  if stepsPassed t then
    return (st.s, [])
  -- The row of the step t stands at, as the settle reads it, and that step's run: another step's completion moves no
  -- step (Go `core/workflow/held.go:53-56` at 62f305f0).
  let row := stepRow s t
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  -- LEGION 2026-12-18 16:29Z and 17:48Z: a pull request that can change no more holds no completion; one closed without
  -- merging, or merged at another head, ends the hold as the refusal the completion would have had then. LEGION
  -- 20:12Z: where the task's work is on main, it ends by applying the task's step as work on main.
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report, record := row.record } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report,
                           record := row.record } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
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
/-- Go `CauseDeferredReviewExpired` (`core/workflow/approval.go:552-553` at c2101c3a): the expiry of a deferred
merge-state read, not a new GitHub answer (`roundEvent`). -/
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

/-- The cause names an observation that can affect a review round but cannot make passes stale or advance the
implementing gate: GitHub's merge-state answer, a failed read of it, a change of the draft flag alone, or a push to the
branch (Go `RoundOnly`, exported since c2101c3a, `core/workflow/approval.go:570-574`; the copy keeps the name
`roundOnly`). -/
def roundOnly (cause : String) : Bool :=
  cause == CauseMergeState || cause == CauseMergeStateUnread || cause == CauseDraft || cause == CausePush

/-- Ten seconds between GitHub's clock and the daemon's (INFRA-3570 spec v109, R27, "A review of an earlier run"; the
engine's `answerSkew`), in runner milliseconds. -/
def answerSkew : Int64 := 10000

def HeadChecksConcluded : String := "concluded"

/-- A decision taken back: its review is no decision any more; its told marks stay. -/
def takenBack (d : ReviewDecision) : ReviewDecision :=
  { (default : ReviewDecision) with toldHead := d.toldHead, toldState := d.toldState, told := d.told, stuck := d.stuck }

/-- Go's `resetForReplacement` (`core/workflow/approval.go:317-350` at 08819779): the one rule for a replacement pull
request at the task's merge (`replacedAtMerge`), which the settle (`oweCarriedRerun`) and each pull request event of
the task (`pullRequestStep`) apply: the replacement is a reset of its own. It inherits neither the approval nor the
reruns of the pull request it replaced, and holds no approval of its own, so its approval reads no, told why
(`replacedWhy`), the merger is told to hold while it stands open, and the task is bound to it (`boundToOwn`). What it
owes in place is joined with the stale steps the replaced one still owed (`bindReruns`): at the head the replaced pull
request last stood at (`mergePullHead`), the same code, its own review round alone (`stalePlaces` without testing), and
a delivered start of the first stays; at any other head, or where the record holds no row of the replaced one, what a
new commit owes (`stalePlaces` with testing), and the first starts again even where an earlier start of it was
delivered. The bind, the reset and the merger's word happen together, and only where the state's pull request is the
task's own, the replacement's row: with another one loaded nothing changes, and the rule applies again at the next
settle or event (`Faults/ReplacementInherits.lean`, `Faults/SettleKeepsReplaced.lean`). -/
def resetForReplacement (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if !replacedAtMerge t || pr.state == "" || pr.repo != t.pullRepo || pr.number != t.pullNumber then st
  else
    let why := replacedWhy t
    let newCode := t.mergePullHead == "" || t.mergePullHead != pr.head
    let st := { st with s.tasks := putTask st.s.tasks ti (boundToOwn t),
                        s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why }
    -- Since a0b5c07f (Go `approval.go:366-371`, commit c1c7d0b2) the reviewer's decision, a review of the replaced
    -- pull request, is taken back (`takenBack`), so no rerun of the review round passes on it.
    let place := rolePlace t Reviewer
    let (row, ok) := rowOf st.s.rows t.id place Reviewer
    let st := if place != 0 && ok && row.decision.state != "" then
        { st with s.rows := putRow st.s.rows { row with decision := takenBack row.decision } }
      else st
    tellMerger (bindReruns st ti why (stalePlaces st.s t newCode) newCode) ti

/-- Whether `resetForReplacement` resets the task at `ti` (Go's `resetForReplacement` returns it since a0b5c07f,
commit 4187ac3c): its merge stood on a pull request a replacement since took the place of, and the state's pull request
is that replacement, the task's own. -/
def resetsForReplacement (st : Stepping) (ti : Nat) : Bool :=
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  replacedAtMerge t && pr.state != "" && pr.repo == t.pullRepo && pr.number == t.pullNumber

/-- `resetForReplacement` changes nothing of a task whose own pull request replaced none at its merge. -/
theorem resetForReplacement_of_not (st : Stepping) (ti : Nat)
    (h : replacedAtMerge (st.s.tasks.getD ti default) = false) : resetForReplacement st ti = st := by
  unfold resetForReplacement
  dsimp only
  rw [h]
  rfl

/-- Go's `resetOn` reads a task held at its merge as at it (`core/workflow/approval.go:427-428` at a0b5c07f, commit
250e434d): standing there, or held there, since a hold keeps the task's place and it stands there again once released. -/
def resetAtMerge (t : Task) : Bool :=
  standing t == Merging || t.state == TaskHeld && (stepAt t t.«at»).1.phase == Merging

/-- The arm of Go's `resetOn` for an approval that reads yes (`core/workflow/approval.go:304-306` at c2101c3a), kept as
the copy's own helper so the proofs that read a reset keep their shape: the approval is cleared (`Approval{}`: no, and
no approved head) with why, and where the task is at its merge (`resetAtMerge`, since a0b5c07f also held there) the
stale steps run again (`rerunAgain`, with the reason the reset just wrote); a task anywhere else gets no reruns
(`Faults/ResetJoinsWaiting.lean`). Before c2101c3a the reset wrote `approval.yes := false` alone
(`Faults/ResetKeepsApprovedHead.lean`). -/
def resetApproval (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  if !st.s.pullRequest.approval.yes then st
  else
    let reset := { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why }
    if resetAtMerge (st.s.tasks.getD ti default) then rerunAgain reset ti why stale newCommit else reset

/-- Go's `resetOn` (`core/workflow/approval.go:420-437` at a0b5c07f): where the event `x` of the task's own pull request
is a reset event (`resetBy`), an approval that reads yes is cleared with why (`resetApproval`). Where it already reads
no, only a head change without a forward merge of main (`testing`) at the merge acts. Since 08819779 each reset that
applies names its own cause: the approval's reason becomes this one, never an earlier reset's (a dismissal's where a
head move now makes the testing passes stale too), and the steps it makes stale run again owed for it (`rerunAgain`;
`Faults/ResetKeepsEarlierWhy.lean`); a dismissal without an approval has nothing to reset. Before c2101c3a that arm
acted only where a rerun was already owed (`Faults/ResetNeedsReruns.lean`). Since a0b5c07f (commit 250e434d) a task
held at its merge counts as at it (`atMerge`): it stands there again once released, so its reruns are bound here too,
and their first start waits for the release (`oweRerun` owes none while it is held; the release's settle starts it). -/
def resetOn (st : Stepping) (ti : Nat) (x : OwnEvent) : Stepping :=
  match resetBy x with
  | some (why, testing) =>
    let stale := stalePlaces st.s (st.s.tasks.getD ti default) testing
    if st.s.pullRequest.approval.yes then resetApproval st ti why stale testing
    else
      let t := st.s.tasks.getD ti default
      if testing && resetAtMerge t then
        rerunAgain { st with s.pullRequest.resetWhy := why } ti why stale true
      else st
  | none => st

/-- The index in `linked` of the pull request `repo`#`number`. -/
def linkedIndex (linked : List PullRequest) (repo : String) (number : Int64) : Nat × Bool :=
  match linked.findIdx? (fun pr => pr.repo == repo && pr.number == number) with
  | some i => (i, true)
  | none => (0, false)

/-- Go's `roundAsks` (`core/workflow/review.go:669-686` at 08819779): `judge` over the review round of `task` in `s` and
the pull request `key` names, the task's own (`State.ownsPullRequest`) or one of its linked ones (`linkedIndex`): false
where the task is not in `s`, its round does not stand (`roundStands`), or the round holds no such pull request. It
stands here, after `linkedIndex`. -/
def roundAsks (s : State) (task : String) (key : PullRequestKey) (judge : Task → Row → PullRequest → Bool → Bool) :
    Bool :=
  let (ti, ok) := taskIndex s.tasks task
  let t := s.tasks.getD ti default
  if !ok || !roundStands t then false
  else
    let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
    if s.ownsPullRequest { (default : PullRequest) with repo := key.repo, number := key.number } then
      judge t row s.pullRequest true
    else
      let (li, found) := linkedIndex s.linked key.repo key.number
      if found then judge t row (s.linked.getD li default) false else false

/-- Go's exported `RoundWaitsOnMergeState` (`core/workflow/review.go:649-658` at 08819779), named as Go names it: the
copy's `roundWaitsOnMergeState` is Go's unexported helper of the same letters. The review round of `task` stands in `s`
and waits on GitHub's merge state for the pull request `pr` names: an approval of it stands, an approval a forward merge
carried among them, and the merge state the record holds for its head does not end the round (`approvalWaits`). The
state serves the round's merge wait where it holds; it decides nothing. -/
def RoundWaitsOnMergeState (s : State) (task : String) (pr : PullRequestKey) : Bool :=
  roundAsks s task pr approvalWaits

/-- Go's exported `RoundReadOwed` (`core/workflow/review.go:660-667` at 08819779), named beside
`RoundWaitsOnMergeState`: the review round of `task` stands in `s` on an approval of the pull request `pr` names that
GitHub's next answer about its head can end (`approvalReads`), whatever merge state the record holds: the read of
GitHub's merge state the engine asks for that round (the engine's `mergeStateOwed`). It decides nothing. -/
def RoundReadOwed (s : State) (task : String) (pr : PullRequestKey) : Bool :=
  roundAsks s task pr approvalReads

/-- The newest deciding review a pull request consumed, by GitHub's order. -/
def reviewFresh (pr : PullRequest) (rv : Review) : Bool :=
  rv.id == 0 || rv.submitted > pr.seenAt || rv.submitted == pr.seenAt && rv.id > pr.seenId

def seenBy (pr : PullRequest) (rv : Review) : PullRequest :=
  if rv.id == 0 || !reviewFresh pr rv then pr else { pr with seenAt := rv.submitted, seenId := rv.id }

/-- Go's `startApproval` (`core/workflow/approval.go:352-365` at c2101c3a): a deciding review can approve only the head
it read: an approval of the head of the task's pull request sets the approval to yes at that head; an approving review
of another head sets nothing. A request for changes clears an approval that reads yes (`resetBy`), without starting
reruns: the round itself can return the work (A5(d)). -/
def startApproval (st : Stepping) (d : ReviewDecision) (rv : Review) : Stepping :=
  let pr := st.s.pullRequest
  if d.state == DecisionApproved then
    if d.head == "" || d.head != pr.head then st
    else { st with s.pullRequest.approval := { yes := true, head := d.head } }
  else if pr.approval.yes && (resetBy (.review rv)).isSome then
    { st with s.pullRequest.approval := { yes := false, head := "" },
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

/-- Go's `reviewOn` (`core/workflow/approval.go:397-500` at c2101c3a; `:495-612` at 62f305f0): the review event
(LEGION's Q5) applied in a standing or held round (`roundEvent` refuses any other since c2101c3a): who decides, of
which run, and what it decides (INFRA-3570 spec v109, R27, "Who decides", "A review of an earlier run", "A review
round"; the round settles after, `roundAfter`), and the approval it sets or resets (A1, A5(c), A5(d); Q3; spec v117,
R13). The branch for a review outside the round (896d456b's `if !roundStands(t) && !roundHeld(t)` arm: a request for
changes that reset the approval and returned the task from its merge, or reset it before the merge) is gone with
c2101c3a. Since 08819779 an App review of the reviewer's rerun at the merge decides only where it names the rerun's own
raised entry (`rerunEntryRaised`). A task whose step waits for a verifying (`WaitVerifying`) runs no round: a review
that would decide is seen (consumed) and decides nothing (main's #11141 guard of the engine's review, which S3 carries
into the core: cef7f647, a9cc8390; `approval.go:598-605` at 62f305f0). -/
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
  -- An App review of the reviewer's rerun at the merge names the rerun's entry: one that names none, as a claim serving
  -- no task of the rerun or a replay of its submission does, cannot decide it, nor can one of the run before the rerun
  -- while the rerun's start waits for its agent or a later entry is owed and not raised (`rerunEntryRaised`; Go
  -- `core/workflow/approval.go:556-562` at 08819779; `Faults/RerunReviewAnyEntry.lean`).
  -- A task held at its merge is read as running there, since the review of its held round reaches here too
  -- (Go `approval.go:587-593` at a0b5c07f, commit 805c2686).
  let rerunning := if t.state == TaskHeld then { t with state := TaskRunning } else t
  if rv.byApp && reviewRerun rerunning && (rv.entry == 0 || !ran || !rerunEntryRaised st.s t place entry) then
    return st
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
  -- A task whose step waits for a verifying (the hold of a rejoin or a return while the issue's merged change verifies)
  -- runs no round: nothing re-attests while a task verifies, so its review is seen and decides nothing, and the next
  -- change, after the verifying ends, opens the round again (LEGION's rule and ruling (a); main's #11141; Go
  -- `core/workflow/approval.go:598-605` at 62f305f0).
  if t.wait == WaitVerifying then return st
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

/-- Go's `carryLegacyApproval` (`core/workflow/approval.go:531-550` at c2101c3a), for a forward head move while the task
stands at its merge, its own pull request open, its line with a reviewer's step, no approval read yes, never reset and
no rerun owed: a pre-upgrade decision proves the approval at the starting head `from_` only. A reviewer's row that
approved exactly that head carries the approval to it; otherwise the reviewer's step runs again in place
(`rerunAgain`, no new commit), with why, rather than leave the merger waiting for a review that has no running round. -/
def carryLegacyApproval (st : Stepping) (ti : Nat) (from_ : String) : Stepping :=
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  let place := rolePlace t Reviewer
  if place == 0 || standing t != Merging || pr.state != PullRequestOpen || pr.approval.yes || pr.resetWhy != "" ||
      !t.reruns.isEmpty then st
  else
    let d := (rowAt st.s.rows t.id place Reviewer).decision
    if from_ != "" && d.state == DecisionApproved && d.head == from_ then
      { st with s.pullRequest.approval := { yes := true, head := d.head } }
    else
      let why := "no recorded approval names the prior head"
      rerunAgain { st with s.pullRequest.resetWhy := why } ti why [place] false

/-- Go's `changeOn` (`core/workflow/approval.go:502-529` at c2101c3a): a change of a pull request of the task, as the
event carries it. The task's own (`State.ownsPullRequest`; S1) takes the place of the state's, the fields the core alone
writes kept (its approval, why it last reset, the merger's mark and the reviews it consumed, LEGION's Q5): a GitHub
snapshot cannot overwrite them. A head change without a forward merge of main (`newWork`) resets the approval
(`resetOn`, R13 v117); since c2101c3a any other head move carries a pre-upgrade approval or owes the reviewer
(`carryLegacyApproval`); then the merger is told what it now reads (A8, `tellMerger`). A linked one takes its place
among `Linked`, its decision kept and taken back where it no longer stands at the head (INFRA-3570 spec v109, R27,
"Linked pull requests"; N5). -/
def changeOn (st : Stepping) (ti : Nat) (p : PullRequestEvent) : Stepping := Id.run do
  let pr := p.pullRequest
  if st.s.ownsPullRequest pr then
    let old := st.s.pullRequest
    let st := { st with s.pullRequest := { pr with approval := old.approval, resetWhy := old.resetWhy,
                                                   mergerTold := old.mergerTold, seenAt := old.seenAt,
                                                   seenId := old.seenId } }
    let st :=
      if p.newWork then resetOn st ti (.change old st.s.pullRequest true)
      else if old.head != pr.head then carryLegacyApproval st ti old.head
      else st
    return tellMerger st ti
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
core moots that episode (kind `round`, `roundSubject`, the task's `round`) by `NoLongerWanted`, R7's moot close (Go
`endRound` and `mootRound`, `core/workflow/review.go:565-579` at c2101c3a; the obligation's `answered` close is the
reviewer's next accepted report, `report`), and clears the task's `round`. -/
def endRound (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.round != 0 && !(roundDue st ti && roundStands t && !roundWaits st.s t) then
    let st := (emit st { (default : Effect) with
      kind := EffectMoot
      moot := { kind := ObligationRound, subject := roundSubject st.s.issue t.id, episode := t.round,
                by_ := Core.NoLongerWanted } }).2
    { st with s.tasks := putTask st.s.tasks ti { t with round := 0 } }
  else st

/-- Go's `clearRound` (`core/workflow/review.go:581-591` at c2101c3a): the reviewer's completion frees the task at `ti`
to open another episode, and answers the episode the report closed (0 where it held none), which `report` closes
`answered` after all its other effects. -/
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
(`read_merge_state`), and two askers would read GitHub twice.

A task whose step waits for a verifying (`WaitVerifying`) runs no round (`reviewOn`): no fact settles one. A read of
the merge state that ends its deferred read still ends that wait and tells why the round stands stuck (`tellStuck`), as
the read's expiry does (`tellDeferredReviewExpired`) and as main's engine does on that read (`finishDeferredReview`,
which #11141's guard in `settleReview` does not reach). Go `core/workflow/approval.go:688-725` at 62f305f0 (cef7f647,
a9cc8390). -/
def roundAfter (st : Stepping) (ti : Nat) (by_ : String) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let mut st := st
  if roundStands t && !st.s.lingers then
    let place := rolePlace t Reviewer
    let row := rowAt st.s.rows t.id place Reviewer
    let pr := st.s.pullRequest
    let readEnds := by_ == CauseMergeState && deferredFor row pr &&
      (pr.mergeability == MergeabilityMergeable ||
        conflictRound pr && pr.mergeability == MergeabilityConflicting && pr.headChecks == HeadChecksConcluded)
    if readEnds then
      st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
    let row := rowAt st.s.rows t.id place Reviewer
    if t.wait == WaitVerifying then
      let r := reviewRound st.s t row st.«at»
      if readEnds && r.outcome == .roundStuck then
        st := tellStuck st t row r (summaryOf by_)
    else
      let (word, writer) := handoffOf Reviewing
      let word := if writer != row.role then "" else word
      let (entry, _) := entryRun st.s.runs t.id place Reviewer
      let (ended, worked) := endingOf st.s { t with «at» := place } Reviewing row entry
      st := settleRound st ti row (summaryOf by_) st.«at»
        { word, version := row.version, role := row.role, session := row.session, head := row.commit,
          verdict := row.verdict, summary := row.summary, body := row.report, record := "" } ended worked
  return endRound st ti

/-- The widened `pull_request` event (S3; Go `roundEvent`, `core/workflow/approval.go:709-750` at 08819779). The expiry
of a deferred merge-state read (`CauseDeferredReviewExpired`) ends the wait the reviewer's row holds on the event's pull
request, wherever the task stands, and tells the owner why a round stands stuck, where the tree does not linger
(`deferredReviewExpired`, `approval.go:718-722`; before 08819779 it told a standing round alone and kept the wait,
`Faults/ExpiryKeepsWait.lean`), and changes nothing else. Since c2101c3a a review, like a change only the review round
reads (`roundOnly`), changes nothing where the round neither stands nor is held from its place. At implementing, any
other change of the task's own pull request is the implementing gate's, as before (`pullRequestEvent`). Elsewhere the
review event or the change applies, then the round settles (`roundAfter`), except for a passed task whose work is on
main: as S1's `pullRequestEvent` does, the event writes the round's own record and moves nothing, so the pass is kept
(LEGION 2026-12-17 22:52Z: no step changes such a task except to close it). -/
def roundEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if p.cause == CauseDeferredReviewExpired then
    let st := deferredReviewExpired { s, effects := [], «at» } t p.pullRequest «at»
    return (st.s, st.effects)
  if (p.cause == CauseReview || roundOnly p.cause) && !roundStands t && !roundHeld t then return (s, [])
  if standing t == Implementing && p.cause != CauseReview then
    return pullRequestEvent s «at» p
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  -- An App review from the standing reviewer after its completion answers the notice (R27, "A stuck round"); under
  -- `review_on_github: comment` no review of the review App is (Go `approval.go:628-630` at c2101c3a).
  let answered := p.cause == CauseReview && p.review.byApp && !s.pullRequest.commentReviews &&
    p.review.claim == reviewerClaim s t && p.review.claim != "" && p.review.submitted != 0 &&
    -- Since a0b5c07f (Go `approval.go:781-786`, commit a0b5c07f): a completion of 0 is the zero time, before every
    -- review with a submission time, as the engine's `reviewersAnswer` read it.
    (row.completed == 0 || p.review.submitted > row.completed + answerSkew)
  let st : Stepping := { s, effects := [], «at» }
  let st := if p.cause == CauseReview then reviewOn st ti p.review else changeOn st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- Go's `pullRequestStep` (`core/workflow/approval.go:752-772` at 08819779), `Step` at a `pull_request` event: first the
rule for a replacement pull request at the merge of the event's task (`resetForReplacement`), whatever the event's
cause, so that no later rule of the event reads the approval or the reruns of the pull request the replacement replaced
(`Faults/ReplacementInherits.lean`); then the implementing gate's own event for an event with no cause
(`pullRequestEvent`), else the widened one (`roundEvent`, S3). The reset's effects come first. -/
def pullRequestStep (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  let selected := taskIndex s.tasks p.task
  let st : Stepping := { s, effects := [], «at» }
  let st := if selected.2 then resetForReplacement st selected.1 else st
  let out := if p.cause == "" then pullRequestEvent st.s «at» p else roundEvent st.s «at» p
  (out.1, st.effects ++ out.2)

/-- Where the event's task holds no replacement at its merge, `pullRequestStep` is the gate's or the round's event
alone, as before 08819779. -/
theorem pullRequestStep_unreplaced (s : State) («at» : Core.Time) (p : PullRequestEvent)
    (h : replacedAtMerge (s.tasks.getD (taskIndex s.tasks p.task).1 default) = false) :
    pullRequestStep s «at» p = if p.cause == "" then pullRequestEvent s «at» p else roundEvent s «at» p := by
  have hr : resetForReplacement { s, effects := [], «at» } (taskIndex s.tasks p.task).1 =
      { s, effects := [], «at» } := resetForReplacement_of_not _ _ h
  unfold pullRequestStep
  dsimp only
  rw [hr, ite_self]
  cases p.cause == "" <;> rfl

/-- The task `id` runs at `place` and waits for nothing: the one case where a report behind its role's entry sends
that entry again (LEGION, 2026-12-16 16:31Z, on INFRA-6532's finding that the re-owe reached a task waiting for its
agent while another task held it). A task in any wait — for its agent, its children, an attestation or a join — gets
the refusal alone, and the release of its wait owes a fresh entry. -/
def runsFreeAt (tasks : List Task) (id : String) (place : Int64) : Bool :=
  (taskIndex tasks id).2 && (tasks.getD (taskIndex tasks id).1 default).state == TaskRunning &&
    (tasks.getD (taskIndex tasks id).1 default).wait == "" && (tasks.getD (taskIndex tasks id).1 default).«at» == place

/-- Go's `runsStep` (`core/workflow/step.go:710-720` at 62f305f0, which takes `place` since main's c705268a): the task
`t`, running at `step` at `place`, runs that step: it does not wait for its agent (a held
start, which raises no run while the agent is busy), and no start of it there is owed above the run the record holds
there (`supersedingEntry`: a refused start, whose run the record does not hold). LEGION's decision of 2026-12-19
(#10082 design row 3, option (iii)): a task whose owed start has no run makes no role run its phase (`runsAt`, which
passes the task's own place), as main, which stops such a task, never counts it; nor does it have a current run there
(rule 9a, which passes the place `activePlace` admitted). A task that runs no run and is owed nothing (a carried task)
still runs its step. -/
def runsStep (s : State) (t : Task) (place : Int64) (step : LineStep) : Bool :=
  let entry := (entryRun s.runs t.id place step.role).1.entry
  t.wait != WaitAgent && supersedingEntry s.owed t.id place step.role entry == entry

/-- Go's `runsAt` (doc.go; `core/workflow/step.go:722-730` at 62f305f0): some running task stands at `p` with `role` on
its place and runs that step (`runsStep`). -/
def runsAt (s : State) (p : Phase) (role : String) : Bool := Id.run do
  for t in s.tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && t.state == TaskRunning && step.phase == p && step.role == role && runsStep s t t.«at» step then
      return true
  return false

/-- Go's `ReportPlaced` (rule 9a; `core/workflow/step.go:881-914` and `reportPlaced`, `:931-939` at 62f305f0, main's
c705268a): `r` is of an active place of `t` and of `t`'s own current run there: `rolePlace` gives `r.role` such a
place, `t` runs its step there (`runsStep`: a task that waits for its agent has no current run, whatever another task
runs), and `r`'s own run of `r.role`, where one is found, ran at an active place of `t`. A task whose own place is no
active place (it stands at no place of its line) is outside rule 9a, and the rules after it answer its report as
before. -/
def reportPlaced (s : State) (t : Task) (place : Int64) (r : Report) : Bool :=
  !activePlace t t.id t.«at» ||
    (activePlace t t.id place && (!(stepAt t place).2 || runsStep s t place (stepAt t place).1) &&
      (!(reportedRun s r).2 || (reportedRun s r).1.role != r.role ||
        activePlace t (reportedRun s r).1.task (reportedRun s r).1.place))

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
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let (entry, ran) := if place == 0 then roleEntryRun s.runs r.role else (entry, ran)
  if place == 0 && ran then
    row := rowAt s.rows entry.task entry.place r.role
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
  -- Rule 9a: phase alone would also read as current a report of another place of `t` whose phase is `t`'s, or one
  -- another task running `r.role` makes current, so past this rule a report of `t`'s phase is of `t`'s active place and
  -- of `t`'s own current run there. A rerun's report is of its stale step's phase, never `Merging`, so it never meets
  -- this refusal, and `rerun` still makes it current (Go `core/workflow/step.go:134-144` at 62f305f0).
  if reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands || rerun
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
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

  row := { row with reviews := reviewHistory s t row r.role }
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  let deferred := current && technicalReadOwed s t row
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
  -- A step that runs again in place at the merge records its pass and moves nothing, at every phase (LEGION
  -- 2026-12-17 23:31Z, point 2: "a pass records and moves nothing, a fail returns the task as R24 says"): its pass is
  -- `rerunPassed`, never `moveOn`, so the task does not leave its merge while a rerun is owed (16:27Z).
  let mut answeredRound : Core.EffectID := 0
  if phase == Planning || phase == Retro then
    st := if rerun then rerunPassed st ti place worked else moveOn st ti carried ended worked
  else if phase == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if rerun then
      st := rerunPassed st ti place worked
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if phase == Testing || phase == StepPhase then
    if phase == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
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
    let (episode, st') := clearRound st ti
    answeredRound := episode
    st := settleRound st' ti row byCompletion «at» carried ended worked
    st := endRound st ti
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  -- The deferred technical read is the one read of GitHub's merge state the core asks (4acf7572; Go `step.go:288-292` at
  -- c2101c3a); every other read stays the engine's (`askMergeState`) until S3b moves the read request.
  if deferred then
    st := (emit st { (default : Effect) with
      kind := EffectReadMergeState
      read := { repo := pr.repo, number := pr.number } }).2
  st := settleAttestations st
  -- The prior round episode stays open in the table until the other effects, a next round's open included, are applied:
  -- its `answered` close is the report's last effect (Go `core/workflow/step.go:293-299` at c2101c3a).
  if answeredRound != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectClose
      close := { kind := ObligationRound, subject := roundSubject s.issue t.id, episode := answeredRound,
                 outcome := Core.Answered } }).2
  return (st.s, st.effects)
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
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
    let (holds, st') := holdsStart st t w.start.movedBack w.start.report w.start.reason default
    st := st'
    if holds then
      st := rememberHeldRetroAgent st t.id
      continue
    let t := st.s.tasks.getD ti default
    st := enterReady st t step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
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
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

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
    let t := { t with state := TaskRunning }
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

/-- Go's `returnsLacking` (`core/workflow/settle.go:82-94` at 62f305f0): the settle's last pass returns task `t` of
`s`: the plan attests, the tree does not linger,
`t`'s own pull request did not merge to main (it would stand as on main, `standsOnMain`, or as merged at the merge's
gate, `mergeAttested`; a merge into another issue's branch is no merge of its work), `t` passed, or merges and waits for
attestation at the merge's gate, which has not merged it, and `t` is in one of the pass's cases: its own head's read
stands and lacks an input (`readLacksInput`); or it implements and cannot be read, no run of it at its place standing in
the current generation (`unreadable`); or it implements and its pass went stale (`passMoved`). If it has an
implementation place, the pass holds it instead while a task in the pass's initial state verifies (`returnLacking`). -/
def returnsLacking (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    (readLacksInput s t || implements t && unreadable s t || implements t && passMoved s t)

/-- Go's `rejoinsUnread` (`core/workflow/settle.go:96-105` at 62f305f0): the settle's last pass rejoins task `t` of `s`
(`rejoinAttester`: a new join, its own step
runs again): the plan attests, the tree does not linger, `t`'s own pull request did not merge to main (it stands as on
main and holds no task, or as merged at the merge's gate), `t` passed, or merges and waits for attestation at the
merge's gate, implements nothing, and cannot be read (`unreadable`: with no run in the generation no read of its head is
ever asked, so its gate would stay shut, and the rejoin runs its step again, whose run lets the read be asked) or its
pass went stale (`passMoved`). With a nonempty line the pass calls `rejoinAttester`, which holds the task if its
attesting step exists and a task verifies. -/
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
    let row := rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role
    if !approvedOnReport row then ("", false)
    else (row.decision.head, forwardDue t row.decision.head)

/-- Go's `returnLacking` (`core/workflow/settle.go:119-153` at 62f305f0), the settle's last pass: each task of the
state the pass begins with (`s0`) that the pass
returns (`returnsLacking`) goes back to its last implementation step by the return of a failed input (`returnInput`):
it runs again, its count of returns raised, and its start, the ordinary start of that step, is owed or held carrying
its own head as the one that failed, so its implementer brings the input in, or makes the head the current generation
can read; a task that merges reaches the merge's gate again only through a read of its new head. When a task of `s0`
verifies (`aTaskVerifies`), the pass holds an eligible return instead (`waitVerifying`). An eligible rejoin with a
nonempty line goes through `rejoinAttester`, which holds it while a task verifies. A task whose own pull request merged
to main stays: it stands as on main and holds no task, or stands as merged at the merge's gate. If neither branch is
selected, including when the line is empty, a due read of whether only merges of main lead from its head to its pull
request's head (`forwardWaits`) is asked (`readForward`), once per step. -/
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

/-- Go's `rerunStarted` (`settle.go:77-87` at a0b5c07f): something starts or runs `t`'s stale step at `place` in `s`'s
generation: a start the core owes there, a start held there for its agent in the generation, or an open run there of the
generation. A run raised there that is no longer open runs nothing (commit 94eeafa5): the step's pass before the merge,
or a rerun's run a settle ended. -/
def rerunStarted (s : State) (t : Task) (place : Int64) : Bool :=
  s.owed.any (fun o => o.task == t.id && o.place == place) ||
    s.agentWaiters.any (fun w => w.generation == s.generation && w.task == t.id && w.place == place) ||
    s.openRuns.any (fun r => r.generation == s.generation && r.task == t.id && r.place == place)

/-- One task of Go's `oweCarriedReruns` (`core/workflow/settle.go:55-66` at 08819779): the task at `ti`, whose merge
stood on a pull request a replacement since took the place of (`replacedAtMerge`), owes what the replacement owes
instead (`resetForReplacement`), whether or not something starts its old first rerun
(`Faults/SettleKeepsReplaced.lean`); else, standing at its merge with reruns whose first stale step nothing starts in
the state's generation (`rerunStarted`), it has that step started again in place (`oweRerun`, as the merge's entry owes
it), told why the task's reruns are owed (`Task.rerunWhy`). -/
def oweCarriedRerun (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  -- Since a0b5c07f (`settle.go:68-75`, commits 4187ac3c and 54283899): the reset applies only where the settle loaded the
  -- replacement's row, else the carried first rerun is started as any other's. A lingering tree starts no rerun: since
  -- S3's Q4 that guard is `oweRerun`'s own (Go `settle.go:63-73` at ea608809).
  if resetsForReplacement st ti then resetForReplacement st ti
  else
    match t.reruns.head? with
    | none => st
    | some place =>
      if standing t != Merging || rerunStarted st.s t place then st
      else oweRerun st ti

/-- Go's `oweCarriedReruns` (`settle.go` at ee7c1f79; CHECK's S3OnMain finding of 2026-12-20 18:16Z): a re-admission
carries a task's reruns into a new generation, while the end of the old generation's runs and of its held and owed
starts (`endOverRuns`, the agent wait's withdrawal) leaves none of the rerun's own starts standing, so without this the
task stays idle at its merge with its merger told to hold. Each task in turn (`oweCarriedRerun`): a start, and the reset
of a replacement, write no task but the one at hand, so each reads its task as the pass began, as Go's loop over the
tasks the pass began with does (`settle.go:56`). -/
def oweCarriedReruns (st : Stepping) : Stepping :=
  (List.range st.s.tasks.length).foldl oweCarriedRerun st

/-- Go's `settle` (`core/workflow/settle.go:28-46` at 62f305f0): where no task verifies, the end of each wait for a
verifying (`releaseVerifying`) first, then the attestation settle, the end of the runs that are over, the release of
the retro held for children, the join of the tasks whose join wait a re-admission carried, the start of each stale step
a re-admission carried that nothing starts, or the reset of a task whose merge a replacement pull request took
(`oweCarriedReruns`), and the return of each task whose own head's read lacks an input. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (oweCarriedReruns (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations
    (releaseVerifying st)) none))))
  (st.s, st.effects)

/-- Go's `settleStart` (`settle.go`): the run end alone, before a start runs `starting` again. -/
def settleStart (s : State) (at_ : Core.Time) (starting : StartPlace) : State × List Effect :=
  let st := endOverRuns { s, effects := [], «at» := at_ } (some starting)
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
  else (s, [])

end Workflow
