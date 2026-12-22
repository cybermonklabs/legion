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

/-- A later member's standing row alone is not a reservation: the loader reads it before any start.
An earlier member's row still holds its agent between the end of its run and its next handoff. -/
def groupAgentRunning (s : State) (t : Task) (place : Int64) (identity : AgentIdentity) : Bool :=
  let members := wholeGroupOf t
  let other := fun (p : Int64) =>
    p != place && members.contains p && !tookReport t p
  let recorded := fun (a : AgentOccupant) =>
    a.task == t.id && !a.childrenHeld && agentsMatch identity { planned := a.agent, claim := a.claimAgent }
  let holds := fun (p : Int64) (claim : String) =>
    other p && (stepAt t p).2 &&
      (agentsMatch identity (agentOfStep (stepAt t p).1 claim) ||
        s.runningAgentsKnown && s.runningAgents.any (fun a => a.place == p && recorded a))
  s.openRuns.any (fun u => u.task == t.id && u.generation == s.generation && holds u.place u.claim) ||
    s.owed.any (fun o => o.task == t.id && holds o.place o.claim) ||
    (s.runningAgentsKnown && t.state == TaskRunning && !t.agentHeldByChildren && t.wait == "" &&
      s.runningAgents.any (fun a => a.place < place && other a.place && recorded a))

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
keeps that name in the snapshot the step leaves, as the record's own next read gives it. A task holds one occupant at
each place, so each member of a group holds its own. -/
def rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) : Stepping :=
  if !st.s.runningAgentsKnown || t.id == "" || claim == "" || step.owner || step.phase == Merging then st
  else
    let a := startIdentity st.s t step claim
    let occupant : AgentOccupant :=
      { task := t.id, place := t.«at», agent := a.planned, claimAgent := a.claim, childrenHeld := false }
    { st with s.runningAgents := put st.s.runningAgents occupant fun a b =>
      (compare a.task b.task).then (compare a.place b.place) }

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

/-- Go's `memberStanding` (`group.go`): `place` is an active member of the group of joined steps `t` stands at, whose
run stands beside the other members' while the group runs: `t` runs or is held, waits for nothing (as `stepStanding`
reads a step's standing), at a group of more than one step. A group its pass or return holds at the gate waits for its
attestation, so no member stands, and every member's run ends at the settle (CHECK's ruling of 2026-12-20 03:21Z). -/
def memberStanding (t : Task) (place : Int64) : Bool :=
  (t.state == TaskRunning || t.state == TaskHeld) && t.wait == "" && grouped t && (groupOf t).contains place

/-- A grouped hand-off can check a member's wait with the task-wide wait cleared locally. -/
def invalidAgentWaitAt (s : State) (t : Task) (w : AgentWaiter) : Core.Withdrawal := Id.run do
  if tookReport t w.place || (!memberStanding t w.place && (t.wait != WaitAgent || t.«at» != w.place)) then
    return Core.EntrySuperseded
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

/-- A children-held wait stays until its tree releases it. A joined member's wait holds while the member
stands and the group has not taken its report. -/
def invalidAgentWait (s : State) (w : AgentWaiter) : Core.Withdrawal := Id.run do
  if w.generation != s.generation then return Core.RunEnd
  let (ti, ok) := taskIndex s.tasks w.task
  if !ok then return Core.TaskWithdrawn
  return invalidAgentWaitAt s (s.tasks.getD ti default) w

def removeAgentWait (st : Stepping) (i : Nat) : Stepping :=
  { st with s.agentWaiters := st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1) }

def mootAgentWait (st : Stepping) (i : Nat) (by_ : Core.Withdrawal) : Stepping :=
  let w := st.s.agentWaiters.getD i default
  let moot : Core.Moot := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode, by_ }
  let st := (emit st { (default : Effect) with kind := EffectMoot, moot }).2
  removeAgentWait st i

/-- Go's `mootAgentWaits`: each wait of the queue that `of` names is withdrawn, by `by_`, a wait of another generation
by run end; a wait no effect holds (Episode 0) is dropped with no withdrawal. -/
def mootAgentWaits (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) : Stepping := Id.run do
  let mut st := st
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    if !of w then i := i + 1
    else if w.episode == 0 then st := removeAgentWait st i
    else st := mootAgentWait st i (if w.generation != st.s.generation then Core.RunEnd else by_)
  return st

/-- Go's `mootAgentTask`: every wait of `task` is withdrawn (`mootAgentWaits` with the task's own test, written out so
the proofs over it read the loop as it was before groups). -/
def mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) : Stepping := Id.run do
  let mut st := st
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    if w.task != task then i := i + 1
    else if w.episode == 0 then st := removeAgentWait st i
    else st := mootAgentWait st i (if w.generation != st.s.generation then Core.RunEnd else by_)
  return st

/-- Go's `mootAgentMember`: the waits of the member of `task`'s group at `place` alone (`waitMember`) are withdrawn: a
member's new entry or wait supersedes its own earlier wait and leaves the other members'. -/
def mootAgentMember (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) : Stepping :=
  mootAgentWaits st (fun w => w.task == task && w.place == place) by_

/-- Go's `waitAgent`: holds the serial step's start. A hand-off or retry can retain the time an earlier wait began. -/
def waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : Stepping := Id.run do
  let mut st := mootAgentTask st t.id Core.EntrySuperseded
  let claim := start.claim
  let o : Owe := { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, movedBack := start.movedBack,
    report := start.report, reason := start.reason, failed := start.failed,
    groupReports := start.groupReports, fresh := start.fresh }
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

/-- Go's `WaiterOfAwait`: the held start the `await_agent` `f` opens, read from `f` alone: its wait's generation,
moment and agents, its task, place, role and claim, its id as the episode, and its start whole. The runner keeps `f`
until its start obligation closes or is withdrawn, and the loader reads a member's wait back from it, so the waiter a
reload gives is the one the core held (`waitMember`). -/
def waiterOfAwait (f : Effect) : AgentWaiter :=
  { generation := f.agentWait.generation, task := f.owe.task, place := f.owe.place, role := f.owe.role,
    claim := f.owe.claim, agent := f.agentWait.agent, claimAgent := f.agentWait.claimAgent, since := f.agentWait.since,
    episode := f.id, childrenHeld := false, start := f.owe }

/-- Go's `forgetMember` (`group.go`): only the reservation of `task` at `place` is released. -/
def forgetMember (st : Stepping) (task : String) (place : Int64) : Stepping :=
  if !st.s.runningAgentsKnown then st
  else { st with s.runningAgents := st.s.runningAgents.filter fun o => !(o.task == task && o.place == place) }

/-- Go's `waitMember` (`group.go`): holds `start`, the start of the member of `t`'s group at `place`, on a wait for its
busy agent from `since`, as `waitAgent` holds the start of a step of its own: an `await_agent` of the member's start at
its place, its start obligation, and its place in the agent queue, which shows it. The waiter is the one the
`await_agent` opens (`waiterOfAwait`). Only that member's earlier wait is withdrawn (`mootAgentMember`); the task itself
waits for nothing and stands where it stood, beside its other members' runs. -/
def waitMember (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe) (since : Core.Time) :
    Stepping := Id.run do
  let mut st := mootAgentMember st t.id place Core.EntrySuperseded
  let claim := start.claim
  let o : Owe := { (default : Owe) with
    claim, role := step.role, task := t.id, place, phase := step.phase, movedBack := start.movedBack,
    report := start.report, reason := start.reason, failed := start.failed,
    groupReports := start.groupReports, fresh := start.fresh }
  let a := agentOfStep step claim
  let identity : AgentWaitIdentity :=
    { generation := st.s.generation, since, agent := a.planned, claimAgent := a.claim }
  let (id, next) := emit st { (default : Effect) with kind := EffectAwaitAgent, owe := o, agentWait := identity }
  st := next
  let w := waiterOfAwait { (default : Effect) with id, kind := EffectAwaitAgent, owe := o, agentWait := identity }
  st := { st with
    s.runningAgents := (forgetMember st t.id place).s.runningAgents
    s.agentWaiters := put st.s.agentWaiters w fun a b =>
      (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode) }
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
  let t0 := s.tasks.getD ti default
  let member := memberStanding t0 w.place
  let t := if member then memberView t0 w.place else t0
  let (step, found) := stepAt t w.place
  let identity : AgentIdentity :=
    if found then startIdentity s t step w.claim else { planned := w.agent, claim := w.claimAgent }
  -- A member's agent is held, too, by another member of its group that has not reported.
  if agentRunning s w.task identity || member && groupAgentRunning s t w.place identity then return false
  for earlier in s.agentWaiters.take index do
    if earlier.generation != s.generation || earlier.childrenHeld || invalidAgentWait s earlier != "" then continue
    let (ti, ok) := taskIndex s.tasks earlier.task
    if ok && (s.tasks.getD ti default).state == TaskRunning && !(s.tasks.getD ti default).agentHeldByChildren &&
        agentsMatch identity { planned := earlier.agent, claim := earlier.claimAgent } then return false
  return true

/-- Go's `agentBusy` (`step.go`) under the agent `identity`: the step of `t` at its place waits for that agent
rather than starts, because a claim of it works another task's step, or another task's wait for it stands already.
The members of `t`'s own group are not another task: a member's busy read adds them (`memberBusy`,
`groupAgentRunning`). -/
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
  st := forgetRunningAgent st t.id
  st := tellEnded st ended
  return (emit st { (default : Effect) with
    kind := EffectTakeMerge
    step := { (default : StepRecord) with task := t.id, place := t.«at», role := step.role, claim }
    merge := { repo := t.pullRepo, number := t.pullNumber } }).2

/-- Go's `enterReady`: raises the entry only after the start's holds and agent wait have cleared. An entry not from a
wait withdraws the task's earlier waits; the entry of a member of a group withdraws that member's own alone
(`mootAgentMember`), and leaves the other members' waits in the queue. -/
def enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (movedBack : Bool)
    (carried : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (fresh : Bool := false) : Stepping := Id.run do
  let mut st := st
  if !fromAgent then
    st := if grouped t then mootAgentMember st t.id t.«at» Core.EntrySuperseded
      else mootAgentTask st t.id Core.EntrySuperseded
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
  let startHead := if grouped t then carried.head else ""
  st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role,
                                                                    claim, entry, movedBack, given := true, startHead } }
  if step.role == Reviewer then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  st := owe st EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack, report := carried,
    reason, failed, fromAgentWait := fromAgent, groupReports := st.carry, fresh }
  st := rememberRunningAgent st t step claim
  st := tellEnded st ended
  if step.phase == Merging && onMainByOwnPullRequest t then
    st := (emit st { (default : Effect) with
      kind := EffectTellCloseHolds
      merge := { repo := t.pullRepo, number := t.pullNumber } }).2
  return st

/-- Go's `memberBusy` (`group.go`): the member of `view`'s task at `view`'s place waits for its agent: another task
holds or waits for it (`agentBusyUnder`), or another member of the same group that has not reported runs on it or is
owed a start on it (`groupAgentRunning`). The agent is the one the member's start runs under (`startIdentity`), as a
step of no group reads it (`startBusy`) and as `agentWaitReady` reads a member's held start: a hand-off does not forget
the task's running agents, so the claim agent stored for the member's own run at its place is the one it would run
as. -/
def memberBusy (s : State) (view : Task) (step : LineStep) (claim : String) : Bool :=
  if view.id == "" || claim == "" || step.phase == Merging || step.owner then false
  else
    let identity := startIdentity s view step claim
    agentBusyUnder s view step claim identity || groupAgentRunning s view view.«at» identity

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

/-- Go's `enterMember` (`group.go`): `t`'s member at `p` starts, or holds its start in the agent queue where its agent
is busy (`waitMember`): its row's last completion cleared and any start still owed for it withdrawn either way, so the
held start answers for the owed start its entry withdraws. A handed-off start keeps the input it returned for and
whether it asks for a fresh session. -/
def enterMember (st : Stepping) (t : Task) (p : Int64) (movedBack : Bool) (carried : Handoff) (reason : String)
    (told : Notice) (fromAgent : Bool) (failed : FailedInput) (fresh : Bool := false) : Stepping := Id.run do
  let mut st := st
  let view := memberView t p
  let step := (stepAt t p).1
  let claim := claimOf st.s view p
  if step.phase == Accepting then
    st := mootAgentMember st t.id p Core.EntrySuperseded
    st := mootOwed st (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    let run : Run := { (default : Run) with task := t.id, place := p, role := step.role, claim }
    if fromAgent && decide (run ∈ st.s.runs) then
      return tellEnded st told
    st := clearSignOff st view
    st := { st with s.runs := putRun st.s.runs run }
    st := tellEnded st told
    let notice : Notice := { (default : Notice) with
      to := st.s.owner
      kind := "owner-step-start"
      task := t.id
      place := p
      role := step.role
      phase := step.phase
      why := reason }
    return (emit st { (default : Effect) with kind := EffectNotice, notice }).2
  if memberBusy st.s view step claim then
    let (row, stands) := enteredRow st.s view step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    st := waitMember st t p step { (default : Owe) with
      claim, movedBack, report := carried, reason, failed, groupReports := st.carry, fresh } st.«at»
    return tellEnded st told
  return enterReady st view step claim movedBack carried reason told fromAgent failed fresh

/-- Go's `enterGroup` loop: each member of `ps` enters in order (`enterMember`), the first told `told` and each later
one nothing. -/
def enterMembers (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String)
    (places : List Int64) (told : Notice) (fresh : Bool := false) : Stepping :=
  match places with
  | [] => st
  | p :: ps =>
    enterMembers (enterMember st t p movedBack carried reason told false default fresh) t movedBack carried reason
      ps default fresh

/-- Go's `endRun` (`settle.go`) of a run with no start running it again (`starting` nil): the task still owed for `r`
mooted as run end, then `r`'s `end_step`, stopped. `endOverRuns` writes the same for each run it ends. -/
def endRunStopped (st : Stepping) (r : OpenRun) : Stepping :=
  let st := if r.entry > 0 then
      mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd
    else st
  (emit st { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
      result := ResultStopped, generation := r.generation } }).2

def namesRun (step : StepRecord) (r : OpenRun) : Bool :=
  step.task == r.task && step.place == r.place && step.role == r.role && step.entry == r.entry

def endUnnamedGroupRun (named : Nat) (st : Stepping) (r : OpenRun) : Stepping :=
  if (st.effects.take named).any (fun e => e.kind == EffectEndStep &&
      (e.step.generation != 0 || e.step.result == ResultStopped) &&
      e.step.generation == r.generation && e.step.claim == r.claim && namesRun e.step r) then st
  else endRunStopped st r

/-- Retire this task's current-generation runs from `groupStart t` through the last active member, inclusive.
Go: `packages/daemon/internal/core/workflow/group.go:173–175,191–202` at `58a9290e`. -/
def endGroupEntryRuns (st : Stepping) (t : Task) (last : Int64) : Stepping :=
  let over := fun r : OpenRun =>
    r.task == t.id && r.generation == st.s.generation && groupStart t <= r.place && r.place <= last
  let openRuns := st.s.openRuns.filter (fun r => !over r)
  let st := (st.s.openRuns.filter over).foldl (endUnnamedGroupRun st.effects.length) st
  { st with s.openRuns := openRuns }

/-- Go's `enterGroup` (`group.go`): each active member of `t`'s group starts at its own place (`enterMember`); a member
whose agent is busy waits for it in the agent queue at its own place and starts once that agent is free. The group's
entry supersedes every earlier wait of the task, as a step's entry does. The owner is told the step the move ended
once. -/
def enterGroup (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice)
    (fresh : Bool := false) : Stepping :=
  let members := groupOf t
  let st := endGroupEntryRuns st t (members.getLastD t.«at»)
  let t := { t with groupTaken := [], groupReturnTo := 0 }
  let st := mootAgentTask { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 t } t.id
    Core.EntrySuperseded
  enterMembers st t movedBack carried reason members ended fresh

/-- A taken report, current owned wait or current open run still backs the member without any owe (`group.go`). -/
def memberHasOtherStart (s : State) (t : Task) (p : Int64) : Bool :=
  if tookReport t p then true
  else if s.agentWaiters.any (fun w => w.task == t.id && w.place == p && w.generation == s.generation && w.episode != 0)
    then true
  else s.openRuns.any fun u => u.task == t.id && u.place == p && u.generation == s.generation

/-- An owed start also keeps the hand-off from entering the member again (`group.go`). -/
def memberStarted (s : State) (t : Task) (p : Int64) : Bool :=
  memberHasOtherStart s t p || s.owed.any (fun o => o.task == t.id && o.place == p)

/-- Go's `handoffOfRow` (`group.go`): `row`'s report as a next task carries it, its word that of `phase` where `row`'s
role writes it. -/
def handoffOfRow (row : Row) (phase : Phase) : Handoff :=
  let (word, writer) := handoffOf phase
  { word := if writer != row.role then "" else word, version := row.version, role := row.role, session := row.session,
    head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }

/-- Go's `workFromHandoff` (`group.go`): the report of the step whose work `t`'s group reads, the first step before the
group's first member of the type implementation (`returnTarget`), as its row holds it. -/
def workFromHandoff (s : State) (t : Task) : Handoff :=
  let first := memberView t (groupStart t)
  let «from» := returnTarget first
  if «from» == 0 then default
  else
    let step := (stepAt t «from»).1
    handoffOfRow (rowAt s.rows t.id «from» step.role) step.phase

/-- Go's `completedWork`: the work `t`'s group reads (`workFromHandoff`) where the record holds that step's completion,
else no report. -/
def completedWork (s : State) (t : Task) : Handoff :=
  let «from» := returnTarget (memberView t (groupStart t))
  if «from» == 0 || (rowAt s.rows t.id «from» (stepAt t «from»).1.role).completed == 0 then default
  else workFromHandoff s t

/-- Go's `handGroup` loop over the places `ps` of the group of the task at `ti`: each member the group has not started
this round (`memberStarted`) starts at its own place, or waits where its agent is busy (`enterMember`), carrying
the engine's start, including whether it asks for a fresh session. -/
def handMembers (ti : Nat) (start : Owe) : List Int64 → Stepping → Stepping
  | [], st => st
  | p :: ps, st =>
    let t := st.s.tasks.getD ti default
    if memberStarted st.s t p then handMembers ti start ps st
    else handMembers ti start ps
      (enterMember st t p start.movedBack start.report start.reason default true start.failed start.fresh)

/-- Only a worker start owed by this hand-off ends the task's wait. -/
def clearOwedHandOffWait (st : Stepping) (ti from_ : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.wait != "" && (st.effects.drop from_).any (fun f => f.kind == EffectOweTask && f.owe.task == t.id) then
    { st with s.tasks := putTask st.s.tasks ti { t with wait := "" } }
  else st

/-- Go's `stepStanding` (`settle.go`). -/
def stepStanding (t : Task) : Int64 × Bool :=
  if (t.state != TaskRunning && t.state != TaskHeld) || t.wait != "" then (0, false)
  else if !(stepAt t t.«at»).2 then (0, false)
  else (t.«at», true)

/-- Go's `runOver` (`settle.go`): `starting` is the place a start runs again, where a settle before a
start names one. A run of an active member of the group its task stands at stands beside the other members' runs
(`memberStanding`). -/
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
      if (!stands || place != r.place) && !memberStanding t r.place then true
      else s.lingers && ((stepAt t r.place).1.phase != Merging || s.mergeCannotLand)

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

/-- Go's `endOverRunsWhere` (`settle.go`); an ordinary settle reads all runs. -/
def endOverRuns (st : Stepping) (starting : Option StartPlace) (inScope : OpenRun → Bool := fun _ => true) :
    Stepping := Id.run do
  let settled := st.effects.length
  let mut st := st
  let mut kept : List OpenRun := []
  for r in st.s.openRuns do
    if !inScope r || !runOver st.s r starting then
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

def handGroupSupersedesOwe (s : State) (t : Task) (places : List Int64) (o : Owed) : Bool :=
  o.task == t.id && places.contains o.place &&
    (let (step, ok) := stepAt t o.place
     ok && step.role == o.role && !memberHasOtherStart s t o.place &&
       !s.owed.any (fun other => other.task == t.id && other.place == o.place && other.role != o.role))

/-- A terminal held hand-off must not withdraw the only member left. -/
def repairsHeld (t : Task) (places : List Int64) : Bool :=
  t.wait != "" && decide (2 ≤ places.countP (fun p => !tookReport t p))

def handGroupRepairsHeldWait (s : State) (t : Task) (places : List Int64) (w : AgentWaiter) : Bool :=
  repairsHeld t places && w.task == t.id && places.contains w.place && !tookReport t w.place &&
    w.generation == s.generation && w.episode != 0 && invalidAgentWaitAt s { t with wait := "" } w != ""

def handGroupRepairsHeldOwe (t : Task) (places : List Int64) (o : Owed) : Bool :=
  repairsHeld t places && o.task == t.id && places.contains o.place && !tookReport t o.place &&
    (let (step, ok) := stepAt t o.place
     ok && step.role != o.role)

/-- Check the matching-role owe only after clearing obsolete keys that can hide it. Go: `group.go:310–349`. -/
def handGroupPreflight (st : Stepping) (t : Task) (places : List Int64) : Stepping :=
  let st := endOverRuns st none (fun r => r.task == t.id && places.contains r.place)
  let st := if repairsHeld t places then
    let st := mootAgentWaits st (handGroupRepairsHeldWait st.s t places) Core.EntrySuperseded
    mootOwed st (handGroupRepairsHeldOwe t places) Core.EntrySuperseded
  else st
  if t.wait != "" then mootOwed st (handGroupSupersedesOwe st.s t places) Core.EntrySuperseded
  else st

/-- Go's `handGroup` (`group.go`): `start`, a start of the first active member of the group the task at `ti` stands at
that the engine handed the core (`awaitAgent`), is the start of each active member the group has not started this
round, carrying the reports `start` carries. A hand-off names no report: where `start` carries no report of its own and
no group's reports, every member reads the work the group reads where the record holds its completion
(`completedWork`), as a member started in the group's entry does. -/
def handGroup (st : Stepping) (ti : Nat) (start : Owe) : Stepping :=
  let t := st.s.tasks.getD ti default
  let places := groupOf t
  let st := handGroupPreflight st t places
  let start := if start.report == default && start.groupReports.isEmpty then
      { start with report := completedWork st.s t }
    else start
  let from_ := st.effects.length
  let st := handMembers ti start places { st with carry := start.groupReports }
  clearOwedHandOffWait { st with carry := [] } ti from_

/-- Go's `startMemberWait` (`group.go`): the member whose wait is the agent queue's at `i`, a member of the group of
the task at `ti`, starts: its wait ends as started, and its task is owed from the wait at its own place, carrying the
start as `agentAvailable` starts a free waiter of a step of its own. The runner keeps the `await_agent` that opened
the wait, so the loader can recover the whole start. -/
def startMemberWait (st : Stepping) (ti : Nat) (i : Nat) : Stepping :=
  let w := st.s.agentWaiters.getD i default
  let t := st.s.tasks.getD ti default
  let step := (stepAt t w.place).1
  let closed : Core.Close :=
    { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode, outcome := Core.Started }
  let st := removeAgentWait (emit st { (default : Effect) with kind := EffectClose, close := closed }).2 i
  let st := enterReady { st with carry := w.start.groupReports } (memberView t w.place) step w.claim
    w.start.movedBack w.start.report w.start.reason default true w.start.failed w.start.fresh
  { st with carry := [] }

/-- Go's `startWaitingMembers` (`group.go`): each active member of the task at `ti`'s group whose start waits in the
agent queue (`waitMember`) and whose agent is now free (`agentWaitReady`) starts, in place order, as `agentAvailable`
starts a free waiter (`startMemberWait`). It can start only a wait the input event saw, not a wait the same event just
opened. A member's report frees its agent, so another member already waiting for that agent may start in this step. -/
def startWaitingMembers (st : Stepping) (ti : Nat) (inputWaiters : List AgentWaiter) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if !memberStanding t t.«at» || st.s.lingers then return st
  let mut st := st
  for p in groupOf t do
    let i := (st.s.agentWaiters.findIdx? fun w => w.task == t.id && w.place == p && w.episode != 0).getD
      st.s.agentWaiters.length
    if i >= st.s.agentWaiters.length then continue
    let w := st.s.agentWaiters.getD i default
    if !inputWaiters.any (fun q => q.episode == w.episode && q.task == w.task && q.place == w.place &&
        q.role == w.role && q.generation == w.generation) then continue
    if invalidAgentWait st.s w != "" || !agentWaitReady st.s i then continue
    st := startMemberWait st ti i
  return st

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
  · split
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
  let st := clearSignOff (forgetRunningAgent st t.id) t
  let (holds, st) := holdsStart st t movedBack carried reason ended
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let t := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  if grouped t && isStepPlace t t.«at» then
    return enterGroup st t movedBack carried reason ended fresh
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with
      claim, movedBack, report := carried, reason, groupReports := st.carry, fresh } st.«at»
    return tellEnded st ended
  return enterReady st t step claim movedBack carried reason ended false default fresh

/-- Go's `moveOn`: the run of the step it left ends as `worked` says, passed unless the caller named
another result. A task that moves on, or finishes past its last place, leaves its place: each start still owed to it
there is mooted, no longer wanted, before the move writes it (LEGION's decision of 2026-12-19 04:37:14Z, #10082
design row 3: no obligation outlives its task's standing). Under a member's report (`Stepping.group`) the group takes
the pass and nothing moves. -/
def moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  if let some g := st.group then
    return { st with group := some { g with reported := true } }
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

/-- Go's backward search, in `returnInput`, of the effects from `from` on for the last `owe_task` or `await_agent`
of `id` at `place`, which then carries `why` (Go's 977ea3c3: where `place` is a member of a group of joined steps, the
entry starts each member, and `why` goes on the start at `place`, the implementation's). -/
def oweFailedFrom (effects : List Effect) («from» : Nat) (id : String) (place : Int64) (why : FailedInput) :
    List Effect := Id.run do
  let mut found : Option Nat := none
  let mut i := 0
  for e in effects do
    if i >= «from» && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
        e.owe.place == place then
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

/-- Starts emitted by the sign-off's move carry the place it accepted. Mark the effects, not the owned wait
in state: the carrier uses the mark to read the accepted row before saving the move. -/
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

/-- The verifying hold changes nothing for an ineligible task or one already waiting for verification. -/
def skipWaitVerifying (t : Task) : Bool :=
  !holdable t || t.wait == WaitVerifying

/-- Go's `waitVerifying` (`attest.go`): the task at `ti`, where it passed or runs waiting for its attestation, waits for
the verifying that holds its rejoin or its return (`WaitVerifying`), so its next move, the end of that verifying, is
read from the task. The wait clears that task's running-agent rows (`attest.go:1268`). Any other task keeps its wait
and reservation. The settle that finds no task verifying ends the wait (`releaseVerifying`). -/
def waitVerifying (st : Stepping) (ti : Nat) : Stepping :=
  if skipWaitVerifying (st.s.tasks.getD ti default)
  then st
  else
    let t := st.s.tasks.getD ti default
    let st := forgetRunningAgent st t.id
    { st with s.tasks := putTask st.s.tasks ti { t with wait := WaitVerifying } }

/-- Go's `returnInput`: the input `id` goes back to `place`, its last implementing place, running, its
Pass raised, and that place entered moved back, the start its entry owes or holds there carrying `why`: where `place`
is a member of a group of joined steps, the start at `place`, whichever member's start the entry makes last (Go's
977ea3c3). An input that leaves its place for it leaves no start owed there: each is mooted, no longer wanted
(`leftFrom`, LEGION 2026-12-19 04:37:14Z). -/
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
  st := { st with effects := oweFailedFrom st.effects owed id place why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == place then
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

/-- The hold of Go's `returnInput` (`attest.go`) over the inputs `returnInputs` would return.
While a task verifies, each revocable input with an implementing place stays where it stands; a
passed input or one waiting for its attestation records what holds it (`waitVerifying`). -/
def holdInputs (st : Stepping) : List String → Stepping
  | [] => st
  | id :: ids =>
    let ii := (taskIndex st.s.tasks id).1
    let input := st.s.tasks.getD ii default
    holdInputs (if (!revocable input || lastImplementation input == 0) = true then st else waitVerifying st ii) ids

/-- Go's `returnAttestedAt` (`attest.go`): reads the failure at the reporting member's own place,
run entry and row. A failure with no failed input at its entry and join attempt leaves the stepping
unchanged. Otherwise the task waits for attestation, and each revocable failed input returns to its
last implementation step (`returnInputs`), or waits where it stands while a task verifies
(`holdInputs`). An input on main is never told or returned. -/
def returnAttestedAt (st : Stepping) (ti : Nat) (place : Int64) (carried : Handoff) : Bool × Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t place).length == 0 then
    return (false, st)
  let role := (stepAt t place).1.role
  let row := rowAt st.s.rows t.id place role
  let (entry, _) := entryRun st.s.runs t.id place role
  let failed := failedInputs st.s t place entry.entry
  if failed.length == 0 then
    return (false, st)
  let verifies := aTaskVerifies st.s.tasks
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id place
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  st := if verifies then holdInputs st failed else returnInputs st failed { (default : FailedInput) with
    task := t.id, place, reviewHead := row.decision.head, reviewBody := row.decision.body } carried
  return (true, st)

/-- Go's `returnAttested`: `returnAttestedAt` at the task's own place. -/
def returnAttested (st : Stepping) (ti : Nat) (carried : Handoff) : Bool × Stepping :=
  returnAttestedAt st ti (st.s.tasks.getD ti default).«at» carried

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
own place, the step run again, leaves nothing, and its entry withdraws the start owed there as any entry does. Under a
member's report (`Stepping.group`) the group takes the fail, its step to return to and its reason, and nothing moves. -/
def returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  if let some g := st.group then
    return { st with group := some { g with reported := true, failed := true, returnTo, reason } }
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
  let endBeforeEntry := worked.generation != 0 && grouped t
  let finish : Effect := { (default : Effect) with kind := EffectEndStep, step := worked }
  if endBeforeEntry then st := (emit st finish).2
  st := enter st t true carried reason ended
  return if endBeforeEntry then st else (emit st finish).2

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

/-! ## A group of joined steps (Go's `group.go`) -/

/-- Go's `memberReport`: one active member as the group reads it when it settles: its place, step, row and run, the
head its report is of, whether it passed, and for a reviewer what its round comes to now. -/
structure MemberReport where
  place : Int64
  step : LineStep
  row : Row
  entry : Run
  head : String
  passed : Bool := false
  reviewer : Bool := false
  waiting : Bool := false
  invalidated : Bool := false
  onItsWay : Bool := false
  reason : String := ""
  deriving Inhabited

/-- Go's `groupHead`: the head the members of `t`'s group report on: its pull request's where the record holds one,
else the head its runs started on; "" where neither names one. -/
def groupHead (s : State) (t : Task) : String := Id.run do
  if s.pullRequest.state != "" && s.pullRequest.head != "" then return s.pullRequest.head
  for p in groupOf t do
    let (run, ok) := entryRun s.runs t.id p (stepAt t p).1.role
    if ok && run.startHead != "" then return run.startHead
  return ""

/-- Go's `approvalWaits`: of the round of `view`'s reviewer at its place, whether an approval stands on the head of each
pull request of the round and one of them waits on GitHub's merge state (`waiting`), and whether a push is on its way
from an approved head (`onItsWay`): the task's own pull request, and for the task that works the links each open linked
one that merges in the round. A pull request of the round with no approval standing on its head ends the wait. -/
def approvalWaits (s : State) (view : Task) (row : Row) : Bool × Bool := Id.run do
  let mut waiting := false
  let mut onItsWay := false
  let mut stands := true
  let mut checks : List (PullRequest × ReviewDecision) := []
  if s.pullRequest.state != "" then checks := [(s.pullRequest, row.decision)]
  if worksLinks view then
    for other in s.linked do
      if other.state == PullRequestOpen && mergesInRound other false then checks := checks ++ [(other, other.decision)]
  for (pr, d) in checks do
    if d.state != DecisionApproved then
      stands := false
      continue
    if codeOnItsWay pr then
      onItsWay := true
      continue
    if !approvalStands pr d.head then
      stands := false
      continue
    if roundWaitsOnMergeState d pr then waiting := true
  return (waiting && stands, onItsWay)

/-- Go's `rowPasses`: the row of a member that is no reviewer holds a pass for its group: it completed with no fail. A
completion that carries no verdict, the planner's or the implementer's, passes. -/
def rowPasses (row : Row) : Bool :=
  row.completed != 0 && row.verdict != VerdictFail

/-- Go's `readMember`: the member of `t` at `p` as `settleGroup` reads it. A report that names no commit is of the head
its run started on, and where the record holds no start head of its run, of the commit the step whose work the group
reads reported (`workFromHandoff`). A member that is no reviewer passed where its row completed with no fail
(`rowPasses`). The reviewer's report is its round, read again now (`reviewRound`); but where the task's own work is on
main (`onMain`), no review on GitHub decides the review step, and a reviewer that completed is read by its report
alone, as a member that is no reviewer is. -/
def readMember (st : Stepping) (t : Task) (p : Int64) : MemberReport :=
  let step := (stepAt t p).1
  let view := memberView t p
  let row := rowAt st.s.rows t.id p step.role
  let entry := (entryRun st.s.runs t.id p step.role).1
  let head := if row.commit != "" then row.commit else if entry.startHead != "" then entry.startHead
    else (workFromHandoff st.s t).head
  let m : MemberReport := { place := p, step, row, entry, head }
  if step.phase == Accepting then { m with head := row.commit, passed := rowPasses row }
  else if step.phase != Reviewing then
    let head := if step.phase == Implementing && t.passedHead != "" &&
        (onMain t || st.s.pullRequest.state == PullRequestMerged && !st.s.pullRequest.mergedIntoIssueBase)
      then t.passedHead else head
    { m with passed := rowPasses row, head }
  else if onMain view && row.completed != 0 then { m with reviewer := true, passed := rowPasses row }
  else
    let r := reviewRound st.s view row st.«at»
    let (waiting, onItsWay) := approvalWaits st.s view row
    { m with reviewer := true, waiting, onItsWay, passed := r.outcome == .roundApproved || waiting,
             invalidated := r.outcome != .roundApproved && r.outcome != .roundRejected && !waiting && !onItsWay,
             reason := r.body,
             head := if r.outcome == .roundRejected && row.decision.state != DecisionChangesRequested then groupHead st.s t
                     else row.decision.head }

/-- Go's `unreadyEarlier`: the earliest member of `t`'s stored group before its active ones whose row holds no pass of
`head` (`rowPasses`, or a reviewer's approval), 0 for none. -/
def unreadyEarlier (s : State) (t : Task) (head : String) : Int64 := Id.run do
  for p in wholeGroupOf t do
    if p >= t.«at» then return 0
    let step := (stepAt t p).1
    let row := rowAt s.rows t.id p step.role
    let (pass, reported) :=
      if step.phase == Reviewing then (row.decision.state == DecisionApproved, row.decision.head)
      else (rowPasses row, row.commit)
    if !pass || head != "" && reported != head then return p
  return 0

/-- Go's `enterGroupAgain`: the task at `ti`'s group is entered again from its member at `place`, earlier than the one it
stands at. -/
def enterGroupAgain (st : Stepping) (ti : Nat) (place : Int64) : Stepping :=
  let t := st.s.tasks.getD ti default
  let old := groupOf t
  let st := mootOwed st (fun o => o.task == t.id && old.contains o.place) Core.NoLongerWanted
  let t := { t with «at» := place }
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let reason := s!"the step at place {place} of task {t.id} of {st.s.issue} passed on another head than the one the steps it runs together with report on, so it runs again with them"
  enter st t false (workFromHandoff st.s t) reason default

/-- Go's `rerunMembers` last loop: each member of `ms` starts again on the group's head (`enterMember`), its task read
anew, its task told the reason beside it. -/
def rerunEach (st : Stepping) (ti : Nat) : List (MemberReport × String) → Stepping
  | [] => st
  | (m, reason) :: ms =>
    rerunEach (enterMember st (st.s.tasks.getD ti default) m.place false default reason default false default) ti ms

/-- Go's `namesReturn`: `m`'s report is a failure of a member that is no reviewer, whose step to return to the group
keeps (`groupReturnTo`). -/
def namesReturn (m : MemberReport) : Bool :=
  !m.reviewer && !m.passed

/-- Go's `rerunMembers` choice of the members that run again, in place order, each with its reason: each member of
`stale`, and where a stale one `namesReturn`, every other member that does (`clears`), since the group keeps one step
to return to for all of them and the stale one's is taken back. -/
def rerunsOf (reports stale : List MemberReport) (reason again : String) : List (MemberReport × String) :=
  let clears := stale.any namesReturn
  reports.filterMap fun m =>
    if stale.any (·.place == m.place) then some (m, reason)
    else if clears && namesReturn m then some (m, again)
    else none

/-- Go's `rerunMembers` write of the task: the group takes back the report of each member of `reruns`, and where
`clears`, a stale member's failure among them, the step it keeps to return to (`groupReturnTo`). -/
def rerunTask (t : Task) (reruns : List (MemberReport × String)) (clears : Bool) : Task :=
  { t with groupTaken := t.groupTaken.filter (fun p => !reruns.any (·.1.place == p)),
           groupReturnTo := if clears then 0 else t.groupReturnTo }


/-- Go's `endRerunRuns` (`group.go`): each open run of `task` at the place of a member of `reruns` ends, in the open
runs' order (`endRunStopped`, which leaves the open runs as they are), and leaves the open runs, the others kept in
their order. -/
def endRerunRuns (st : Stepping) (task : String) (reruns : List (MemberReport × String)) : Stepping :=
  let over := fun r : OpenRun => r.task == task && reruns.any (·.1.place == r.place)
  let st := (st.s.openRuns.filter over).foldl endRunStopped st
  { st with s.openRuns := st.s.openRuns.filter (fun r => !over r) }

/-- Go's `rerunMembers`: each member of `stale`, whose report is of another head than `head` or whose review round no
longer ends, starts again on `head`, and so does every other member whose failure the group keeps one step to return
to for, where a stale member's failure is among them (`rerunsOf`): the group takes each such report back, and with a
stale failure of that kind, the step (`rerunTask`). Each such member reported, so its run ends before it starts again
(`endRerunRuns`): it holds its agent no more, and two members of one agent take turns. -/
def rerunMembers (st : Stepping) (ti : Nat) (reports stale : List MemberReport) (head : String) : Stepping :=
  let said := reports.map fun m => s!"step {m.place} ({m.step.role}) on {m.head}"
  let reason := if stale.any (·.invalidated) then
      s!"the review round no longer ends on the current pull requests, so the reviewer runs again on {head}; each step's report must still decide the work it reads"
    else
      s!"the steps that run together reported on different heads: {String.intercalate ", " said}, and the pull request's head is {head}, so each step whose report is of another head runs again on {head}; a report counts for the head its handoff record names"
  let again := s!"a step that runs together with this one failed on another head than {head}, and the step their return goes back to is read from their reports on {head} alone, so this step reports its failure on {head} again"
  let reruns := rerunsOf reports stale reason again
  let t := rerunTask (st.s.tasks.getD ti default) reruns (stale.any namesReturn)
  rerunEach (endRerunRuns { st with s.tasks := putTask st.s.tasks ti t } t.id reruns) ti reruns

/-- Go's `groupReportsOf`: the report of each member, in place order, the move the group makes carries
(`Owe.groupReports`). -/
def groupReportsOf (reports : List MemberReport) : List GroupReport :=
  reports.map fun m =>
    { place := m.place, head := m.head, verdict := if m.reviewer then m.row.decision.state else m.row.verdict,
      returnTo := 0, report := m.row.report, role := m.step.role, record := m.row.record, version := m.row.version,
      session := m.row.session, summary := m.row.summary }

/-- Go's `rowStands`: `row` holds a report a start can follow: it completed, or it holds a review's approval no person
gave, which the core reads as standing (its settle of attestations). -/
def rowStands (row : Row) : Bool :=
  row.completed != 0 || row.decision.state == DecisionApproved && !row.decision.person

/-- Go's `carriedOf`: the report the group's move carries as its own, among the members whose row stands
(`rowStands`): the reviewer's where a reviewer is such a member, else the first failed such member's on a return and
the first such member's on a pass; the first member's where no member's row stands (`carriedReport` then carries
none). -/
def carriedOf (reports : List MemberReport) (failed : Bool) : MemberReport :=
  match reports.find? (fun m => rowStands m.row && m.reviewer && (!failed || !m.passed)) with
  | some m => m
  | none =>
    match (if failed then reports.find? (fun m => rowStands m.row && !m.passed) else none) with
    | some m => m
    | none =>
      match reports.find? (fun m => rowStands m.row) with
      | some m => m
      | none => reports.headD default

/-- Go's `carriedReport`: `m`'s report as the group's move carries it (`handoffOfRow`), none where `m`'s row does not
stand. -/
def carriedReport (m : MemberReport) : Handoff :=
  if !rowStands m.row then default else handoffOfRow m.row m.step.phase

/-- Go's `rejectionOf`: the reason of the first failed reviewer member's rejected round in `reports`, "" for none. -/
def rejectionOf (reports : List MemberReport) : String :=
  match reports.find? (fun m => m.reviewer && !m.passed) with
  | some m => m.reason
  | none => ""

/-- Go's `endGroupRuns` loop over `ms`, from the stepping, notice and run end `acc` holds. -/
def endGroupRunsLoop (t : Task) (carried : MemberReport) (target : Int64) :
    List MemberReport → Stepping × Notice × StepRecord → Stepping × Notice × StepRecord
  | [], acc => acc
  | m :: ms, (st, ended, worked) =>
    let ending := endingOf st.s (memberView t m.place) m.step.phase m.row m.entry
    let run := if st.s.generation != 0 && isStepPlace t target &&
        groupStart t == groupStart (memberView t target) then
      match st.s.openRuns.find? (fun r => r.generation == st.s.generation && namesRun ending.2 r) with
      | some r => { ending.2 with claim := r.claim, generation := r.generation }
      | none => ending.2
    else ending.2
    let told := if ms.isEmpty then st else tellEnded st ending.1
    let ended := if ms.isEmpty then ending.1 else ended
    if m.place == carried.place then endGroupRunsLoop t carried target ms (told, ended, run)
    else
      let run := if m.passed then { run with result := ResultPassed }
        else { run with result := ResultFailed, returnedTo := target }
      endGroupRunsLoop t carried target ms
        ((emit told { (default : Effect) with kind := EffectEndStep, step := run }).2, ended, worked)

/-- Go's `endGroupRuns`: the owner is told each member's step finished, in place order, and each member's run but the
carried one's ends, passed, or failed returning to `target` where it failed. The end of the carried member's run is the
move's own (`worked`), and so is the notice of the group's last member (`ended`), which the move tells after the start
it makes, as any move tells the step it ended. -/
def endGroupRuns (st : Stepping) (t : Task) (reports : List MemberReport) (carried : MemberReport) (target : Int64) :
    Stepping × Notice × StepRecord :=
  endGroupRunsLoop t carried target reports (st, default, default)

/-- Go's `returnGroup` loop: the earliest step the failed members of `reports` return the task to, the step the group
keeps for the failures of its members that are no reviewers (`groupReturnTo`) where it keeps one, and `fallback` for
every other; 0 where none failed. -/
def groupReturnTarget (t : Task) (fallback : Int64) (reports : List MemberReport) : Int64 :=
  reports.foldl (fun earliest m =>
    if m.passed then earliest
    else
      let named := if !m.reviewer && t.groupReturnTo > 0 then t.groupReturnTo else fallback
      if earliest == 0 || named < earliest then named else earliest) 0

/-- Go's `holdAttestedAt` (`attest.go`): `returnAttestedAt` short of its returns: where the step of the task at `ti` at
`place` failed inputs it attests (of its run's entry), the task waits for attestation and each failed input's head is
told; whether it did, those inputs, the step's row, and the stepping. -/
def holdAttestedAt (st : Stepping) (ti : Nat) (place : Int64) : Bool × List String × Row × Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t place).length == 0 then
    return (false, [], default, st)
  let role := (stepAt t place).1.role
  let row := rowAt st.s.rows t.id place role
  let (entry, _) := entryRun st.s.runs t.id place role
  let failed := failedInputs st.s t place entry.entry
  if failed.length == 0 then
    return (false, [], default, st)
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id place
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  return (true, failed, row, st)

/-- One input a group's failed member failed: the member's place, the input, and the member's row. -/
structure GroupFailure where
  place : Int64
  input : String
  row : Row
  deriving Inhabited

/-- Go's `returnGroupAttested` loop over the members: each failed member that failed inputs it attests holds the task
(`holdAttestedAt`), from the stepping `acc` holds; whether any did, and each input any of them failed, once, with the
first member that failed it. -/
def holdMembersAttested (ti : Nat) : List MemberReport → Stepping × Bool × List GroupFailure →
    Stepping × Bool × List GroupFailure
  | [], acc => acc
  | m :: ms, (st, held, failures) =>
    if !m.passed then
      let h := holdAttestedAt st ti m.place
      let failures := h.2.1.foldl (fun fs id =>
        if fs.any (·.input == id) then fs else fs ++ [{ place := m.place, input := id, row := h.2.2.1 }]) failures
      holdMembersAttested ti ms (h.2.2.2, held || h.1, failures)
    else holdMembersAttested ti ms (st, held, failures)

/-- Go's `returnFailedInput` (`attest.go`): return the failed input where it can go back, or
record its wait while a task verifies. -/
def returnFailedInput (st : Stepping) (task : String) (f : GroupFailure) (carried : Handoff) : Stepping :=
  let ii := (taskIndex st.s.tasks f.input).1
  let input := st.s.tasks.getD ii default
  let at_ := lastImplementation input
  let why : FailedInput := { (default : FailedInput) with
    task := task, place := f.place, input := f.input, head := input.passedHead, reviewHead := f.row.decision.head,
    reviewBody := f.row.decision.body }
  if !revocable input || at_ == 0 then st
  else if aTaskVerifies st.s.tasks then waitVerifying st ii
  else returnInput st f.input at_ why carried

/-- Go's `returnGroupAttested` loop over the members once the task is held: each member's run ends, passed, or failed
returning nowhere. -/
def endMembersHeld (t : Task) : List MemberReport → Stepping → Stepping
  | [], st => st
  | m :: ms, st =>
    let run := (endingOf st.s (memberView t m.place) m.step.phase m.row m.entry).2
    let run := { run with result := if m.passed then ResultPassed else ResultFailed }
    endMembersHeld t ms (emit st { (default : Effect) with kind := EffectEndStep, step := run }).2

/-- Go's `returnGroupAttested`: the attestation gate of the group's return, on an attesting plan whose task at `ti`
implements nothing: each failed member that failed inputs it attests, read at its own place, holds the task for
attestation (`holdAttestedAt`), and each input any of them failed returns once, the first member that failed it naming
why, carrying every member's report (R25); where any held, the group's reports are released and each member's run
ends, passed or failed returning nowhere; `true` where it holds the task. Where none held, the stepping is the
input's. -/
def returnGroupAttested (st : Stepping) (ti : Nat) (reports : List MemberReport) : Bool × Stepping :=
  if !st.s.attests || implements (st.s.tasks.getD ti default) then (false, st)
  else
    let r := holdMembersAttested ti reports (st, false, [])
    if !r.2.1 then (false, st)
    else
      let task := (st.s.tasks.getD ti default).id
      let carried := carriedReport (carriedOf reports true)
      let returned := r.2.2.foldl (fun acc f => returnFailedInput acc task f carried)
        { r.1 with carry := groupReportsOf reports }
      let returned := { returned with carry := [] }
      let t := returned.s.tasks.getD ti default
      -- A taken member's old wait must not revive beside a returned owe when the report marks clear.
      -- Go: `core/workflow/group.go:964–973`.
      let returned := mootAgentWaits returned (fun w =>
        w.task == t.id && w.generation == returned.s.generation && tookReport t w.place &&
          returned.s.owed.any (fun o => o.task == w.task && o.place == w.place)) Core.EntrySuperseded
      let t := { t with groupTaken := [], groupReturnTo := 0 }
      (true, endMembersHeld t reports { returned with s.tasks := putTask returned.s.tasks ti t })

/-- Go's `failedOwn`: the member whose run's end a group's return makes its own (`endGroupRuns`), which the return
ends failed: `carried` where it failed, else the first member that failed. The report the return carries may be of a
member that passed, where no failed member's row stands (`carriedOf`); that member's run still ends passed. -/
def failedOwn (reports : List MemberReport) (carried : MemberReport) : MemberReport :=
  if !carried.passed then carried
  else match reports.find? (fun m => !m.passed) with
    | some m => m
    | none => carried

def tellGroupFailureOnMain (st : Stepping) (t : Task) (m : MemberReport) : Stepping :=
  let key := s!"{st.s.issue}:{st.s.generation}:{t.id}:group:{m.place}:{m.entry.entry}:{t.joinAttempt}:{m.head}"
  let told : Told := { kind := ToldFailureOnMain, key := key }
  if st.s.told.contains told then st else
  let st := { st with s.told := putTold st.s.told told }
  let claim := if m.entry.claim != "" then m.entry.claim else m.step.claim
  if claim != "" && isIssueKey st.s.issue then
    let body := s!"The {m.step.role} step at place {m.place} of task {t.id} failed, but the work is already on main: " ++
      "the failure is main's. Nothing was sent back. Pass this step and tell the architect what fails on main."
    (emit st { (default : Effect) with
      kind := EffectRoleMessage, message := { «to» := claim, role := m.step.role, body } }).2
  else st

def tellGroupFailuresOnMain (st : Stepping) (t : Task) (reports : List MemberReport) : Stepping :=
  reports.foldl (fun st m => if m.passed then st else tellGroupFailureOnMain st t m) st

def mootFallbackReturnWaits (st : Stepping) (t : Task) : Stepping :=
  if !st.s.attests || implements t || st.s.agentWaiters.isEmpty || st.s.owed.isEmpty then st else
  let (head, ok) := stepAt t t.«at»
  if !ok then st else
  let idle := { t with groupTaken := [], wait := "" }
  let collides := fun w : AgentWaiter =>
    w.task == t.id && w.generation == st.s.generation && w.episode != 0 &&
      tookReport t w.place &&
      st.s.owed.any (fun o =>
        o.task == w.task && o.place == w.place &&
          (t.wait == WaitAttestation || o.place != t.«at» || o.role != head.role)) &&
      invalidAgentWaitAt st.s idle w == ""
  if st.s.agentWaiters.any collides then
    let entry := (entryRun st.s.runs t.id t.«at» head.role).1
    if (failedInputs st.s t t.«at» entry.entry).isEmpty then st
    else mootAgentWaits st collides Core.EntrySuperseded
  else st

/-- Go's `returnGroup`: the task at `ti` returns once, every member having reported on one head and at least one
failed, to the earliest step a failed member names, carrying every member's report; on an attesting plan, a failed
member that failed inputs it attests returns those inputs instead and the task is held for attestation
(`returnGroupAttested`). The return's own run end is a failed member's (`failedOwn`). -/
def returnGroup (st : Stepping) (ti : Nat) (reports : List MemberReport) : Stepping :=
  let t := st.s.tasks.getD ti default
  if onMain t then tellGroupFailuresOnMain st t reports else
  let held := returnGroupAttested st ti reports
  if held.1 then held.2 else
  let earliest := groupReturnTarget t (returnPlace (memberView t t.«at») 0) reports
  let carried := carriedOf reports true
  let handoff := carriedReport carried
  let reason := rejectionOf reports
  let ended := endGroupRuns st t reports (failedOwn reports carried) earliest
  let beforeClear := mootFallbackReturnWaits ended.1 t
  let st := { beforeClear with s.tasks := putTask beforeClear.s.tasks ti { t with groupTaken := [], groupReturnTo := 0 } }
  let st := returnWork { st with carry := groupReportsOf reports } ti earliest handoff reason ended.2.1 ended.2.2
  { st with carry := [] }

/-- Go's `passGroup`: the task at `ti` moves on once past its group's last member, every member having passed on one
head, carrying every member's report. -/
def passGroup (st : Stepping) (ti : Nat) (reports : List MemberReport) : Stepping :=
  let t := st.s.tasks.getD ti default
  let carried := carriedOf reports false
  let handoff := carriedReport carried
  let ended := endGroupRuns st t reports carried 0
  let last := reports.getLastD default
  let beforeClear := ended.1
  let beforeClear :=
    if beforeClear.s.attests && last.place < Int64.ofNat t.line.length &&
        !isStepPlace t (last.place + 1) && merges t &&
        beforeClear.s.owed.any (fun o =>
          o.task == t.id && o.place == last.place && o.role != last.step.role) then
      mootAgentWaits beforeClear (fun w =>
        w.task == t.id && w.generation == beforeClear.s.generation &&
        w.place == last.place && tookReport t w.place) Core.EntrySuperseded
    else beforeClear
  let t := { t with groupTaken := [], groupReturnTo := 0, «at» := last.place }
  let st := { beforeClear with s.tasks := putTask beforeClear.s.tasks ti t }
  let owed := st.effects.length
  let st := moveOn { st with carry := groupReportsOf reports } ti handoff ended.2.1 ended.2.2
  let st := if reports.any (fun m => m.step.phase == Accepting) then
    { st with effects := markAccepted st.effects owed t.id carried.place } else st
  { st with carry := [] }

/-- Go's `settleGroup`: the task at `ti`, which stands at a group, moves once every active member has reported
(`groupTaken`), and nothing moves before that, nor while its task waits (`wait` not "": the group's decision already
holds it, so no member starts and nothing moves again). -/
def settleGroup (st : Stepping) (ti : Nat) (inputWaiters : List AgentWaiter) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if t.state != TaskRunning || t.wait != "" || !grouped t || st.s.lingers then return st
  let members := groupOf t
  if members.any (fun p => !tookReport t p) then return startWaitingMembers st ti inputWaiters
  let reports := members.map (readMember st t)
  if reports.any (·.onItsWay) then return st
  let head := groupHead st.s t
  let stale := reports.filter fun m => head != "" && (m.head != head || m.invalidated)
  if !stale.isEmpty then return rerunMembers st ti reports stale head
  let earliest := unreadyEarlier st.s t head
  if earliest != 0 && !onMain t then return enterGroupAgain st ti earliest
  if reports.any (!·.passed) then return returnGroup st ti reports
  if earliest != 0 || reports.any (·.waiting) then return st
  return passGroup st ti reports

/-- Go's `reportMember`: the task a report scopes to and the place of the member of its group the report is of, 0 for
none. -/
def reportMember (s : State) (r : Report) : Nat × Int64 :=
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then (0, 0)
  else
    let t := s.tasks.getD ti default
    if t.state != TaskRunning || !grouped t then (ti, 0) else (ti, groupMember t r.role)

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
  st := { st with
    s.tasks := putTask st.s.tasks ti t
    s.runningAgents := (forgetRunningAgent st t.id).s.runningAgents }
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
    let (ended, worked) := moveEnding st.s t step.phase row entry
    st := acceptedMove step.phase t st.effects.length
      (moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                      verdict := row.verdict, summary := row.summary, body := row.report } ended worked)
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
  ok && t.state == TaskRunning && t.wait == "" && step.phase == Accepting && !grouped t &&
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

/-- Repeat the sign-off and attestation round until no effect, done task or verifying wait changes, at most
`fuel` times. The report path runs this only after it has cleared any member take. -/
def settleRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := attestRound st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else settleRounds fuel next

/-- A sign-off can change the head a dependent task reads, so the attestation pass runs after each round's
sign-offs, not before them. -/
def settleAttestations (st : Stepping) : Stepping :=
  settleRounds (st.s.tasks.length + 1) st

/-- Go's `afterMemberReport`: the task stands at its group's first active member again (`first`), the group takes the
report where it was one, and settles; then, with no group set, the attestations settle where the report reached a
settle (`GroupTake.settle`), whether or not the group decided. A failure of a member that is no reviewer keeps the step
it returns the task to where it is the earliest the group's taken failures name (`groupReturnTo`): the step it named,
or for one that named none the step such a failure returns to (`returnPlace`). -/
def afterMemberReport (st : Stepping) (ti : Nat) (first : Int64) (inputWaiters : List AgentWaiter) : Stepping :=
  let g := st.group.getD { place := 0 }
  let st := { st with group := none }
  let t := { st.s.tasks.getD ti default with «at» := first }
  let t := if g.reported then
      let t := { t with groupTaken := put t.groupTaken g.place compare }
      let step := stepAt t g.place
      if step.2 && g.failed && step.1.phase != Reviewing then
        let target := returnPlace t g.returnTo
        if t.groupReturnTo == 0 || target < t.groupReturnTo then { t with groupReturnTo := target } else t
      else t
    else t
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := if g.reported then settleGroup (forgetMember st t.id g.place) ti inputWaiters else st
  if g.settle then settleAttestations st else st

def retireHeldMemberRun (st : Stepping) (t : Task) (worked : StepRecord) : Stepping × StepRecord :=
  let over := fun r : OpenRun => r.generation == st.s.generation && r.task == t.id && r.place == t.«at»
  let matched := st.s.openRuns.foldl (fun found r => if over r then some r else found) none
  match matched with
  | none => (st, worked)
  | some r => ({ st with s.openRuns := st.s.openRuns.filter (fun r => !over r) },
      { worked with role := r.role, claim := r.claim, entry := r.entry, generation := r.generation })

/-- LEGION's rulings of 2026-12-18 16:29Z and 17:48Z (INFRA-3570): a held completion's pull request that can change no
more and does not hold its commit (closed without merging, or merged, into any branch, at another head) ends the hold
of the task at `ti` as the refusal the completion would have had then (`reason`, the words of that refusal). The
task, its wait cleared and its pass count raised, enters its place again moved back, carrying no report, since the
refusal is of the one it held, so the implementer's start is owed again with `reason`, and the held run `worked` ends
failed, returned to that place. -/
def endHold (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let ended : Effect := { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := t.«at» } }
  if st.group.isSome then
    -- A member that waits again still stands at its place, so a later settle cannot identify the old run.
    -- A promoted run may be recorded without raising an entry. Read its identity from the open run.
    -- Go: `core/workflow/held.go:114–124`.
    let (st, last) := retireHeldMemberRun st t ended.step
    return enterMember (emit st { ended with step := last }).2 t t.«at» true default reason default false default
  let t := { t with wait := "", pass := t.pass + 1 }
  let mut st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true default reason default
  return (emit st ended).2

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

/-- Go's test at the head of `pullRequestEvent` (`held.go`): the event is of the own pull request of a running task that
stands at a group. -/
def groupEvent (s : State) (p : PullRequestEvent) : Bool :=
  (taskIndex s.tasks p.task).2 && p.own &&
    (s.tasks.getD (taskIndex s.tasks p.task).1 default).state == TaskRunning &&
    grouped (s.tasks.getD (taskIndex s.tasks p.task).1 default)

def releaseImplementation (st : Stepping) (ti : Nat) (tells : Bool) : Stepping := Id.run do
  let s := st.s
  let t := s.tasks.getD ti default
  let row := stepRow s t
  if row.commit == "" && row.record == "" then
    return st
  let pr := s.pullRequest
  let mut st := st
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers && !stepsPassed t then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
        let carried : Handoff :=
          { word, version := row.version, role := row.role, session := row.session, head := row.commit,
            verdict := row.verdict, summary := row.summary, body := row.report }
        st := applyOnMain st st.«at» ti carried ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := st.«at» }
      let (entry, _) := entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role
      let (ended, worked) := endingOf s t Implementing row entry
      let carried : Handoff :=
        { word, version := row.version, role := row.role, session := row.session, head := row.commit,
          verdict := row.verdict, summary := row.summary, body := row.report }
      st := moveOn st ti carried ended worked
  else if tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return st

/-- Release the held implementations in group order. A completion's group take already settles the group,
so do not visit any more members after it. Otherwise settle once after the last member. -/
def releaseGroupMembers (t : Task) (ti : Nat) (tells : Bool) (inputWaiters : List AgentWaiter) :
    List Int64 → Stepping → Stepping
  | [], st => settleGroup st ti inputWaiters
  | place :: places, st =>
    let step := (stepAt t place).1
    let row := rowAt st.s.rows t.id place step.role
    if step.phase == Implementing && !tookReport t place && row.completed != 0 then
      let member := { st with
        s.tasks := putTask st.s.tasks ti (memberView (st.s.tasks.getD ti default) place)
        group := some { place } }
      let released := releaseImplementation member ti tells
      let restored := afterMemberReport released ti t.«at» inputWaiters
      if (released.group.getD { place := 0 }).reported then restored
      else releaseGroupMembers t ti tells inputWaiters places restored
    else releaseGroupMembers t ti tells inputWaiters places st

def releaseGroupImplementation (st : Stepping) (ti : Nat) (tells : Bool) (inputWaiters : List AgentWaiter) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.wait == "" then releaseGroupMembers t ti tells inputWaiters (groupOf t) st
  else settleGroup st ti inputWaiters

def pullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if groupEvent s p then
    let st : Stepping := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» }
    return (if !s.lingers then releaseGroupImplementation st (taskIndex s.tasks p.task).1 p.tells s.agentWaiters
      else st).out
  if !p.own then
    return (s, [])
  let st : Stepping := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if t.state != TaskRunning then
    return (st.s, [])
  return (releaseImplementation st ti p.tells).out

/-- A valid owned wait prevents another start of its task and place (Go's `heldStartAt`, `step.go`). -/
def heldStartAt (s : State) (id : String) (place : Int64) : Bool :=
  s.agentWaiters.any (fun w => w.task == id && w.place == place && invalidAgentWait s w == "")

/-- The task `id` runs at `place` and waits for nothing: the one case where a report behind its role's entry sends
that entry again (LEGION, 2026-12-16 16:31Z, on INFRA-6532's finding that the re-owe reached a task waiting for its
agent while another task held it). A task in any wait — for its agent, its children, an attestation or a join — gets
the refusal alone, and the release of its wait owes a fresh entry. A group's first member whose start waits in the
agent queue is in a wait although its task waits for nothing (`waitMember`): a valid held start of the task at
`place` counts as a wait (Go's `runsFreeAt`, `step.go`). -/
def runsFreeAt (s : State) (id : String) (place : Int64) : Bool :=
  (taskIndex s.tasks id).2 && (s.tasks.getD (taskIndex s.tasks id).1 default).state == TaskRunning &&
    (s.tasks.getD (taskIndex s.tasks id).1 default).wait == "" &&
    (s.tasks.getD (taskIndex s.tasks id).1 default).«at» == place &&
    !heldStartAt s id place

/-- Go's `workerRunsFreeAt` (`requests.go`): a historical run alone does not reserve a later group member's place. -/
def workerRunsFreeAt (s : State) (id : String) (place : Int64) : Bool :=
  let (i, ok) := taskIndex s.tasks id
  let t := s.tasks.getD i default
  ok && t.state == TaskRunning && t.wait == "" && (!tookReport t place || !grouped t) &&
    (t.«at» == place || memberStanding t place &&
      (s.openRuns.any (fun r => r.task == id && r.place == place && r.generation == s.generation) ||
        s.runningAgentsKnown && s.runningAgents.any (fun o =>
          o.task == id && o.place == place && !o.childrenHeld && o.claimAgent != ""))) && !heldStartAt s id place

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
    (activePlace t t.id place && (!(stepAt t place).2 || (runsStep s t place (stepAt t place).1 &&
      !s.agentWaiters.any (fun w => w.task == t.id && w.place == place && invalidAgentWait s w == ""))) &&
      (!(reportedRun s r).2 || (reportedRun s r).1.role != r.role ||
        activePlace t (reportedRun s r).1.task (reportedRun s r).1.place))

/-- The report would write the row of an acceptance (INFRA-3570 S4, the acceptance report guard): the place of the
row it resolved (`row`: the reporting task's, or, through the role's highest-entry run, another task's) is an
Accepting step on that task's line. Only the owner's sign-off completes an acceptance's row, so a worker's report to
it is refused, whatever its role, active or not. The row of the reporting task reads that task; only the fallback
reads the other task by its id (Go's `report`, `core/workflow/step.go`). -/
def writesAcceptance (s : State) (t : Task) (row : Row) : Bool :=
  let u := if row.task == t.id then t else (taskOf s.tasks row.task).1
  let (step, ok) := stepAt u row.place
  ok && step.phase == Accepting

/-- Go's `reportOn` (`step.go`): a member's report runs on its own place under `st0.group`, whose moves the group
takes. It tests no key Applied holds and no write of the route: the runner's contracts make
both unreachable (LEGION, 2026-12-18 23:12Z, INFRA-6532 (a) and (b)), all cited at 0d2156a2.

- The key: the report's `key` is the runner's event key (`ReportOf(key, fact)`, `corerun/workflowcore/report.go:16-17`,
  called with the apply's key at `completion.go:41`). The runner answers a key an earlier apply spent with that apply's
  stored result, `Repeat`, before it loads or steps anything (`corerun/apply.go:198-206`), and a report spends its key
  exactly where the step added it to `applied` (`Spent`, `workflowcore.go:198-212`). The loader leaves `applied` empty
  (`load.go:34-37`). So no step meets a key `applied` holds, and the retry against `applied` (`step.go:81-86`) is gone.
- The write: `ReportOf` sets `Write` to `WriteWritten` or leaves it `WriteNone` (`report.go:22-24`), so the
  refusals of `key_reused` and `failed` (`step.go:87-92`) are gone with those values, and with them every read of
  `Write`: the copy's `Report` holds no such field (`Types.lean`). -/
def reportOn (st0 : Stepping) (r : Report) : Stepping := Id.run do
  let s := st0.s
  let «at» := st0.«at»
  let mut st := st0
  if r.returnTo < 0 then
    return fin st (refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo))
  if r.serving == 0 then
    let (ti, found) := taskIndex s.tasks r.task
    if found then
      return fin st (servesNoRun st (s.tasks.getD ti default) r)
  else if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return fin st (refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported))
  if r.role == Architect then
    return fin st (refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue))
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return fin st (refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue))
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return fin st (refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue))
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
    return fin st (refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker))
  -- LEGION 2026-12-19 04:37:14Z (#10082 design row 3): a report read against a run whose entry is below a start the
  -- core owes the task at that place and role is of a superseded run (the owed start's run the record does not hold,
  -- its role or model gone): refused, unspent, as main, whose stop ends that run, never takes it.
  let superseding := supersedingEntry s.owed t.id place r.role entry.entry
  if superseding > entry.entry then
    return fin st (refuse st 409 "HANDOFF_RUN_SUPERSEDED" (runSupersededWords s.issue r.role stands entry.entry superseding))
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s stands r.role then
      return fin st (refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue))
    else if r.entry > entry.entry then
      return fin st (refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry))
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      let (step, _) := stepAt t entry.place
      let owed : Owe := { (default : Owe) with
        claim := r.claim, role := entry.role, task := entry.task, place := entry.place, phase := step.phase,
        entry := entry.entry, movedBack := entry.movedBack }
      if runsFreeAt s entry.task entry.place && (st.group.isNone || r.claim != "" && s.runningAgentsKnown &&
          !(s.agentWaiters.any (fun w => w.task == entry.task && w.place == entry.place &&
            w.generation == s.generation && w.episode != 0)) &&
          s.runningAgents.any (fun a => a.task == t.id && a.place == entry.place && !a.childrenHeld &&
            a.claimAgent != "") && !memberBusy s t step r.claim) then
        if owes s.owed r.claim entry then
          st := (emit st { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
        else
          st := owe st EffectOweEntry owed
      return fin st (refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause))
  let reported := reportedPhase s r stands
  -- Rule 9a: phase alone would also read as current a report of another place of `t` whose phase is `t`'s, or one
  -- another task running `r.role` makes current, so past this rule a report of `t`'s phase is of `t`'s active place and
  -- of `t`'s own current run there.
  if reported == stands && !reportPlaced s t place r then
    return fin st (refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands))
  let current := reported == stands
  if !current && !leftItsPhase s t row entry r then
    return fin st (refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue))
  if writesAcceptance s t row then
    return fin st (refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue))
  if s.lingers then
    return fin st (refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue))
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return fin st (refuseSpent st r "RETURN_REFUSED" words)
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return fin st (refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words)
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
  if code != "" then
    return fin st (refuse st 409 code words)
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if takes && r.body == "" then
    return fin st (refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word))
  if !takes && r.body != "" then
    return fin st (refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue))
  let endsRetro := current && stands == Retro
  if endsRetro && r.rating == 0 && r.mustRate then
    return fin st (refuse st 400 "PLAN_RATING_REQUIRED" (ratingRequiredWords (completionOfWords reported s.issue)))
  if !endsRetro && r.rating != 0 then
    return fin st (refuse st 400 "PLAN_RATING_UNEXPECTED" (ratingUnexpectedWords (completionOfWords reported s.issue)))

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
    return if st0.group.isSome then settleOwed st else settleStep st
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
    return if st0.group.isSome then settleOwed st else settleStep st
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
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return if st0.group.isSome then settleOwed st else settleStep st
where
  /-- A refusal's state and effects on `st`, whose group, unreported, stays. -/
  fin (st : Stepping) (out : State × List Effect) : Stepping := { st with s := out.1, effects := out.2 }
  settleStep (st : Stepping) : Stepping := settleAttestations st
  /-- Go's `settleReport` under a member's report: the group's take owes the settle (`GroupTake.settle`), which
  `afterMemberReport` runs once the group is cleared. Go reads `st.group` at the settle; `reportOn` sets no group and
  clears none, so it is the group `reportOn` starts with (`st0.group`), and the settle of a report of no member is
  `settleStep`. -/
  settleOwed (st : Stepping) : Stepping := { st with group := st.group.map ({ · with settle := true }) }

def lateMemberReview (s : State) (t : Task) (m : Int64) (r : Report) : Bool :=
  r.role == Reviewer && decide (t.«at» ≤ m) &&
    lateReviewReport s (memberView t m) (rowAt s.rows t.id m r.role) (entryRun s.runs t.id m r.role).1 r

/-- The rejection already moved the inputs, but the reviewer's run can still supply its report. -/
def lateMember (st : Stepping) (r : Report) (ti : Nat) : State × List Effect :=
  if decide (r.returnTo < 0) || r.serving == 0 || r.serving != st.s.generation || r.generation != st.s.generation then
    (reportOn st r).out
  else
    let t := st.s.tasks.getD ti default
    let m := groupMember t r.role
    if lateMemberReview st.s t m r then
      let member := { st with s.tasks := putTask st.s.tasks ti (memberView t m), group := some { place := m } }
      (afterMemberReport (reportOn member r) ti t.«at» st.s.agentWaiters).out
    else
      refuse st 409 "HANDOFF_NO_RUN" (lateMemberRefusedWords st.s.issue t.id r.role)

/-- Go's `report` (`step.go`): a report of a member of a group (`reportMember`) is read at the member's own place
(`memberView`), under the group's take (`Stepping.group`), and the group takes what it came to (`afterMemberReport`),
while the member stands (`memberStanding`). While the task waits, `lateMember` reads a late review at its member's place
and otherwise refuses a report that serves no current run. -/
def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect :=
  let m := reportMember s r
  if m.2 == 0 then (reportOn { s, effects := [], «at» } r).out
  else if !memberStanding (s.tasks.getD m.1 default) m.2 then lateMember { s, effects := [], «at» } r m.1
  else
    let t := s.tasks.getD m.1 default
    let view : State := { s with tasks := putTask s.tasks m.1 (memberView t m.2) }
    (afterMemberReport (reportOn { s := view, effects := [], «at», group := some { place := m.2 } } r)
      m.1 t.«at» s.agentWaiters).out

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
    if memberStanding t w.place then
      st := startMemberWait st ti i
      continue
    let step := (stepAt t t.«at»).1
    let close : Core.Close := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
                                outcome := Core.Started }
    st := (emit st { (default : Effect) with kind := EffectClose, close }).2
    st := removeAgentWait st i
    let t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (holds, st') := holdsStart st t w.start.movedBack w.start.report w.start.reason default
    st := st'
    if holds then
      st := rememberHeldRetroAgent st t.id
      continue
    let t := st.s.tasks.getD ti default
    st := enterReady { st with carry := w.start.groupReports } t step w.claim w.start.movedBack w.start.report
      w.start.reason default true w.start.failed w.start.fresh
    st := { st with carry := [] }
  return (st.s, st.effects)

/-- Go's `awaitAgent` (`agent_wait.go`), the core's answer to a start the engine hands it (its `Start`
door), free or busy. The start's task runs at its place without waiting for its join, and the step there is
the start's Role, Phase and Claim. Where a valid core-owned wait of that task, place and Generation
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
      claimOf s t start.place != start.claim || t.wait == WaitJoin then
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
  if grouped t then
    return (handGroup st ti start).out
  if !startBusy s t step start.claim then
    if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
      return (s, [])
    st := enterReady { st with carry := start.groupReports } t step start.claim start.movedBack start.report
      start.reason default true start.failed start.fresh
    st := clearOwedHandOffWait { st with carry := [] } ti 0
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

/-- Go's `backwardPlace`: the one place of `t`'s line before the place it stands at that runs as `to`, 0 for none:
none where `t` stands at no place of `stands`, none where no earlier place runs as `to`, and none where more than one
does, whose two nearest, the lower first, it answers where `to` is step. -/
def backwardPlace (t : Task) (stands to : Phase) : Int64 × List Int64 :=
  if !(stepAt t t.«at»).2 || (stepAt t t.«at»).1.phase != stands then (0, [])
  else
    let found := earlierFrom t.«at» to t.line 1
    if found.length == 1 then (found.headD 0, [])
    else if found.length >= 2 && to == StepPhase then (0, found.drop (found.length - 2))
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
  let sameGroup := isStepPlace t t.«at» && isStepPlace t target && groupStart t == groupStart (memberView t target)
  t := { t with wait := "", «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  let named := if sameGroup && grouped t && st.s.generation != 0 then
      st.s.openRuns.find? fun r => r.generation == st.s.generation && r.claim == worked.claim && namesRun worked r
    else none
  if let some r := named then
    st := (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with generation := r.generation } }).2
  st := enter st t true default reason ended
  if named.isNone then
    st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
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
          (stepWord (stepAt t (two.getLastD 0)).1) stands (theRoles roles) }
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
    let st := forgetRunningAgent { s, effects := [], «at» } t.id
    let st := Workflow.awaitChildren st ti t false default reason
      { (default : Notice) with phase := step.phase, role := step.role, why := reason }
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
  else if !runsFreeAt s t.id t.«at» then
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
          !workerRunsFreeAt s run.task run.place || owes s.owed w.claim run || !(stepAt t run.place).2 ||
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
    let t := { t with state := TaskRunning, wait := "", retroHeldMovedBack := false }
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
decisions of 2026-12-17 06:33Z for a passed task and 08:05Z at the merge's gate). While a task verifies
the pass holds such a task instead (`returnLacking`). -/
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

/-- Go's `returnLacking`, the settle's last pass: each task of the state the pass begins with (`s0`) that the pass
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

/-- Go's `settle` (`settle.go`): where no task verifies, the end of each wait for a verifying (`releaseVerifying`)
first, then the attestation settle, whose rounds begin with the owner's sign-offs, then the run end, the release, the
carried joins and the return of the tasks a read cannot serve. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying st)) none)))
  (st.s, st.effects)

/-- Go's `settleStart` (`settle.go`): the run end alone, before a start runs `starting` again. -/
def settleStart (s : State) (at_ : Core.Time) (starting : StartPlace) : State × List Effect :=
  let st := endOverRuns { s, effects := [], «at» := at_ } (some starting)
  (st.s, st.effects)

/-- The active owner member of a joined task, zero if none is eligible. -/
def joinedAcceptance (t : Task) : Int64 :=
  if t.state != TaskRunning || (t.wait != "" && t.wait != WaitJoin) then 0
  else ((groupOf t).find? fun p => (stepAt t p).1.phase == Accepting).getD 0

def acceptingTask (s : State) (t : Task) : Bool :=
  if grouped t then joinedAcceptance t != 0 else taskStandingOf s t == Accepting

/-- The indices of the tasks at an acceptance, including active members of a group, in task order. -/
def acceptingTasks (s : State) : List Nat :=
  (List.range s.tasks.length).filter fun i => acceptingTask s (s.tasks.getD i default)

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
    else if !acceptingTask s (s.tasks.getD (taskIndex s.tasks task).1 default) then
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

/-- The direct sign-off re-reads the group after marking the acceptance taken. Only stale members and the
companion failures returned with them rerun (`core/workflow/signoff.go:23–39`,
`core/workflow/group.go:146–160,658–686,760–795`). -/
def signOffRerunMember (s : State) (at_ : Core.Time) (i : Nat) (t : Task) (p : Int64) : Bool :=
  let q := joinedAcceptance t
  let head := groupHead s t
  let row := rowAt s.rows t.id q (stepAt t q).1.role
  let signed := if row.completed == 0 || row.commit != head then { row with completed := at_, commit := head } else row
  let u := { t with groupTaken := put t.groupTaken q compare }
  let before : Stepping := {
    s := { s with tasks := putTask s.tasks i u, rows := putRow s.rows signed }
    effects := [], «at» := at_ }
  let pre := forgetMember before u.id q
  let members := groupOf u
  let reports := members.map (readMember pre u)
  let wanted := groupHead pre.s u
  let stale := reports.filter fun m => wanted != "" && (m.head != wanted || m.invalidated)
  t.state == TaskRunning && t.wait == "" && grouped t && !s.lingers && q != 0 &&
    members.all (tookReport u) && !(reports.any (·.onItsWay)) && !stale.isEmpty &&
    (rerunsOf reports stale "" "").any (·.1.place == p)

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
    if grouped t then
      let place := joinedAcceptance t
      let head := groupHead s t
      let row := rowAt s.rows t.id place (stepAt t place).1.role
      let row := if row.completed == 0 || row.commit != head then { row with completed := at_, commit := head } else row
      let st := afterMemberReport
        { s := { s with rows := putRow s.rows row }, effects := [], «at» := at_,
          group := some { place, reported := true, settle := true } }
        j.2.2 t.«at» s.agentWaiters
      (st.s, st.effects)
    else
      let st := settleAttestations
        { s := { s with rows := putRow s.rows (signedOffRow s t at_) }, effects := [], «at» := at_ }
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
  else if e.kind == EventSignOff then signOff s e.«at» e.signOffTask
  else if e.kind == EventBackward then backward s e.«at» e.backward
  else if e.kind == EventRetry then retry s e.«at» e.retry
  else if e.kind == EventWorkerLost then workerLost s e.«at» e.workerLost
  else (s, [])

end Workflow
