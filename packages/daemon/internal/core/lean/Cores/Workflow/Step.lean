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
`plan/validate_steps.go:138-142`). The engine's own read covers each step of a join (`stepAgentsForStart`,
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

/-- The move into `t`'s merge takes a merge already made (`takeMerge`): the task's own pull request merged to main and
no close is held (`takesMergeAtMove`). Since S3 it waits while a stale step of `t` still has to pass again
(`t.reruns`): the merge holds until every owed rerun passed (A8; R24's "in order, so that no step starts before the
steps before it passed again"; LEGION 2026-12-18 16:27Z, after the probe that showed a hand-merged pull request taken
at an entry with a rerun still owed, the task leaving its merge with its reruns dropped). -/
def takesMergeNow (s : State) (t : Task) : Bool := takesMergeAtMove s t && t.reruns.isEmpty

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

/-- Go's `tellMerger` (`core/workflow/approval.go:144-179` at c2101c3a; INFRA-3570 spec v117, R13 and A8): the merger
of the task at `ti`, standing at its merge, is told it may merge the head where no stale step runs again and, on a line
with a reviewer's step (`needsReview`), the approval reads yes; else to hold. It is told once for each head and status
(`PullRequest.mergerTold`). A task at a line with a reviewer's step whose approval reads no, never reset, with no rerun
owed, is told nothing: a pre-upgrade task already at this head has no saved approval, and a fact that leaves no rerun
owed must not give its merger a hold it cannot lift (`approval.go:151-155`). A line with no reviewer's step merges on
no stale step, in its own words (`approval.go:174-176`). -/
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

/-- S3: after a task's entry at `step`, a task that reaches its merge with steps whose pass went stale on the way runs
the first of them again in place there, and its merger holds (INFRA-3570 R24: "once the last step of the task passed";
R13; A8). -/
def afterEntry (st : Stepping) (t : Task) (step : LineStep) : Stepping :=
  if step.phase == Merging && !t.reruns.isEmpty then
    let ti := (taskIndex st.s.tasks t.id).1
    tellMerger (oweRerun st ti st.s.pullRequest.resetWhy) ti
  else st

def enter (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) :
    Stepping := Id.run do
  let st := forgetRunningAgent st t.id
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
  st := leftFrom st input place
  input := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1, reruns := [] }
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
told to nobody (main's `returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). Since
c2101c3a a return that carries no report (`carried` empty: a GitHub rejection before the reviewer's report) gives each
failed input the return's `reason` as its review words, since a linked rejection's words need not be on the attester's
own decision row (Go `core/workflow/attest.go:882-886` at c2101c3a). -/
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
  { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with reruns := [] } }

/-- S3 (LEGION, 2026-12-17 23:31Z, point 2): the stale step at `place` passed again in place at the merge. Its run ends
passed, so the task no longer holds that step's agent (S3OnMain's finding of 2026-12-20 10:58Z: kept, two tasks'
crossed reruns each waited for the other's finished agent), it leaves the task's reruns, and the next stale step runs.
With none left the merge already made of the task's own pull request is taken here (`takesMergeNow`), since the move
that would have taken it ran before that merge (CoreDeletions-2's bc1627a4, CHECK's stall of 2026-12-20 22:09Z; Go
`approval.go:224-247` at bc1627a4); else the merger is told (A8). -/
def rerunPassed (st : Stepping) (ti : Nat) (place : Int64) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if t.reruns.head? != some place then return st
  let t := { t with reruns := t.reruns.drop 1 }
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := forgetRunningAgent st t.id
  let st := (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultPassed } }).2
  let (step, ok) := stepAt t t.«at»
  if ok && takesMergeNow st.s t then
    return takeMerge st t step (claimOf st.s t t.«at») default
  return tellMerger (oweRerun st ti st.s.pullRequest.resetWhy) ti

def markStuckRound (st : Stepping) (row : Row) (r : Round) (answered : Bool) : Stepping × Bool :=
  let word := stuckWord r
  let row := rowAt st.s.rows row.task row.place row.role
  let d := if r.other > 0 then (st.s.linked.getD (r.other - 1) default).decision else row.decision
  if d.stuck.contains word then (st, answered)
  else
    let d := { d with stuck := d.stuck ++ [word] }
    if r.other > 0 then
      let linked := st.s.linked
      let pr := { linked.getD (r.other - 1) default with decision := d }
      ({ st with s.linked := linked.set (r.other - 1) pr }, true)
    else ({ st with s.rows := putRow st.s.rows { row with decision := d } }, true)

/-- Recording a stuck round writes only the selected review decision. -/
theorem markStuckRound_frame (st : Stepping) (row : Row) (r : Round) (answered : Bool) :
    { (markStuckRound st row r answered).1 with s.rows := st.s.rows, s.linked := st.s.linked } = st := by
  by_cases other : r.other > 0
  · by_cases seen : (st.s.linked.getD (r.other - 1) default).decision.stuck.contains (stuckWord r) = true <;>
      simp only [markStuckRound, other, seen, ↓reduceIte] <;> rfl
  · by_cases seen : (rowAt st.s.rows row.task row.place row.role).decision.stuck.contains (stuckWord r) = true <;>
      simp only [markStuckRound, other, seen, ↓reduceIte] <;> rfl

def stuckReviewerTopic (s : State) (t : Task) (place : Int64) : String :=
  let reviewer := reviewerClaimAt s t place
  if reviewer != "" && isIssueKey s.issue then roleTopicPrefix ++ reviewer else ""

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
  let (st', tells) := markStuckRound st row r answered
  st := st'
  if !tells then return st
  let topic := stuckReviewerTopic st.s t row.place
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

/-- Go's `roundOpens` (`core/workflow/review.go:452-457` at c2101c3a): only the reviewer's completion opens a round;
another fact settles the episode it opened. -/
def roundOpens (st : Stepping) (ti : Nat) (by_ : String) : Stepping :=
  if by_ == byCompletion then openRound st ti else st

/-- Go's `settleRound` (`core/workflow/review.go:397-450` at c2101c3a): settles the round of the task at `ti` on `row`,
its review step's row, at time `at`; `by_` names the fact that caused it, which a notice carries (INFRA-3570 spec v109,
R27). Each exit that moves no task opens the round at the reviewer's completion (`roundOpens`, LEGION 2026-12-17
23:07Z). S3 changes three things: a round stuck on any cause is told once for each head and cause (`tellStuck`, N2); a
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
approval of the own pull request at the decision's head (`moveOnWithApproval`, `review.go:443`). -/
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
    return returnWork st ti 0 carried r.body ended worked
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
def rejoinAttester (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  if t.round != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectMoot
      moot := { kind := ObligationRound, subject := roundSubject st.s.issue t.id, episode := t.round,
                by_ := Core.NoLongerWanted } }).2
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1,
                joinAttempt := t.joinAttempt + 1, reruns := [], round := 0 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

/-- Go's `settlePass` (`attest.go`), one whole pass of the settle of the attestations: the finish (`finishAttested`),
then, over the tasks the finish left, each stale join rejoined, and each wait for attestation whose work stands moved
on (its merge's gate read on the way), or rejoined where the task implements nothing and its work was rejected, its
reviewer's row holds no report on this join, or its join is no longer current; since S3 a task at its merge does not
move on while a stale step of it still has to pass again (`reruns`). -/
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
    -- holds none (`rejoinedRow`; LEGION 2026-12-19 11:30:16Z).
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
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
    -- the run named (Go `core/workflow/attest.go:1095-1107` at c2101c3a).
    let pull := if ran then entry.pullRequest else t.pullNumber
    let approvedHead :=
      if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
      else ""
    st := moveOnWithApproval st ti { word, version := row.version, role := row.role, session := row.session,
                                     head := row.commit, verdict := row.verdict, summary := row.summary,
                                     body := row.report } ended worked approvedHead pull
  return st

/-- Go's loop in `settleAttestations`: the whole pass again, at most `fuel` passes, returning early when a pass changes
nothing. A pass changes nothing where it emits no effect and makes no task done: every other write of a pass comes with
an effect it emits (`SettleFixpoint.settle_pass_quiet`). -/
def settleRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := settlePass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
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
  if stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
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
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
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
def CauseOpened : String := "opened"
def CauseSynchronized : String := "synchronize"
def CauseSynchronizedDraft : String := "synchronize_draft"
def CauseSynchronizedDraftObserved : String := "synchronize_draft_observed"
def CauseChecks : String := "checks"
def CauseReviewRequests : String := "review_requests"
def CauseDraftObserved : String := "draft_observed"
def CauseBasePushed : String := "base_pushed"
def CauseLinkedDraft : String := "linked_draft"
def CauseLinkHead : String := "link_head"

/-- The summary of the fact `by_` in a round's notice: the engine's words for a read of GitHub's merge state
(`byMergeState`), a failed read of it (`byMergeStateUnread`), a change of the draft flag alone (`byDraft`) and a push to
the branch (`byPush`), any other summary as it is. Used only for the summary: `roundAfter` reads the cause itself to end
a deferred technical read (Go `summaryOf`, `core/workflow/approval.go:652-664` at 1d26d7c0). -/
def summaryOf (by_ : String) : String :=
  if by_ == CauseMergeState then byMergeState
  else if by_ == CauseMergeStateUnread then byMergeStateUnread
  else if by_ == CauseDraft || by_ == CauseLinkedDraft || by_ == CauseSynchronizedDraft then byDraft
  else if by_ == CausePush || by_ == CauseOpened || by_ == CauseSynchronized || by_ == CauseLinkHead then byPush
  else by_

/-- The cause names an observation that can affect a review round but cannot make passes stale or advance the
implementing gate: GitHub's merge-state answer, a failed read of it, a change of the draft flag alone, or a push to the
branch (Go `RoundOnly`, exported since c2101c3a, `core/workflow/approval.go:570-574`; the copy keeps the name
`roundOnly`). -/
def roundOnly (cause : String) : Bool :=
  cause == CauseMergeState || cause == CauseMergeStateUnread || cause == CauseDraft || cause == CausePush
    || cause == CauseSynchronizedDraft || cause == CauseLinkedDraft

/-- Ten seconds between GitHub's clock and the daemon's (INFRA-3570 spec v109, R27, "A review of an earlier run"; the
engine's `answerSkew`), in runner milliseconds. -/
def answerSkew : Int64 := 10000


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

/-- Go's `rerunAgain`: the steps of `stale` join the reruns of the task at `ti`, the reruns' starts that have not run are
withdrawn (`supersedeReruns`), and the first of the joined reruns runs again in place where the task stands at its
merge, whether or not that first place moved, then the merger is told to hold (A8). A run's report counts only for the
commit that run reviewed (LEGION 2026-12-20 07:20:53Z): on a new commit (`newCommit`) a run already delivered at the
first place reviewed an older commit, so the start owed there supersedes it (rule 7a, refused unspent); with no new
commit such a run reviewed the commit that stands and is that place's one start, so nothing more is owed. Whether that
run was delivered is read before the withdrawal: read after it, a start owed or held and then withdrawn reads as
delivered, and nothing runs at the first place. -/
def rerunAgain (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  let before := st.s.tasks.getD ti default
  let joined := joinReruns before stale
  let delivered := match joined.head? with
    | none => false
    | some first => before.reruns.contains first && rerunDelivered st.s before first
  let st := supersedeReruns st before
  let st := { st with s.tasks := putTask st.s.tasks ti { before with reruns := joined } }
  let st := if newCommit || !delivered then oweRerun st ti why else st
  tellMerger st ti

/-- Go's `resetOn` (`core/workflow/approval.go:296-315` at c2101c3a): where the event `x` of the task's own pull request
is a reset event (`resetBy`), an approval that reads yes is cleared (`Approval{}`) with why. Where it already reads
no, only a head change without a forward merge of main (`testing`) at the merge acts, and keeps the reason it last
reset or else takes this one; a dismissal without an approval has nothing to reset. Where the task stands at its merge
the steps the event makes stale run again (`rerunAgain`, with the reason `resetWhy` holds); a task anywhere else gets
no reruns (`Faults/ResetJoinsWaiting.lean`). `resetApproval` is gone with c2101c3a, folded in here. -/
def resetOn (st : Stepping) (ti : Nat) (x : OwnEvent) : Stepping :=
  match resetBy x with
  | none => st
  | some (why, testing) =>
    let t := st.s.tasks.getD ti default
    let atMerge := standing t == Merging
    if st.s.pullRequest.approval.yes then
      let st := { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why }
      if atMerge then rerunAgain st ti st.s.pullRequest.resetWhy (stalePlaces st.s t testing) testing else st
    else if !testing || !atMerge then st
    else
      let st := if st.s.pullRequest.resetWhy == "" then { st with s.pullRequest.resetWhy := why } else st
      rerunAgain st ti st.s.pullRequest.resetWhy (stalePlaces st.s t testing) testing

/-- A decision taken back: its review is no decision any more; its told marks stay. -/
def takenBack (d : ReviewDecision) : ReviewDecision :=
  { (default : ReviewDecision) with toldHead := d.toldHead, toldState := d.toldState, told := d.told, stuck := d.stuck }

def withToldOf (d kept : ReviewDecision) : ReviewDecision :=
  let d := { d with stuck := kept.stuck }
  if d.head == kept.toldHead then
    { d with toldHead := kept.toldHead, toldState := kept.toldState, told := kept.told }
  else d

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
    let mut row := { row with decision := withToldOf d row.decision }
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
      st := { st with s.linked := st.s.linked.set i { other with decision := withToldOf d other.decision } }
    i := i + 1
  return st

/-- Go's `reviewOn` (`core/workflow/approval.go:397-500` at c2101c3a): the review event (LEGION's Q5) applied in a
standing or held round (`roundEvent` refuses any other since c2101c3a): who decides, of which run, and what it decides
(INFRA-3570 spec v109, R27, "Who decides", "A review of an earlier run", "A review round"; the round settles after,
`roundAfter`), and the approval it sets or resets (A1, A5(c), A5(d); Q3; spec v117, R13). The branch for a review
outside the round (896d456b's `if !roundStands(t) && !roundHeld(t)` arm: a request for changes that reset the approval
and returned the task from its merge, or reset it before the merge) is gone with c2101c3a. -/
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
  let t := st.s.tasks.getD ti default
  if t.round == 0 then (0, st)
  else (t.round, { st with s.tasks := putTask st.s.tasks ti { t with round := 0 } })

/-- Settle the review after a pull request fact, and end any round obligation it releases. -/
def roundAfter (st : Stepping) (ti : Nat) (by_ : String) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let mut st := st
  if roundStands t && !st.s.lingers then
    let place := rolePlace t Reviewer
    let row := rowAt st.s.rows t.id place Reviewer
    let (word, writer) := handoffOf Reviewing
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id place Reviewer
    let (ended, worked) := endingOf st.s { t with «at» := place } Reviewing row entry
    st := settleRound st ti row (summaryOf by_) st.«at»
      { word, version := row.version, role := row.role, session := row.session, head := row.commit,
        verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return endRound st ti

/-- Handling a pull request observation for its task.
A merge-state answer can close a deferred technical read before checking whether the round stands.
A review, or a change only the round reads (`roundOnly`), changes nothing else where the round
neither stands nor is held from its place.
At implementing, any other change of the task's own pull request is the implementing gate's, as before
(`pullRequestEvent`). Elsewhere the review event or the change applies, then the round settles (`roundAfter`), except
for a passed task whose work is on main: as S1's `pullRequestEvent` does, the event writes the round's own record and
moves nothing, so the pass is kept (LEGION 2026-12-17 22:52Z: no step changes such a task except to close it). -/
def roundEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  let st : Stepping := { s, effects := [], «at» }
  let st := if p.cause == CauseMergeState then answerTechnicalRead st t.id p.pullRequest else st
  if (p.cause == CauseReview || roundOnly p.cause) && !roundStands t && !roundHeld t then
    return (st.s, st.effects)
  if standing t == Implementing && p.cause != CauseReview then
    return pullRequestEvent s «at» p
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  -- An App review from the standing reviewer after its completion answers the notice (R27, "A stuck round"); under
  -- `review_on_github: comment` no review of the review App is (Go `approval.go:628-630` at c2101c3a).
  let answered := p.cause == CauseReview && p.review.byApp && !s.pullRequest.commentReviews &&
    p.review.claim == reviewerClaim s t && p.review.claim != "" && row.completed != 0 &&
    p.review.submitted > row.completed + answerSkew
  let st := if p.cause == CauseReview then reviewOn st ti p.review else changeOn st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

def changedReadHead (s : State) (p : PullRequestEvent) : Bool :=
  p.pullRequest.head != "" && p.pullRequest.head != s.pullRequestBefore.head

def readPullRequest (s : State) (observed : PullRequest) : Option (PullRequest × Bool) :=
  if s.ownsPullRequest observed then some (s.pullRequest, true)
  else
    let (i, linked) := linkedIndex s.linked observed.repo observed.number
    if linked then some (s.linked.getD i default, false)
    else if s.pullRequestReadTarget.number != 0 &&
      s.pullRequestReadTarget == ⟨observed.repo, observed.number⟩ then some (observed, true)
    else none

def reviewedPullOwesRead («at» : Core.Time) (row : Row) (pr : PullRequest) (own : Bool) : Bool :=
  let d := if own then row.decision else pr.decision
  if d.state != DecisionApproved || !approvalStands pr own d.head then false
  else if d.person && (row.commit != "" || row.record != "") && own && row.commit != d.head then false
  else roundWaitsOnMergeState d pr own || (pullRound «at» row d (some pr) own).outcome == .roundApproved

def mergeComesNext (at_ lastStep : Phase) : Bool :=
  at_ == Retro || at_ == Merging || at_ == Accepting && lastStep == Accepting

def conflictDecidedByBaseRules (at_ lastStep : Phase) : Bool :=
  at_ != Testing && at_ != Reviewing && !mergeComesNext at_ lastStep

def settlementRefreshesConflict (s : State) (t : Task) (row : Row) (pr : PullRequest) : Bool :=
  if !conflictRound pr && !(pr.conflictRead != "" && pr.conflictRead == pr.head) then false else
  let current := standing t
  let at_ := if t.state == TaskHeldForChildren then Retro
    else if current == Held && (stepAt t t.«at»).2 then (stepAt t t.«at»).1.phase else current
  if owedMergeForward s pr at_ then false else
  let lastStep := if at_ == Accepting then
    ((t.line.reverse.find? fun step => step.phase != Retro && step.phase != Merging).map (·.phase)).getD ""
    else ""
  conflictDecidedByBaseRules at_ lastStep ||
    current == Reviewing && reviewedConflictingHead row { pr with conflictingHead := pr.head }

def readPullRequestMergeState (s : State) («at» : Core.Time) (p : PullRequestEvent) : Bool := Id.run do
  let some (pr, own) := readPullRequest s p.pullRequest | return false
  if pr.state != PullRequestOpen || s.outOfWorkflow then return false
  let mut pr := pr
  let mut settled := false
  if p.cause == CauseBasePushed then return true
  else if p.cause == CauseOpened then return s.pullRequestBefore.state != PullRequestOpen || changedReadHead s p
  else if p.cause == CauseSynchronized then return changedReadHead s p
  else if p.cause == CauseSynchronizedDraft || p.cause == CauseSynchronizedDraftObserved then
    if changedReadHead s p then return true
  else if p.cause == CauseChecks then
    settled := p.pullRequest.head != ""
    if settled && changedReadHead s p then return true
    if !settled then pr := { pr with head := s.pullRequestBefore.head }
  else if ![CausePush, CauseReview, CauseDraft, CauseDraftObserved, CauseReviewRequests].contains p.cause then
    return false
  let (t, found) := taskOf s.tasks p.task
  if !found then return false
  let inRound := t.state == TaskRunning && roundStands t
  let row := if inRound then rowAt s.rows t.id (rolePlace t Reviewer) Reviewer else default
  if settled && settlementRefreshesConflict s t row pr then return true
  if !own && (!worksLinks t || !mergesInRound pr false) then return false
  return technicalReadOwedFor s t row pr || inRound && reviewedPullOwesRead «at» row pr own

def askReadMergeState (st : Stepping) (pr : PullRequest) : Stepping :=
  (emit st { (default : Effect) with kind := EffectReadMergeState, read := ⟨pr.repo, pr.number⟩ }).2

def readAfterReviewReport (st : Stepping) (task : String) : Stepping :=
  let (t, found) := taskOf st.s.tasks task
  let pr := st.s.pullRequest
  if !found || t.state != TaskRunning || !roundStands t || st.s.outOfWorkflow || pr.state != PullRequestOpen then st else
  let row := rowAt st.s.rows t.id (rolePlace t Reviewer) Reviewer
  if reviewedPullOwesRead st.«at» row pr true then askReadMergeState st pr else st

def finishTechnicalReadReconciliation (st : Stepping) (ref : WorkPoint) : Stepping :=
  if st.effects.any (fun f => f.kind == EffectClose && f.close.kind == ref.kind &&
    f.close.subject == ref.subject && f.close.episode == ref.episode) then st
  else mootTechnicalRead st ref

def reconcileTechnicalReadRow (issue : String) (isObserved : Bool) (pr : PullRequest)
    (st : Stepping) (old : Row) : Stepping :=
  let deferred := old.decision.deferred
  if deferred.episode == 0 then st else
  let ref := technicalReadRef issue old
  let row := rowAt st.s.rows old.task old.place Reviewer
  if row.decision.deferred.episode == ref.episode then
    let wanted := (technicalReadTask st.s row).2
    let moved := isObserved && pr.state != "" && pr.repo == deferred.repo &&
      pr.number == deferred.number && !deferredFor row pr
    if wanted && !moved && deferred.record == row.record && deferred.version == row.version then st
    else finishTechnicalReadReconciliation { st with s.rows := putRow st.s.rows (withoutDeferred row) } ref
  else finishTechnicalReadReconciliation st ref

def reconcileTechnicalReadOrphan (before : State) (st : Stepping) (ref : WorkPoint) : Stepping :=
  if (technicalReadRow before ref).isNone then mootTechnicalRead st ref else st

def reconcileTechnicalReads (st : Stepping) (before : State) (e : Event) : Stepping :=
  let p := e.pullRequest.pullRequest
  let pr := if e.pullRequest.cause == CauseChecks then
    { p with head := before.pullRequestBefore.head, state := before.pullRequestBefore.state } else p
  let st := before.rows.foldl (reconcileTechnicalReadRow before.issue (e.kind == EventPullRequest) pr) st
  before.technicalReads.foldl (reconcileTechnicalReadOrphan before) st

/-- The fields outside the row writes, work-only queue and effect numbering of reconciliation. -/
def technicalReadFrame (s : State) : State :=
  { s with rows := [], technicalReads := [], lastEffect := 0 }

private theorem foldl_keeps_technical_read_frame {α : Type} (take : Stepping → α → Stepping)
    (keeps : ∀ st x, technicalReadFrame (take st x).s = technicalReadFrame st.s) :
    ∀ (xs : List α) (st : Stepping), technicalReadFrame (xs.foldl take st).s = technicalReadFrame st.s
  | [], _ => rfl
  | x :: xs, st => (foldl_keeps_technical_read_frame take keeps xs (take st x)).trans (keeps st x)

private theorem finish_technical_reconciliation_keeps_frame (st : Stepping) (ref : WorkPoint) :
    technicalReadFrame (finishTechnicalReadReconciliation st ref).s = technicalReadFrame st.s := by
  unfold finishTechnicalReadReconciliation
  split <;> rfl

private theorem reconcile_technical_read_row_keeps_frame (issue : String) (observed : Bool)
    (pr : PullRequest) (st : Stepping) (old : Row) :
    technicalReadFrame (reconcileTechnicalReadRow issue observed pr st old).s = technicalReadFrame st.s := by
  unfold reconcileTechnicalReadRow
  dsimp only
  split
  · rfl
  · split
    · split
      · rfl
      · exact finish_technical_reconciliation_keeps_frame _ _
    · exact finish_technical_reconciliation_keeps_frame _ _

/-- Reconciling deferred reads changes only their rows, queue and effect sequence. -/
theorem reconcile_technical_reads_frame (st : Stepping) (before : State) (e : Event) :
    technicalReadFrame (reconcileTechnicalReads st before e).s = technicalReadFrame st.s := by
  unfold reconcileTechnicalReads
  dsimp only
  rw [foldl_keeps_technical_read_frame (reconcileTechnicalReadOrphan before)
    (fun st ref => by
      unfold reconcileTechnicalReadOrphan
      split <;> rfl)]
  exact foldl_keeps_technical_read_frame _ (reconcile_technical_read_row_keeps_frame _ _ _) _ _

theorem reconcile_technical_reads_keeps_pullRequest (st : Stepping) (before : State) (e : Event) :
    (reconcileTechnicalReads st before e).s.pullRequest = st.s.pullRequest := by
  have h := congrArg State.pullRequest (reconcile_technical_reads_frame st before e)
  exact h

/-- An effect withdraws exactly the kind, subject and episode of a selected technical wait. -/
def TechnicalReadMootOf (f : Effect) (ref : WorkPoint) : Prop :=
  f.kind = EffectMoot ∧ f.moot.kind = ref.kind ∧ f.moot.subject = ref.subject ∧
    f.moot.episode = ref.episode ∧ f.moot.by_ = Core.NoLongerWanted

private theorem technical_read_moot_suffix (st : Stepping) (ref : WorkPoint) :
    ∃ suffix, (mootTechnicalRead st ref).effects = st.effects ++ suffix ∧
      ∀ f ∈ suffix, TechnicalReadMootOf f ref := by
  refine ⟨[_], rfl, ?_⟩
  intro f hf
  rw [List.mem_singleton.mp hf]
  exact ⟨rfl, rfl, rfl, rfl, rfl⟩

private theorem finish_technical_read_suffix (st : Stepping) (ref : WorkPoint) :
    ∃ suffix, (finishTechnicalReadReconciliation st ref).effects = st.effects ++ suffix ∧
      ∀ f ∈ suffix, TechnicalReadMootOf f ref := by
  unfold finishTechnicalReadReconciliation
  split
  · exact ⟨[], by simp, by simp⟩
  · exact technical_read_moot_suffix st ref

private theorem reconcile_technical_read_row_suffix (st : Stepping) (issue : String)
    (isObserved : Bool) (pr : PullRequest) (old : Row) :
    ∃ suffix, (reconcileTechnicalReadRow issue isObserved pr st old).effects = st.effects ++ suffix ∧
      ∀ f ∈ suffix, TechnicalReadMootOf f (technicalReadRef issue old) := by
  unfold reconcileTechnicalReadRow
  dsimp only
  split
  · exact ⟨[], by simp, by simp⟩
  · split
    · split
      · exact ⟨[], by simp, by simp⟩
      · exact finish_technical_read_suffix _ _
    · exact finish_technical_read_suffix _ _

private theorem foldl_effect_suffix {α : Type} (take : Stepping → α → Stepping) (keeps : Effect → Prop) :
    ∀ (xs : List α) (st : Stepping),
      (∀ x ∈ xs, ∀ s, ∃ suffix, (take s x).effects = s.effects ++ suffix ∧ ∀ f ∈ suffix, keeps f) →
      ∃ suffix, (xs.foldl take st).effects = st.effects ++ suffix ∧ ∀ f ∈ suffix, keeps f
  | [], _, _ => ⟨[], by simp, by simp⟩
  | x :: xs, st, h => by
    obtain ⟨first, hf, hfirst⟩ := h x List.mem_cons_self st
    obtain ⟨rest, hr, hrest⟩ := foldl_effect_suffix take keeps xs (take st x)
      (fun y hy => h y (List.mem_cons_of_mem x hy))
    refine ⟨first ++ rest, ?_, ?_⟩
    · rw [List.foldl_cons, hr, hf, List.append_assoc]
    · intro f hm
      exact (List.mem_append.mp hm).elim (hfirst f) (hrest f)

/-- Reconciliation appends only withdrawals of a deferred row's episode or a supplied table
episode. The latter come from the loader; the statement also covers arbitrary values of the pure
state, without assuming the loader filtered those values by kind. -/
theorem reconcile_technical_reads_suffix (st : Stepping) (before : State) (e : Event) :
    ∃ suffix, (reconcileTechnicalReads st before e).effects = st.effects ++ suffix ∧
      ∀ f ∈ suffix, (∃ old ∈ before.rows, TechnicalReadMootOf f (technicalReadRef before.issue old)) ∨
        ∃ ref ∈ before.technicalReads, TechnicalReadMootOf f ref := by
  unfold reconcileTechnicalReads
  dsimp only
  let keeps := fun f => (∃ old ∈ before.rows, TechnicalReadMootOf f (technicalReadRef before.issue old)) ∨
    ∃ ref ∈ before.technicalReads, TechnicalReadMootOf f ref
  have rows : ∀ pr, ∃ suffix,
      (before.rows.foldl (reconcileTechnicalReadRow before.issue (e.kind == EventPullRequest) pr) st).effects =
        st.effects ++ suffix ∧ ∀ f ∈ suffix, keeps f := by
    intro pr
    apply foldl_effect_suffix
    intro old hm s
    obtain ⟨suffix, eq, h⟩ := reconcile_technical_read_row_suffix s before.issue (e.kind == EventPullRequest) pr old
    exact ⟨suffix, eq, fun f hf => .inl ⟨old, hm, h f hf⟩⟩
  obtain ⟨first, hf, hfirst⟩ := rows _
  have table : ∀ s, ∃ suffix, (before.technicalReads.foldl (reconcileTechnicalReadOrphan before) s).effects =
      s.effects ++ suffix ∧ ∀ f ∈ suffix, keeps f := by
    intro s
    apply foldl_effect_suffix
    intro ref hm acc
    unfold reconcileTechnicalReadOrphan
    split
    · obtain ⟨suffix, eq, h⟩ := technical_read_moot_suffix acc ref
      exact ⟨suffix, eq, fun f hf => .inr ⟨ref, hm, h f hf⟩⟩
    · exact ⟨[], by simp, by simp⟩
  obtain ⟨rest, hr, hrest⟩ := table _
  refine ⟨first ++ rest, ?_, fun f hm => (List.mem_append.mp hm).elim (hfirst f) (hrest f)⟩
  rw [hr, hf, List.append_assoc]


/-- The composed loader copies only table entries of the work-only kind into `TechnicalReads`.
Otherwise reconciliation can mistake an ordinary step entry for an orphan and moot it.
`TestTheComposedLoaderReadsOnlyTheIssuesTechnicalReadEntries` passes with the filter
(`daemon-go-twz2m`) and fails on the ordinary entries when only the kind guard is removed
(`daemon-go-7v6w4`), with the issue-subject check left in place. -/
def LoadedTechnicalReads (before : State) : Prop :=
  ∀ ref ∈ before.technicalReads, ref.kind = ObligationTechnicalRead

theorem reconcile_loaded_technical_reads_work_only (st : Stepping) (before : State) (e : Event)
    (loaded : LoadedTechnicalReads before) :
    ∃ suffix, (reconcileTechnicalReads st before e).effects = st.effects ++ suffix ∧
      ∀ f ∈ suffix, f.kind = EffectMoot ∧ f.moot.kind = ObligationTechnicalRead ∧
        f.moot.by_ = Core.NoLongerWanted := by
  obtain ⟨suffix, eq, events⟩ := reconcile_technical_reads_suffix st before e
  refine ⟨suffix, eq, fun f hf => ?_⟩
  rcases events f hf with ⟨old, _, h⟩ | ⟨ref, href, h⟩
  · exact ⟨h.1, h.2.1, h.2.2.2.2⟩
  · exact ⟨h.1, h.2.1.trans (loaded ref href), h.2.2.2.2⟩

def pullRequestStep (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  let (s, effects) :=
    if p.cause == CauseChecks || p.cause == CauseReviewRequests || p.cause == CauseDraftObserved then (s, [])
    else if p.cause == "" || p.cause == CauseSynchronizedDraftObserved ||
        p.cause == CauseSynchronized && !changedReadHead s p then pullRequestEvent s «at» p
    else roundEvent s «at» p
  if !readPullRequestMergeState s «at» p then (s, effects)
  else
    let st := askReadMergeState { s, effects, «at» } p.pullRequest
    (st.s, st.effects)

def reportTechnical (st : Stepping) (deferred : Bool) (row : Row) (pr : PullRequest)
    (role task : String) : Stepping :=
  if deferred then
    let kept := rowAt st.s.rows row.task row.place row.role
    let st :=
      if (technicalReadTask st.s kept).2 && deferredFor kept pr then
        let (opened, waiting) := openTechnicalRead st kept
        { opened with s.rows := putRow opened.s.rows waiting }
      else if kept.decision.deferred != default then
        { st with s.rows := putRow st.s.rows (withoutDeferred kept) }
      else st
    askReadMergeState st pr
  else if role == Reviewer then readAfterReviewReport st task
  else st

def closeAnswered (st : Stepping) (issue task : String) (answered : Int64) : Stepping :=
  if answered == 0 then st else
    let close : Core.Close :=
      { kind := ObligationRound, subject := roundSubject issue task, episode := answered, outcome := Core.Answered }
    (emit st { (default : Effect) with kind := EffectClose, close }).2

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
def runsStep (s : State) (t : Task) (step : LineStep) : Bool :=
  let entry := (entryRun s.runs t.id t.«at» step.role).1.entry
  t.wait != WaitAgent && supersedingEntry s.owed t.id t.«at» step.role entry == entry

/-- Go's `runsAt` (doc.go): some running task stands at `p` with `role` on its place and runs that step (`runsStep`). -/
def runsAt (s : State) (p : Phase) (role : String) : Bool := Id.run do
  for t in s.tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && t.state == TaskRunning && step.phase == p && step.role == role && runsStep s t step then
      return true
  return false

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
  let current := reported == stands && (stands != StepPhase || runsAt s StepPhase r.role) || rerun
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
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == entry.task && o.place == entry.place && o.role == r.role &&
    o.entry == entry.entry) Core.Advanced
  let deferred := current && r.role == Reviewer && technicalReadOwed s t row
  if deferred then
    row := { row with decision.deferred := deferredStuck s.pullRequest row }
  else if row.decision.deferred.episode != 0 then
    row := withoutDeferred row
  st := { st with s.rows := putRow st.s.rows row }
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
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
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
  let priorRound := if phase == Reviewing then clearRound st ti else (0, st)
  -- A step that runs again in place at the merge records its pass and moves nothing, at every phase (LEGION
  -- 2026-12-17 23:31Z, point 2: "a pass records and moves nothing, a fail returns the task as R24 says"): its pass is
  -- `rerunPassed`, never `moveOn`, so the task does not leave its merge while a rerun is owed (16:27Z).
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
    st := settleRound priorRound.2 ti row byCompletion «at» carried ended worked
    st := endRound st ti
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  return finishStep st deferred row pr r.role t.id priorRound.1
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := reconcileTechnicalReads (settleAttestations st) s default
    (st.s, st.effects)
  finishStep (st : Stepping) (deferred : Bool) (row : Row) (pr : PullRequest)
      (role task : String) (answered : Int64) : State × List Effect :=
    let st := reportTechnical { settleAttestations st with «at» } deferred row pr role task
    let st := closeAnswered (reconcileTechnicalReads st s default) s.issue task answered
    (st.s, st.effects)

/-- A tail with no technical action, reconciliation change or prior episode has the old result. -/
theorem report_finish_without_suffix (s : State) (t : Core.Time) (st : Stepping) (deferred : Bool) (row : Row)
    (role task : String)
    (noRead : reportTechnical { settleAttestations st with «at» := t } deferred row s.pullRequest role task =
      settleAttestations st)
    (noReconcile : reconcileTechnicalReads (settleAttestations st) s default = settleAttestations st) :
    report.finishStep s t st deferred row s.pullRequest role task 0 =
      ((settleAttestations st).s, (settleAttestations st).effects) := by
  simp [report.finishStep, closeAnswered, noRead, noReconcile]

theorem report_early_without_suffix (s : State) (st : Stepping)
    (noReconcile : reconcileTechnicalReads (settleAttestations st) s default = settleAttestations st) :
    report.settleStep s st = ((settleAttestations st).s, (settleAttestations st).effects) := by
  simp [report.settleStep, noReconcile]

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

/-- Go's `runOver` (`settle.go`): `starting` is the place a start runs again, where a settle before a
start names one. -/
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
      verdict := row.verdict, summary := row.summary, body := row.report }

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

/-- Go's `returnsLacking`: the settle's last pass returns task `t` of `s`: the plan attests, the tree does not linger,
`t`'s own pull request did not merge to main (it would stand as on main, `standsOnMain`, or as merged at the merge's
gate, `mergeAttested`; a merge into another issue's branch is no merge of its work, spec v105), `t` passed, or merges
and waits for attestation at the merge's gate, which has not merged it, and `t` is in one of the pass's cases: its own
head's read stands and lacks an input (`readLacksInput`, LEGION's decisions of 2026-12-16 22:36Z and 22:53Z); or it
implements and cannot be read, no run of it at its place standing in the current generation (`unreadable`, LEGION's
decisions of 2026-12-17 06:33Z for a passed task and 08:05Z at the merge's gate). INFRA-3570. -/
def returnsLacking (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    (readLacksInput s t || implements t && unreadable s t)

/-- Go's `rejoinsUnread`: the settle's last pass rejoins task `t` of `s` (`rejoinAttester`: a new join, its own step
runs again): the plan attests, the tree does not linger, `t`'s own pull request did not merge to main (it stands as on
main and holds no task, or as merged at the merge's gate), `t` passed, or merges and waits for attestation at the
merge's gate, implements nothing, and cannot be read (`unreadable`; LEGION's decisions of 2026-12-17 08:05Z for a
passed task and of 2026-12-18 08:34Z, #10082, for the task that merges at its gate: with no run in the generation no
read of its head is ever asked, so its gate stays shut, and the rejoin runs its step again, whose run lets the read be
asked; main's `returnLacking`, `workflow/attestation.go:774` and `:800-804` at cybermonklabs/legion#9982's 22fa0ba1,
which joins again such a task at its gate too). INFRA-3570. -/
def rejoinsUnread (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    !implements t && unreadable s t

/-- Go's `lackingWhy`: what the return of `t` of `s` carries to its implementer, as the task `u` the stepping holds of
its id, and as main's `returnLacking` words its start (`workflow/attestation.go:787-808` at cybermonklabs/legion#9982's
22fa0ba1). Where its head's read lacks inputs (`readLacksInput`), its joined head and each input that head does not
contain (`lackingInputs`), which the start names for its implementer to merge; else no read can serve it
(`unreadable`): its passed head, marked as having no run in this generation (`unread`). -/
def lackingWhy (s : State) (t u : Task) : FailedInput :=
  if readLacksInput s t then
    { (default : FailedInput) with task := t.id, place := t.«at», input := t.id, head := u.joinedHead,
                                   lacking := lackingInputs s t }
  else
    { (default : FailedInput) with task := t.id, place := t.«at», input := t.id, head := u.passedHead, unread := true }

/-- Go's `returnLacking`, the settle's last pass: each task of the state the pass begins with (`s0`) that the pass
returns (`returnsLacking`) goes back to its last implementation step by the return of a failed input (`returnInput`):
it runs again, its count of returns raised, and its start, the ordinary start of that step, is owed or held carrying
its own head as the one that failed, so its implementer brings the input in, or makes the head the current generation
can read; a task that merges reaches the merge's gate again only through a read of its new head. Each task it rejoins
(`rejoinsUnread`) goes back to its first attesting place through `rejoinAttester`: a new join is asked, and its own
step runs again. A task whose own pull request merged to main stays: it stands as on main and holds no task, or
stands as merged at the merge's gate. -/
def returnLacking (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if rejoinsUnread s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

/-- Go's `rerunStarted` (`settle.go` at ee7c1f79): something starts or runs `t`'s stale step at `place` in `s`'s
generation: a start the core owes there, a start held there for its agent in the generation, an open run there of the
generation, or a run raised there. -/
def rerunStarted (s : State) (t : Task) (place : Int64) : Bool :=
  s.owed.any (fun o => o.task == t.id && o.place == place) ||
    s.agentWaiters.any (fun w => w.generation == s.generation && w.task == t.id && w.place == place) ||
    s.openRuns.any (fun r => r.generation == s.generation && r.task == t.id && r.place == place) ||
    s.runs.any (fun r => r.task == t.id && r.place == place)

/-- One task of Go's `oweCarriedReruns`: the task at `ti`, standing at its merge with reruns, whose first stale step
nothing starts in the state's generation (`rerunStarted`), has that step started again in place (`oweRerun`, as the
merge's entry owes it), with the approval's last reset as its reason. -/
def oweCarriedRerun (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  match t.reruns.head? with
  | none => st
  | some place =>
    if standing t != Merging || rerunStarted st.s t place then st
    else oweRerun st ti st.s.pullRequest.resetWhy

/-- Go's `oweCarriedReruns` (`settle.go` at ee7c1f79; CHECK's S3OnMain finding of 2026-12-20 18:16Z): a re-admission
carries a task's reruns into a new generation, while the end of the old generation's runs and of its held and owed
starts (`endOverRuns`, the agent wait's withdrawal) leaves none of the rerun's own starts standing, so without this the
task stays idle at its merge with its merger told to hold. Each task in turn (`oweCarriedRerun`); a start keeps every
task as it stood, so each reads its task as the pass began. -/
def oweCarriedReruns (st : Stepping) : Stepping :=
  (List.range st.s.tasks.length).foldl oweCarriedRerun st

/-- Go's `settle` (`settle.go`): the attestation settle, the end of the runs that are over, the release of the retro
held for children, the join of the tasks whose join wait a re-admission carried, the start of each stale step a
re-admission carried that nothing starts (`oweCarriedReruns`, ee7c1f79), and the return of each task whose own head's
read lacks an input. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (oweCarriedReruns (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none))))
  (st.s, st.effects)

/-- Go's `settleStart` (`settle.go`): the run end alone, before a start runs `starting` again. -/
def settleStart (s : State) (at_ : Core.Time) (starting : StartPlace) : State × List Effect :=
  let st := endOverRuns { s, effects := [], «at» := at_ } (some starting)
  (st.s, st.effects)

private def tellExpiredTechnicalRound (st : Stepping) (t : Task) (row : Row) (r : Round) : Stepping :=
  if r.outcome != .roundStuck then st else
  let marked := if r.cause == .stuckMergeState then markStuckMergeState st row r
                else markStuckRound st row r false
  if !marked.2 then marked.1 else
  let notice : Notice := { (default : Notice) with
    to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := row.place, role := Reviewer,
    phase := Reviewing, summary := "the wait for a merge-state answer expired",
    why := r.reason, topic := stuckReviewerTopic st.s t row.place }
  (emit marked.1 { (default : Effect) with kind := EffectNotice, notice }).2

private def tellExpiredTechnicalRead (st : Stepping) (t : Task) (row : Row) : Stepping :=
  tellExpiredTechnicalRound st t row (reviewRound st.s t row st.«at»)

def technicalReadPoint (s : State) («at» : Core.Time) (ref : WorkPoint) : State × List Effect :=
  let start : Stepping := { s, effects := [], «at» }
  match technicalReadRow s ref with
  | none =>
    if s.technicalReads.contains ref then
      let next := mootTechnicalRead start ref
      (next.s, next.effects)
    else (s, [])
  | some pending =>
    let (t, wanted) := technicalReadTask s pending
    let pr := s.technicalReadPull
    let matching := wanted && deferredFor pending pr
    let tells := matching && !owedMergeForward s pr Reviewing
    if (matching && (t.state == TaskHeld || t.«at» != pending.place)) || (tells && s.lingers) then
      (s, [])
    else
      let row := withoutDeferred pending
      let st := mootTechnicalRead { start with s.rows := putRow s.rows row } ref
      let st := if tells then tellExpiredTechnicalRead st t row else st
      (st.s, st.effects)

private theorem tellExpiredTechnicalRound_keeps_pullRequest (st : Stepping) (t : Task) (row : Row) (r : Round) :
    (tellExpiredTechnicalRound st t row r).s.pullRequest = st.s.pullRequest := by
  have keptMerge := congrArg (fun x : Stepping => x.s.pullRequest) (markStuckMergeState_frame st row r)
  have keptRound := congrArg (fun x : Stepping => x.s.pullRequest) (markStuckRound_frame st row r false)
  unfold tellExpiredTechnicalRound
  dsimp only
  split
  · rfl
  · split
    · split <;> exact keptMerge
    · split <;> exact keptRound

private theorem tellExpiredTechnicalRead_keeps_pullRequest (st : Stepping) (t : Task) (row : Row) :
    (tellExpiredTechnicalRead st t row).s.pullRequest = st.s.pullRequest :=
  tellExpiredTechnicalRound_keeps_pullRequest st t row _

/-- Expiring the technical read preserves the implementing pull request, including its approval. -/
theorem technical_read_point_keeps_pullRequest (s : State) («at» : Core.Time) (ref : WorkPoint) :
    (technicalReadPoint s «at» ref).1.pullRequest = s.pullRequest := by
  unfold technicalReadPoint
  dsimp only
  split
  · split <;> rfl
  · try dsimp only
    split
    · rfl
    · try dsimp only
      split
      · exact tellExpiredTechnicalRead_keeps_pullRequest _ _ _
      · rfl

def stepEvent (s : State) (e : Event) : State × List Effect :=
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

namespace PullRequestRules

/-- S3b's technical suffix of a fact `e` from the state `before`, after the fact's output (Go `Step`): where that output
ends in a refusal, nothing follows; else `reconcileTechnicalReads`: each reviewer's row `before` holds with a deferred
episode that the fact left unwanted (`technicalReadTask`), moved off its pull request and head (`deferredFor`), or whose
handoff record or version changed, loses its deferral (`withoutDeferred`), and its `technical_read` episode is mooted
`NoLongerWanted` unless the fact closed it; each technical read `before` names that no row holds is mooted. -/
def technicalAfter (before : State) (e : Event) : State × List Effect → State × List Effect
  | (next, effects) =>
    if effects.getLast?.any (fun f => f.kind == EffectRefuse) then (next, effects)
    else
      let st := reconcileTechnicalReads { s := next, effects, «at» := e.«at» } before e
      (st.s, st.effects)

/-- The technical suffix does not change the dispatcher step's task or agent queue. -/
theorem technicalAfter_state_frame (s : State) (e : Event) (out : State × List Effect) :
    technicalReadFrame (technicalAfter s e out).1 = technicalReadFrame out.1 := by
  rcases out with ⟨next, effects⟩
  by_cases refuses : effects.getLast?.any (fun f => f.kind == EffectRefuse) = true
  · simp only [technicalAfter, refuses, ↓reduceIte]
  · simp only [technicalAfter, refuses, ↓reduceIte]
    exact reconcile_technical_reads_frame _ _ _

/-- The ordinary dispatch effects are an unchanged prefix of the whole answer. -/
theorem technicalAfter_effects_prefix (s : State) (e : Event) (out : State × List Effect) :
    ∃ suffix, (technicalAfter s e out).2 = out.2 ++ suffix := by
  rcases out with ⟨next, effects⟩
  by_cases refuses : effects.getLast?.any (fun f => f.kind == EffectRefuse) = true
  · simp [technicalAfter, refuses]
  · simp only [technicalAfter, refuses, ↓reduceIte]
    obtain ⟨suffix, eq, _⟩ := reconcile_technical_reads_suffix { s := next, effects, «at» := e.«at» } s e
    exact ⟨suffix, eq⟩

end PullRequestRules

/-- Go's `Step`. Only the named work point can expire its episode. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventWorkPoint && e.point.kind == ObligationTechnicalRead then
    technicalReadPoint s e.«at» e.point
  else
    let out := stepEvent s e
    let reconcile := [EventPullRequest, EventSettle, EventSettleStart, EventAwaitAgent].contains e.kind ||
      e.kind == EventAgentAvailable && e.agentGeneration == s.generation ||
      e.kind == EventWorkPoint && e.point.kind == "start"
    if reconcile then PullRequestRules.technicalAfter s e out else out

/-- The report owns reconciliation because its prior ordinary round must close last. -/
theorem step_report_eq_report (s : State) (e : Event) (he : e.kind = EventReport) :
    step s e = report s e.«at» e.report := by
  simp [step, stepEvent, he, EventReport, EventWorkPoint, EventPullRequest, EventSettle,
    EventSettleStart, EventAwaitAgent, EventAgentAvailable]

theorem step_technical_point_eq (s : State) (e : Event)
    (kind : e.kind = EventWorkPoint) (point : e.point.kind = ObligationTechnicalRead) :
    step s e = technicalReadPoint s e.«at» e.point := by
  simp [step, kind, point]

end Workflow
