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

def invalidAgentWait (s : State) (w : AgentWaiter) : Core.Withdrawal := Id.run do
  if w.generation != s.generation then return Core.RunEnd
  let (ti, ok) := taskIndex s.tasks w.task
  if !ok then return Core.TaskWithdrawn
  let t := s.tasks.getD ti default
  if t.wait != WaitAgent || t.«at» != w.place then return Core.EntrySuperseded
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

def mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) : Stepping := Id.run do
  let mut st := st
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    if w.task != task then i := i + 1
    else if w.episode == 0 then st := removeAgentWait st i
    else st := mootAgentWait st i (if w.generation != st.s.generation then Core.RunEnd else by_)
  return st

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

/-- Go's `MergesWithNoPull`: `t` stands at its merge with nothing of its own to merge. `t` runs there with no wait (a
task its merge's gate holds has no merger yet) and holds no pull request of its own (`pullState` empty: the record holds
no row of it, whatever `pullRequest`, which can be another task's; an own pull request closed unmerged is still a row,
whose branch can hold work main lacks). -/
def mergesWithNoPull (t : Task) : Bool :=
  t.state == TaskRunning && t.wait == "" && standing t == Merging && t.pullState == ""

/-- Go's `mergeFinishes`: `t`, at its merge, has nothing left to merge, so its merge finishes: `t` stands at its merge
with nothing of its own to merge (`mergesWithNoPull`), no link of the issue's set holds its close (`closeHeld` false),
and no pull request the issue links ended without merging as the issue's (`linkedClosed` false). -/
def mergeFinishes (s : State) (t : Task) : Bool :=
  mergesWithNoPull t && !s.closeHeld && !s.linkedClosed

/-- Go's `finishMerge`: the merge of the task at `ti`, which has nothing left to merge (`settleMergeFinish`), finishes
at its merger's report, at the merge of `merge`, a pull request the issue links, or at a settle. Each start still owed
to the task at its place is mooted, no longer wanted; the merger's completion is owed where a run of the merger given
the task stands there and its row holds no completion; the task stands in verifying at its merge and runs no step, so
its agent leaves the running agents, as a task done past its last place leaves them (`moveOn`; Go's
`TestTheFinishOfAMergeFreesItsMergersAgent`, red at daemon-go-20261220T195541Z-9fe051eb8ceb-f18facdcb0066e3d, green at
daemon-go-20261220T195916Z-9fe051eb8ceb-3ff981080ced341d, Go at 9fcc6a3c); and the runner takes the merge
(`finish_merge`), whose move tells the close-waits notice, so the core tells none. -/
def finishMerge (st : Stepping) (ti : Nat) (merge : PullRequestKey) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let step := (stepAt t t.«at»).1
  let mut st := mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
  let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
  st := { st with s.mergerOwed := ran && entry.given && (rowAt st.s.rows t.id t.«at» step.role).completed == 0 }
  st := forgetRunningAgent st t.id
  st := { st with s.tasks := putTask st.s.tasks ti { t with state := TaskVerifying } }
  return (emit st { (default : Effect) with
    kind := EffectFinishMerge
    step := { (default : StepRecord) with task := t.id, place := t.«at», role := step.role }
    merge }).2

/-- Go's `mergeTrigger`: what finishes the merge of `t`, at its merge, and whether anything does: `linked`, the pull
request the issue links whose merge to main the step applies (a pull request event's, `default` for none), which names
the finish; else the merger's report taken, its row at `t`'s merge completed (an entry of the merge clears that row's
completion, so a completion there is the current entry's: a report taken stands, and no later event takes it again or
refuses it); else a pull request the issue links merged to main as the issue's (`linkedMerged`). Neither of the last
two names a pull request: the runner's finish takes the newest merge of the run, else of the issue's set. -/
def mergeTrigger (s : State) (t : Task) (linked : PullRequestKey) : PullRequestKey × Bool :=
  if linked != default then (linked, true)
  else if (stepAt t t.«at»).1.role == Merger && (rowAt s.rows t.id t.«at» Merger).completed != 0 then (default, true)
  else (default, s.linkedMerged)

/-- The told record of the branch-ahead tell of `t` at its head (Go's `ToldBranchAhead` key, `tellBranchAhead`): the
issue, its generation, `t` and the head the read found ahead. -/
def aheadTold (s : State) (t : Task) : Told :=
  { kind := ToldBranchAhead, key := s!"{s.issue}:{s.generation}:{t.id}:{t.branchAhead.head}" }

/-- Go's `branchAheadWords`: what `tellBranchAhead` tells of `t`, whose branch holds commits its base lacks. -/
def branchAheadWords (t : Task) : String :=
  s!"The branch {t.branchAhead.branch} holds commits {t.branchAhead.base} lacks, and task {t.id} has no pull request " ++
    s!"of its own. Open the pull request of that branch onto {t.branchAhead.base} and merge it; the merge of {t.id} " ++
    "finishes when that pull request merges."

/-- The claim `tellBranchAhead` tells as `t`'s merger (`core/workflow/step.go:615-619`): that of the run of the role of
`t`'s step at its place with the highest entry (`entryRun`), else the claim the step's start runs under. -/
def aheadMerger (s : State) (t : Task) : String :=
  if (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).2 then
    (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1.claim
  else (stepAt t t.«at»).1.claim

/-- Go's `tellBranchAhead` (`core/workflow/step.go:608-624`): `t`'s merger and the issue's owner are told, once for each
head (the told record `aheadTold`), that `t`'s branch holds commits its base lacks while `t` has no pull request of its
own (`branchAhead`): a role message to the claim of `t`'s merger (`aheadMerger`), where the issue's key is an issue
key, then a pull-request-missing notice to the owner with the same words. A second read at the same head, and every
settle after it, tells nothing; a read at a new head, after a push to the branch, tells again. -/
def tellBranchAhead (st : Stepping) (t : Task) : Stepping :=
  if st.s.told.contains (aheadTold st.s t) then st
  else
    let st1 : Stepping := { st with s.told := putTold st.s.told (aheadTold st.s t) }
    let st2 : Stepping :=
      if (aheadMerger st.s t != "" && isIssueKey st.s.issue) = true then
        (emit st1 { (default : Effect) with
          kind := EffectRoleMessage
          message := { «to» := aheadMerger st.s t, role := (stepAt t t.«at»).1.role, body := branchAheadWords t } }).2
      else st1
    (emit st2 { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := st2.s.owner, kind := NoticePullRequestMissing, task := t.id, place := t.«at»,
        why := branchAheadWords t } }).2

/-- Go's `settleMergeFinish` (`core/workflow/step.go:579-599`): the merge of the task at `ti` finishes where it has
nothing left to merge (`mergeFinishes`), its merge has what finishes it (`mergeTrigger`, `linked` the pull request the
issue links whose merge the step applies, `default` for none) and a read of its branch found nothing its base lacks at
the head the daemon last heard (`branchClear`): `movedAt` is the step's time, and the merge finishes (`finishMerge`),
named by what finished it. Where all but that read hold, it finishes nothing: a commit on the branch its base lacks is
work no merge took. Where a read found the branch ahead of its base at that head (`branchAhead`), the task waits for a
pull request of its own, which its merger opens, since the daemon opens none (R12): the merger and the owner are told
so once for that head (`tellBranchAhead`), and no read is asked again. Otherwise it asks the read (`read_branch`,
naming the task's merge as `finish_merge` would), whose answer clears the branch or finds it ahead. The merger's report
at the merge, the merge of a linked pull request and every settle run it, so a finish a hold or a missing read kept
back is judged again once that hold or read changes, with no new report. -/
def settleMergeFinish (st : Stepping) (ti : Nat) (linked : PullRequestKey) : Stepping :=
  let t := st.s.tasks.getD ti default
  if !mergeFinishes st.s t then st
  else
    let (merge, triggered) := mergeTrigger st.s t linked
    if !triggered then st
    else if !t.branchClear then
      if t.branchAhead.head != "" then tellBranchAhead st t
      else
        (emit st { (default : Effect) with
          kind := EffectReadBranch
          step := { (default : StepRecord) with task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role } }).2
    else finishMerge { st with s.movedAt := st.«at» } ti merge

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
  if step.phase == Merging && takesMergeAtMove st.s t then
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

def enter (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) :
    Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let (holds, st) := holdsStart st t movedBack carried ended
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
  return enterReady st t step claim movedBack carried reason ended false default

/-- Go's `moveOn`: the run of the step it left ends as `worked` says, passed unless the caller named
another result. A task that moves on, or finishes past its last place, leaves its place: each start still owed to it
there is mooted, no longer wanted, before the move writes it (LEGION's decision of 2026-12-19 04:37:14Z, #10082
design row 3: no obligation outlives its task's standing). -/
def moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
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

/-- Go's `returnInput`: the input `id` goes back to `place`, its last implementing place, running, its
Pass raised, and that place entered moved back, its owed start carrying `why`. An input that leaves its place for
it leaves no start owed there: each is mooted, no longer wanted (`leftFrom`, LEGION 2026-12-19 04:37:14Z). -/
def returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  let (ii, _) := taskIndex st.s.tasks id
  let mut input := st.s.tasks.getD ii default
  st := leftFrom st input place
  input := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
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

/-- The hold of Go's `returnInput` (`attest.go`), over the inputs `returnInputs` would return: while a task verifies
nothing returns an input (LEGION's rule and ruling (a)), so each input of the list that `returnInputs` would send back
(`revocable`, with an implementing place) stays where it stands, a passed one waiting for the verifying
(`waitVerifying`), a done or verifying one as it was. Every other input is skipped, as `returnInputs` skips it. -/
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
told to nobody (main's `returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). -/
def returnAttested (st : Stepping) (ti : Nat) (carried : Handoff) : Bool × Stepping := Id.run do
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
  st := if verifies then holdInputs st failed else returnInputs st failed { (default : FailedInput) with
    task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } carried
  return (true, st)

/-- Go's `returnPlace`: the place a fail of `t`'s step returns the work to: `returnTo` where the report
names a step; else the first step before it of the type implementation (`returnTarget`); else the step
itself, which runs again. -/
def returnPlace (t : Task) (returnTo : Int64) : Int64 :=
  if returnTo > 0 then returnTo
  else
    let target := returnTarget t
    if target != 0 then target else t.«at»

/-- Go's `returnWork`. A return to another place than the task's leaves its place: each start still owed to it there
is mooted, no longer wanted, before the return writes it (`leftFrom`, LEGION 2026-12-19 04:37:14Z); a return to its
own place, the step run again, leaves nothing, and its entry withdraws the start owed there as any entry does. -/
def returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttested st ti carried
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
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  t := { t with «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- `settleRound`'s round stuck other than on the merge state (doc.go:746-755): a review deferred or owed a merge
forward waits; a round stuck as before tells nothing; else the owner hears the review is stuck. -/
def stuckRound (st : Stepping) (t : Task) (row : Row) (before r : Round) : Stepping := Id.run do
  let mut st := st
  let mut stuck := st.s.pullRequest
  let mut has := st.s.pullRequest.state != ""
  if r.other > 0 then
    stuck := st.s.linked.getD (r.other - 1) default
    has := true
  if r.cause == .stuckUndecided && has then
    if row.decision.deferred != default then
      if deferredFor row stuck then
        return st
      st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
    if reviewedConflictingHead row stuck && owedMergeForward st.s stuck Reviewing then
      return st
  if r.stuckAs before then
    return st
  let mut topic := ""
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    topic := roleTopicPrefix ++ reviewer
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := byCompletion,
      why := r.reason, topic } }).2
  return st

/-- The review round's answer to a reviewer's completion. Each exit that moves no task opens the round (`openRound`,
LEGION 2026-12-17 23:07Z): a rejection that returns nothing, an approval whose attestation does not hold, a stuck round
and an open one. -/
def settleRound (st : Stepping) (ti : Nat) (row : Row) (before : Round) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return openRound (tellRejection st t row r.other) ti worked
    return returnWork st ti 0 carried r.body ended worked
  else if r.outcome == .roundApproved then
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return openRound st ti worked
    return moveOn st ti carried ended worked
  else if r.outcome == .roundStuck then
    if r.cause == .stuckMergeState then
      return openRound (tellStuckMergeState st t row r) ti worked
    return openRound (stuckRound st t row before r) ti worked
  return openRound st ti worked

/-- Go's `releaseVerifying` (`attest.go`), the first pass of a `Settle`: where no task verifies, each task that waits for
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
for its attestation again; else as it was. -/
def releasedTask (t : Task) : Task :=
  if (t.wait != WaitVerifying) = true then t
  else { t with wait := if (t.state == TaskPassed) = true then "" else WaitAttestation }

/-- Go's `rejoinAttester` (`attest.go`): the task at `ti`, which attests and implements nothing, goes back to its first
attesting step to read its inputs' corrected work: a pass is counted, the task's owed tasks are withdrawn, and the
step's start waits for the join of its needs at the next attempt. The rejoin enters that step, so it clears the step's
round as an entry does (`clearRejoinedRound`: as `enteredRow` does, and at the reviewer's step every linked pull
request's decision), but its row keeps of the report it held the completion's time and verdict, which the settle's
rejoin reads (`rejoinedRow`). So a decision recorded before the rejoin neither passes nor rejects the new join, and a
person's approval waits for a report given on it (LEGION 2026-12-19 11:30:16Z). A carried join (`carried`, Go's
`Join.Carried`) keeps the start the task's row holds and names no From or Reason: the settle passes it for a step that
never started, whose first join's start stands for the join that replaces it. While a task verifies (`aTaskVerifies`)
it rejoins nothing, carried or not: the task stays where it stands, and a passed task or one that waits for its
attestation records that the verifying holds it (`waitVerifying`; LEGION's rule and ruling (a)). It moves a task and
calls into
`review.go`, so it stands here. -/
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
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase,
              «from» := if carried then "" else «from», reason := if carried then "" else rejoinReason, carried } }).2
  return st

/-- Go's `settlePass` (`attest.go`), one whole pass of the settle of the attestations: the finish (`finishAttested`),
then, over the tasks the finish left, each stale join rejoined, and each wait for attestation whose work stands moved
on (its merge's gate read on the way), or rejoined where the task implements nothing and its work was rejected, its
reviewer's row holds no report on this join, or its join is no longer current. -/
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
    -- holds none (`rejoinedRow`; LEGION 2026-12-19 11:30:16Z).
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- Go's loop in `settleAttestations`: the whole pass again, at most `fuel` passes, returning early when a pass changes
nothing. A pass changes nothing where it emits no effect, makes no task done and sets no task waiting for a verifying
(`verifyingWaits`): every other write of a pass comes with an effect it emits (`SettleFixpoint.settle_pass_quiet`). -/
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

/-- The open run of `t`'s merger at `t`'s place, in the generation. -/
def openMergeRun (s : State) (t : Task) : Option OpenRun :=
  s.openRuns.find? fun r => r.task == t.id && r.place == t.«at» && r.role == Merger && r.generation == s.generation

/-- The end of the merge run `r` whose task's own pull request merged into another issue's branch: its owed task mooted
as the run's end, its end_step (stopped), and the run dropped from the open runs (LEGION 2026-12-19 00:08:46Z). -/
def endMergeRun (st : Stepping) (r : OpenRun) : Stepping :=
  let st := if r.entry > 0 then
      mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd
    else st
  let st := (emit st { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
      result := ResultStopped, generation := r.generation } }).2
  { st with s.openRuns := st.s.openRuns.filter (· != r) }

/-- Rule 2 (LEGION 2026-12-18 23:44Z, run end 2026-12-19, INFRA-6532): `t`'s own pull request `pr` while `t` stands at
its merge. Merged into another issue's branch, it ends the open merge run in the same step (`endMergeRun`), and `t`
stands at its merge with no run, until a pull request of its own opens. Open, with the merger's run still open, it
gives that run its work (`run_pull_request`, which the runner applies to the run's task text) and tells that merger,
starting nothing new, so one live start per agent holds. Open, with no merger run of `t` open and
`t` running at its merge with no wait, it starts the merger on it (`enter`: the entry of the merge place, as the move
into merging owes). A task that waits at its merge's gate has no merger yet, and its gate's release starts it. The
merger's report (handoff_complete, before each merge) ends no run. -/
def atMergePull (st : Stepping) (t : Task) (pr : PullRequest) : Stepping :=
  match openMergeRun st.s t with
  | some r =>
    if pr.state == PullRequestMerged && pr.mergedIntoIssueBase then endMergeRun st r
    else if pr.state == PullRequestOpen then
      (emit (emit st { (default : Effect) with
          kind := EffectRunPullRequest
          step := { (default : StepRecord) with
            task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
            generation := r.generation }
          merge := { repo := pr.repo, number := pr.number } }).2 { (default : Effect) with
        kind := EffectRoleMessage
        message := { «to» := r.claim, role := Merger, body := mergerNewPullWords st.s.issue t.id pr } }).2
    else st
  | none =>
    if pr.state == PullRequestOpen && t.state == TaskRunning && t.wait == "" then enter st t false default "" default
    else st

/-- Go's `pullRequestEvent`. A pull request that is not the task's own, merged to main (`mergedToMain`: a merge into
another issue's branch is no merge of the issue, LEGION 2026-12-20 19:24Z), finishes the merge of a task at its merge
that has nothing else left to merge, or asks the read of its branch the finish waits for (`settleMergeFinish`, naming
that pull request); the runner raises it for a merge of a pull request the issue links. -/
def pullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !p.own then
    let (ti, found) := taskIndex s.tasks p.task
    if !found || !mergedToMain p.pullRequest then
      return (s, [])
    let st := settleMergeFinish { s, effects := [], «at» } ti
      { repo := p.pullRequest.repo, number := p.pullRequest.number }
    return (st.s, st.effects)
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if found && standing (s.tasks.getD ti default) == Merging then
    let merged := atMergePull st (s.tasks.getD ti default) p.pullRequest
    return (merged.s, merged.effects)
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  -- A passed task whose own pull request merged to main stands as on main: its own pull request's event moves nothing
  -- (LEGION 2026-12-17 22:52Z, INFRA-3570: no step changes such a task except to close it).
  if onMain t && stepsPassed t then
    return (st.s, [])
  -- The row of the step t stands at, as the settle reads it, and that step's run: another step's completion moves no
  -- step.
  let row := stepRow s t
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  -- LEGION 2026-12-18 16:29Z and 17:48Z: a pull request that can change no more holds no completion; one closed without
  -- merging, or merged at another head, ends the hold as the refusal the completion would have had then. LEGION
  -- 20:12Z: where the task's work is on main, it ends by applying the task's step as work on main. A task whose steps
  -- passed holds no completion to end (`standing` reads a passed task at its implementation step as implementing), so
  -- its settled pull request changes nothing more: ending its hold would owe its step's start again and leave
  -- it passed (Guarantee 1's Occupants and Carried, G1On10082's witness).
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers && !stepsPassed t then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report } ended worked (mainHead t pr)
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
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- The task `id` runs at `place` and waits for nothing: the one case where a report behind its role's entry sends
that entry again (LEGION, 2026-12-16 16:31Z, on INFRA-6532's finding that the re-owe reached a task waiting for its
agent while another task held it). A task in any wait — for its agent, its children, an attestation or a join — gets
the refusal alone, and the release of its wait owes a fresh entry. -/
def runsFreeAt (tasks : List Task) (id : String) (place : Int64) : Bool :=
  (taskIndex tasks id).2 && (tasks.getD (taskIndex tasks id).1 default).state == TaskRunning &&
    (tasks.getD (taskIndex tasks id).1 default).wait == "" && (tasks.getD (taskIndex tasks id).1 default).«at» == place

/-- Go's `runsStep`: the task `t`, running at `step` at `place`, runs that step: it does not wait for its agent (a held
start, which raises no run while the agent is busy), and no start of it there is owed above the run the record holds
there (`supersedingEntry`: a refused start, whose run the record does not hold). LEGION's decision of 2026-12-19
(#10082 design row 3, option (iii)): a task whose owed start has no run makes no role run its phase (`runsAt`, which
passes the task's own place), as main, which stops such a task, never counts it; nor does it have a current run there
(rule 9a, which passes the place `activePlace` admitted). A task that runs no run and is owed nothing (a carried task)
still runs its step. -/
def runsStep (s : State) (t : Task) (place : Int64) (step : LineStep) : Bool :=
  let entry := (entryRun s.runs t.id place step.role).1.entry
  t.wait != WaitAgent && supersedingEntry s.owed t.id place step.role entry == entry

/-- Go's `runsAt` (doc.go): some running task stands at `p` with `role` on its place and runs that step (`runsStep`). -/
def runsAt (s : State) (p : Phase) (role : String) : Bool := Id.run do
  for t in s.tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && t.state == TaskRunning && step.phase == p && step.role == role && runsStep s t t.«at» step then
      return true
  return false

/-- Go's `ReportPlaced` (rule 9a): `r` is of an active place of `t` and of `t`'s own current run there: `rolePlace` gives
`r.role` such a place, `t` runs its step there (`runsStep`: a task that waits for its agent has no current run, whatever
another task runs), and `r`'s own run of `r.role`, where one is found, ran at an active place of `t`. A task whose own
place is no active place (it stands at no place of its line) is outside rule 9a, and the rules after it answer its
report as before. -/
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
  -- Rule 9a: phase alone would also read as current a report of another place of `t` whose phase is `t`'s, or one
  -- another task running `r.role` makes current, so past this rule a report of `t`'s phase is of `t`'s active place and
  -- of `t`'s own current run there.
  if reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands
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

  let before := reviewRound s t row «at»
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
  let (ended, worked) := endingOf s t stands row entry
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := settleRound st ti row before «at» carried ended worked
  else if stands == Merging then
    if r.role == Merger then
      st := settleMergeFinish st ti default
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return settleStep st
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
    (st.s, st.effects)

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
    let step := (stepAt t t.«at»).1
    let close : Core.Close := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
                                outcome := Core.Started }
    st := (emit st { (default : Effect) with kind := EffectClose, close }).2
    st := removeAgentWait st i
    let t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (holds, st') := holdsStart st t w.start.movedBack w.start.report default
    st := st'
    if holds then
      st := rememberHeldRetroAgent st t.id
      continue
    let t := st.s.tasks.getD ti default
    st := enterReady st t step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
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
      if !stands || place != r.place then true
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

/-- Go's `returnsLacking`: the settle's return pass returns task `t` of `s`: the plan attests, the tree does not linger,
`t`'s own pull request did not merge to main (it would stand as on main, `standsOnMain`, or as merged at the merge's
gate, `mergeAttested`; a merge into another issue's branch is no merge of its work, spec v105), `t` passed, or merges
and waits for attestation at the merge's gate, which has not merged it, and `t` is in one of the pass's cases: its own
head's read stands and lacks an input (`readLacksInput`, LEGION's decisions of 2026-12-16 22:36Z and 22:53Z); or it
implements and cannot be read, no run of it at its place standing in the current generation (`unreadable`, LEGION's
decisions of 2026-12-17 06:33Z for a passed task and 08:05Z at the merge's gate). While a task verifies
the pass holds such a task instead (`returnLacking`). -/
def returnsLacking (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    (readLacksInput s t || implements t && unreadable s t)

/-- Go's `rejoinsUnread`: the settle's return pass rejoins task `t` of `s` (`rejoinAttester`: a new join, its own step
runs again): the plan attests, the tree does not linger, `t`'s own pull request did not merge to main (it stands as on
main and holds no task, or as merged at the merge's gate), `t` passed, or merges and waits for attestation at the
merge's gate, implements nothing, and cannot be read (`unreadable`; LEGION's decisions of 2026-12-17 08:05Z for a
passed task and of 2026-12-18 08:34Z, #10082, for the task that merges at its gate: with no run in the generation no
read of its head is ever asked, so its gate stays shut, and the rejoin runs its step again, whose run lets the read be
asked; main's `returnLacking`, `workflow/attestation.go:774` and `:800-804` at cybermonklabs/legion#9982's 22fa0ba1,
which joins again such a task at its gate too). While a task verifies `rejoinAttester` holds such a task
instead. -/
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

/-- Go's `returnLacking`, the settle's return pass: each task of the state the pass begins with (`s0`) that the pass
returns (`returnsLacking`) goes back to its last implementation step by the return of a failed input (`returnInput`):
it runs again, its count of returns raised, and its start, the ordinary start of that step, is owed or held carrying
its own head as the one that failed, so its implementer brings the input in, or makes the head the current generation
can read; a task that merges reaches the merge's gate again only through a read of its new head. Each task it rejoins
(`rejoinsUnread`) goes back to its first attesting place through `rejoinAttester`: a new join is asked, and its own
step runs again. A task whose own pull request merged to main stays: it stands as on main and holds no task, or
stands as merged at the merge's gate. While a task of `s0` verifies (`aTaskVerifies`), the pass returns and rejoins
nothing: each task it would return or rejoin stays where it stands, and a passed one, or one that waits for its
attestation, records the verifying it waits for (`waitVerifying`; LEGION's rule and ruling (a)). -/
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
    else if rejoinsUnread s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

/-- Go's `settleMergeFinishes` (`settle.go`), the settle's last pass: where the issue is in the workflow, each task, in
the order of the tasks, has its merge finished, or the read of its branch that finish waits for asked, as the merger's
report and a linked merge have it (`settleMergeFinish`, naming no linked pull request). So a finish that a hold of the
close, a linked pull request or a missing read of the branch kept back when the merger reported is judged again at the
next fact that changed what it reads: the boot's take of the links, the removal or refusal of the last link that held
the close, or the answer of the branch's read. -/
def settleMergeFinishes (st : Stepping) : Stepping := Id.run do
  if st.s.outOfWorkflow then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    st := settleMergeFinish st ti default
  return st

/-- Go's `settle` (`settle.go`): where no task verifies, the end of each wait for a verifying (`releaseVerifying`)
first, then the attestation settle and the passes after it, the merges' finishes last. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := settleMergeFinishes
    (returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying st)) none))))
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
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settle s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else (s, [])

end Workflow
