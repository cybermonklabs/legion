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
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  st := returnInputs st failed { (default : FailedInput) with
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

/-- A task the verifying guard holds where it would move: one that passed, or that runs and waits for its attestation
(Go's `waitVerifying` condition). -/
def holdable (t : Task) : Bool := t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation

/-- Go's `waitVerifying` (`attest.go`): the task at `ti`, where it passed or runs waiting for its attestation, waits for
the verifying that holds its rejoin or its return (`WaitVerifying`), so its next move, the end of that verifying, is
read from the task. Any other task keeps its wait. The settle that finds no task verifying ends the wait
(`releaseVerifying`; LEGION's rule and ruling (a), INFRA-3570). -/
def waitVerifying (st : Stepping) (ti : Nat) : Stepping :=
  if (!holdable (st.s.tasks.getD ti default) || (st.s.tasks.getD ti default).wait == WaitVerifying) = true
  then st
  else { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitVerifying } }

/-- The wait for a verifying is the stepping as it was, or, where the task at `ti` is holdable, the stepping with that
task waiting for the verifying and nothing else written. -/
theorem waitVerifying_cases (st : Stepping) (ti : Nat) :
    waitVerifying st ti = st ∨ holdable (st.s.tasks.getD ti default) = true ∧
      waitVerifying st ti =
        { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitVerifying } } := by
  by_cases hc : (!holdable (st.s.tasks.getD ti default) || (st.s.tasks.getD ti default).wait == WaitVerifying) = true
  · left
    unfold waitVerifying
    rw [if_pos hc]
  · right
    refine ⟨?_, ?_⟩
    · cases h : holdable (st.s.tasks.getD ti default)
      · exact absurd (by rw [h]; rfl) hc
      · rfl
    unfold waitVerifying
    rw [if_neg hc]

/-- The wait for a verifying leaves each task as it was but the holdable task at `ti`, which waits for the verifying. -/
theorem waitVerifying_getD (st : Stepping) (ti j : Nat) :
    (waitVerifying st ti).s.tasks.getD j default = st.s.tasks.getD j default ∨
      j = ti ∧ j < st.s.tasks.length ∧ holdable (st.s.tasks.getD j default) = true ∧
        (waitVerifying st ti).s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying } := by
  rcases waitVerifying_cases st ti with h | ⟨hp, h⟩
  · rw [h]
    exact Or.inl rfl
  · rw [h]
    by_cases hj : j = ti
    · rw [hj]
      by_cases hl : ti < st.s.tasks.length
      · exact Or.inr ⟨rfl, hl, hp, by simp [putTask, List.getD_eq_getElem?_getD, hl]⟩
      · left
        show (putTask st.s.tasks ti _).getD ti default = _
        rw [putTask, List.set_eq_of_length_le (Nat.le_of_not_lt hl)]
    · left
      show (putTask st.s.tasks ti _).getD j default = _
      simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]

/-- A list whose tasks at each index keep their id and state keeps the ids and the states. -/
theorem map_id_state_of_getD {a b : List Task} (hlen : b.length = a.length)
    (h : ∀ k, k < a.length → (b.getD k default).id = (a.getD k default).id ∧
      (b.getD k default).state = (a.getD k default).state) :
    b.map (·.id) = a.map (·.id) ∧ b.map (·.state) = a.map (·.state) := by
  refine ⟨?_, ?_⟩
  · apply List.ext_getElem (by simp [hlen])
    intro k h1 h2
    have hk : k < a.length := by simpa using h2
    have hk' : k < b.length := by rw [hlen]; exact hk
    have := (h k hk).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, List.getElem?_eq_getElem hk',
      Option.getD_some] at this
    simpa using this
  · apply List.ext_getElem (by simp [hlen])
    intro k h1 h2
    have hk : k < a.length := by simpa using h2
    have hk' : k < b.length := by rw [hlen]; exact hk
    have := (h k hk).2
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, List.getElem?_eq_getElem hk',
      Option.getD_some] at this
    simpa using this

/-- The wait for a verifying keeps the length of the list, and each task's id and state. -/
theorem waitVerifying_tasks (st : Stepping) (ti : Nat) :
    (waitVerifying st ti).s.tasks.length = st.s.tasks.length ∧
      (waitVerifying st ti).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      (waitVerifying st ti).s.tasks.map (·.state) = st.s.tasks.map (·.state) := by
  have hlen : (waitVerifying st ti).s.tasks.length = st.s.tasks.length := by
    rcases waitVerifying_cases st ti with h | ⟨-, h⟩ <;> rw [h]
    simp [putTask]
  refine ⟨hlen, map_id_state_of_getD hlen fun k _ => ?_⟩
  rcases waitVerifying_getD st ti k with h | ⟨-, -, -, h⟩ <;> rw [h] <;> exact ⟨rfl, rfl⟩

/-- `aTaskVerifies` reads the tasks' states alone. -/
theorem aTaskVerifies_states (l : List Task) : aTaskVerifies l = (l.map (·.state)).any (· == TaskVerifying) := by
  simp [aTaskVerifies, List.any_map, Function.comp_def]

/-- A task verifies after the wait for a verifying exactly where one did before it. -/
theorem waitVerifying_aTaskVerifies (st : Stepping) (ti : Nat) :
    aTaskVerifies (waitVerifying st ti).s.tasks = aTaskVerifies st.s.tasks := by
  rw [aTaskVerifies_states, aTaskVerifies_states, (waitVerifying_tasks st ti).2.2]

/-- Where `st`'s task at `ti` is not holdable, or already waits for a verifying, the wait for a verifying is `st`. -/
theorem waitVerifying_of_not_holdable (st : Stepping) (ti : Nat)
    (h : holdable (st.s.tasks.getD ti default) = false ∨ (st.s.tasks.getD ti default).wait = WaitVerifying) :
    waitVerifying st ti = st := by
  have hc : (!holdable (st.s.tasks.getD ti default) ||
      (st.s.tasks.getD ti default).wait == WaitVerifying) = true := by
    rcases h with h | h
    · rw [h]; rfl
    · rw [h]; simp
  unfold waitVerifying
  rw [if_pos hc]

/-- A task as the wait for a verifying leaves it: waiting for the verifying where it is holdable, else as it was. -/
def verifyingHeld (T : Task) : Task := if holdable T = true then { T with wait := WaitVerifying } else T

/-- The task the wait for a verifying writes is the task it held (`verifyingHeld`). -/
theorem waitVerifying_getD_self (st : Stepping) (ti : Nat) (hl : ti < st.s.tasks.length) :
    (waitVerifying st ti).s.tasks.getD ti default = verifyingHeld (st.s.tasks.getD ti default) := by
  unfold verifyingHeld
  by_cases hp : holdable (st.s.tasks.getD ti default) = true
  · rw [if_pos hp]
    by_cases hw : (st.s.tasks.getD ti default).wait = WaitVerifying
    · rw [waitVerifying_of_not_holdable st ti (Or.inr hw)]
      generalize st.s.tasks.getD ti default = T at hw ⊢
      cases T
      dsimp only at hw
      subst hw
      rfl
    · have hc : ¬ (!holdable (st.s.tasks.getD ti default) ||
          (st.s.tasks.getD ti default).wait == WaitVerifying) = true := by
        rw [hp]
        simpa using hw
      unfold waitVerifying
      rw [if_neg hc]
      show (putTask st.s.tasks ti _).getD ti default = _
      simp [putTask, List.getD_eq_getElem?_getD, hl]
  · rw [if_neg hp, waitVerifying_of_not_holdable st ti (Or.inl (Bool.eq_false_iff.mpr hp))]

/-- A task held twice for a verifying is held once: from the task as it was or as held, the wait set again where it is
holdable is the held task. -/
theorem verifyingHeld_step {old T : Task} (h : old = T ∨ old = verifyingHeld T) (hh : holdable old = true) :
    { old with wait := WaitVerifying } = verifyingHeld T := by
  rcases h with rfl | rfl
  · unfold verifyingHeld
    rw [if_pos hh]
  · by_cases hT : holdable T = true
    · unfold verifyingHeld
      rw [if_pos hT]
    · unfold verifyingHeld at hh
      rw [if_neg hT] at hh
      exact absurd hh hT

/-- Go's `releaseVerifying` (`attest.go`), the first pass of a `Settle`: where no task verifies, each task that waits for
a verifying waits again as it did before the hold, a running task for its attestation and a passed one for nothing, so
the passes after it do what the verifying held back (LEGION's ruling (a), INFRA-3570). -/
def releaseVerifying (st : Stepping) : Stepping := Id.run do
  if aTaskVerifies st.s.tasks then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if t.wait != WaitVerifying then
      continue
    let t := { t with wait := if t.state == TaskRunning then WaitAttestation else "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return st

/-- A task as `releaseVerifying` leaves it: where it waits for a verifying, running and waiting for its attestation
again, or passed and waiting for nothing; else as it was. -/
def releasedTask (t : Task) : Task :=
  if (t.wait != WaitVerifying) = true then t
  else { t with wait := if (t.state == TaskRunning) = true then WaitAttestation else "" }

/-- The release after the tasks before `k`. -/
def releasedSoFar (C : Stepping) (k : Nat) : Stepping :=
  { C with s.tasks := (C.s.tasks.take k).map releasedTask ++ C.s.tasks.drop k }

theorem release_range_induct {β : Type} (n : Nat) (init : β) (f : Nat → β → Id (ForInStep β))
    (P : Nat → β → Prop) (h0 : P 0 init)
    (hs : ∀ k b, k < n → P k b → ∃ b', f k b = ForInStep.yield b' ∧ P (k + 1) b') :
    P n (forIn (List.range' 0 n) init f) := by
  suffices ∀ m k b, k + m = n → P k b → P n (forIn (List.range' k m) b f) from this n 0 init (by omega) h0
  intro m
  induction m with
  | zero => intro k b hk h; simp only [Nat.add_zero] at hk; subst hk; exact h
  | succ m ih =>
    intro k b hk h
    obtain ⟨b', hf, hP⟩ := hs k b (by omega) h
    rw [List.range'_succ, List.forIn_cons, hf]
    exact ih (k + 1) b' (by omega) hP

theorem releasedSoFar_getD (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (releasedSoFar C k).s.tasks.getD k default = C.s.tasks[k] := by
  have hlen : ((C.s.tasks.take k).map releasedTask).length = k := by simp [Nat.min_eq_left (Nat.le_of_lt hk)]
  simp only [releasedSoFar, List.getD_eq_getElem?_getD]
  rw [List.getElem?_append_right (by omega), hlen, Nat.sub_self, List.drop_eq_getElem_cons hk]
  rfl

theorem releasedSoFar_step (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (if (C.s.tasks[k].wait != WaitVerifying) = true then releasedSoFar C k
     else { releasedSoFar C k with s.tasks := putTask (releasedSoFar C k).s.tasks k ({ C.s.tasks[k] with
       wait := if (C.s.tasks[k].state == TaskRunning) = true then WaitAttestation else "" }) }) =
      releasedSoFar C (k + 1) := by
  have hlen : ((C.s.tasks.take k).map releasedTask).length = k := by simp [Nat.min_eq_left (Nat.le_of_lt hk)]
  have hT : (C.s.tasks.take (k + 1)).map releasedTask ++ C.s.tasks.drop (k + 1) =
      (C.s.tasks.take k).map releasedTask ++ releasedTask C.s.tasks[k] :: C.s.tasks.drop (k + 1) := by
    simp only [List.take_add_one, List.getElem?_eq_getElem hk, Option.toList_some, List.map_append, List.map_cons,
      List.map_nil, List.append_assoc, List.singleton_append]
  by_cases hw : (C.s.tasks[k].wait != WaitVerifying) = true
  · have hr : releasedTask C.s.tasks[k] = C.s.tasks[k] := by simp only [releasedTask, hw, ↓reduceIte]
    simp only [hw, ↓reduceIte]
    simp only [releasedSoFar]
    rw [hT, hr, ← List.drop_eq_getElem_cons hk]
  · have hr : releasedTask C.s.tasks[k] =
        { C.s.tasks[k] with wait := if (C.s.tasks[k].state == TaskRunning) = true then WaitAttestation else "" } := by
      simp only [releasedTask, hw, Bool.false_eq_true, ↓reduceIte]
    simp only [hw, Bool.false_eq_true, ↓reduceIte]
    simp only [releasedSoFar, putTask]
    rw [hT, hr, List.set_append_right _ _ (by omega), hlen, Nat.sub_self, List.drop_eq_getElem_cons hk]
    rfl

/-- The release in closed form: where a task verifies, nothing; else each task as `releasedTask` leaves it. -/
theorem releaseVerifying_eq (C : Stepping) :
    releaseVerifying C = if aTaskVerifies C.s.tasks = true then C
      else { C with s.tasks := C.s.tasks.map releasedTask } := by
  cases h : aTaskVerifies C.s.tasks
  · simp only [Bool.false_eq_true, ↓reduceIte]
    unfold releaseVerifying
    simp only [h, Bool.false_eq_true, ↓reduceIte, Std.Legacy.Range.forIn_eq_forIn_range', Id.run_bind,
      Id.run_pure]
    have hsize : [:C.s.tasks.length].size = C.s.tasks.length := by simp [Std.Legacy.Range.size]
    rw [hsize]
    generalize hres : (forIn (List.range' 0 C.s.tasks.length) C _ : Id Stepping) = res
    have hF : res = releasedSoFar C C.s.tasks.length := by
      rw [← hres]
      refine release_range_induct _ _ _ (fun k b => b = releasedSoFar C k) (by simp [releasedSoFar]) ?_
      intro k b hk hb
      subst hb
      refine ⟨releasedSoFar C (k + 1), ?_, rfl⟩
      rw [releasedSoFar_getD C k hk, ← releasedSoFar_step C k hk]
      by_cases hw : (C.s.tasks[k].wait != WaitVerifying) = true
      · simp only [hw, ↓reduceIte]
        rfl
      · simp only [hw, Bool.false_eq_true, ↓reduceIte]
        rfl
    rw [hF]
    simp only [releasedSoFar, List.take_length, List.drop_length, List.append_nil]
    try rfl
  · unfold releaseVerifying
    simp [h]

/-- `releasedTask` writes the wait alone. -/
theorem releasedTask_eq (t : Task) : ∃ w, releasedTask t = { t with wait := w } := by
  unfold releasedTask
  split
  · exact ⟨t.wait, rfl⟩
  · exact ⟨_, rfl⟩

/-- The release keeps each task's id. -/
theorem releaseVerifying_ids (C : Stepping) : (releaseVerifying C).s.tasks.map (·.id) = C.s.tasks.map (·.id) := by
  rw [releaseVerifying_eq]
  split
  · rfl
  · show (C.s.tasks.map releasedTask).map (·.id) = _
    rw [List.map_map]
    congr 1
    funext x
    obtain ⟨w, hw⟩ := releasedTask_eq x
    show (releasedTask x).id = x.id
    rw [hw]

/-- The release keeps each task's state. -/
theorem releaseVerifying_states (C : Stepping) :
    (releaseVerifying C).s.tasks.map (·.state) = C.s.tasks.map (·.state) := by
  rw [releaseVerifying_eq]
  split
  · rfl
  · show (C.s.tasks.map releasedTask).map (·.state) = _
    rw [List.map_map]
    congr 1
    funext x
    obtain ⟨w, hw⟩ := releasedTask_eq x
    show (releasedTask x).state = x.state
    rw [hw]

/-- Where no task waits for a verifying, the release is the stepping it reads. -/
theorem releaseVerifying_of_none (C : Stepping) (h : ∀ t ∈ C.s.tasks, t.wait ≠ WaitVerifying) :
    releaseVerifying C = C := by
  rw [releaseVerifying_eq]
  split
  · rfl
  · have hm : C.s.tasks.map releasedTask = C.s.tasks := by
      have hid : C.s.tasks.map releasedTask = C.s.tasks.map id :=
        List.map_congr_left fun t ht => by
          unfold releasedTask
          split
          · rfl
          · rename_i hc
            exact absurd (by simpa using h t ht) hc
      rw [hid, List.map_id]
    rw [hm]

/-- The release writes the tasks alone: every other field of the state, the effects and the time are as they were. -/
theorem releaseVerifying_fields (C : Stepping) :
    releaseVerifying C = { C with s.tasks := (releaseVerifying C).s.tasks } := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_issue (C : Stepping) : (releaseVerifying C).s.issue = C.s.issue := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_waiters (C : Stepping) :
    (releaseVerifying C).s.agentWaiters = C.s.agentWaiters := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_generation (C : Stepping) : (releaseVerifying C).s.generation = C.s.generation := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_openRuns (C : Stepping) : (releaseVerifying C).s.openRuns = C.s.openRuns := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_runs (C : Stepping) : (releaseVerifying C).s.runs = C.s.runs := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_owed (C : Stepping) : (releaseVerifying C).s.owed = C.s.owed := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_at (C : Stepping) : (releaseVerifying C).«at» = C.«at» := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_effects (C : Stepping) : (releaseVerifying C).effects = C.effects := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_agents (C : Stepping) :
    (releaseVerifying C).s.runningAgents = C.s.runningAgents := by
  rw [releaseVerifying_eq]
  split <;> rfl

theorem releaseVerifying_attests (C : Stepping) : (releaseVerifying C).s.attests = C.s.attests := by
  rw [releaseVerifying_eq]
  split <;> rfl

/-- Go's `rejoinAttester` (`attest.go`): the task at `ti`, which attests and implements nothing, goes back to its first
attesting step to read its inputs' corrected work: a pass is counted, the task's owed tasks are withdrawn, and the
step's start waits for the join of its needs at the next attempt. The rejoin enters that step, so it clears the step's
round as an entry does (`clearRejoinedRound`: as `enteredRow` does, and at the reviewer's step every linked pull
request's decision), but its row keeps of the report it held the completion's time and verdict, which the settle's
rejoin reads (`rejoinedRow`). So a decision recorded before the rejoin neither passes nor rejects the new join, and a
person's approval waits for a report given on it (LEGION 2026-12-19 11:30:16Z). While a task verifies (`aTaskVerifies`)
it rejoins nothing: the task stays where it stands, and a passed task or one that waits for its attestation records that
the verifying holds it (`waitVerifying`; LEGION's rule and ruling (a), INFRA-3570). It moves a task and calls into
`review.go`, so it stands here. -/
def rejoinAttester (st : Stepping) (ti : Nat) : Stepping := Id.run do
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
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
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
        (!joinedCurrent settled.tasks t || t.state == TaskPassed && ownEvidenceStale settled t) && t.«at» != 0 then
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
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t || ownEvidenceStale settled t) then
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

/-- A done attester is eligible for a rerun only in the workflow and before verification. -/
def rerunsDone (s : State) (t : Task) : Bool :=
  t.state == TaskDone && !implements t && (joinInputs s.tasks t).2 &&
    (stepAt t (firstAttesting t)).2 && ownEvidenceStale s t &&
    !s.outOfWorkflow && !aTaskVerifies s.tasks

def rerunStep (s0 : State) (st : Stepping) (t : Task) : Stepping :=
  if rerunsDone s0 t then rejoinAttester st (taskIndex st.s.tasks t.id).1 else st

/-- Rerun done attesters before the pass reads any merge gate. -/
def rerunDone (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else st.s.tasks.foldl (rerunStep st.s) st

def settlePassDone (st : Stepping) : Stepping := settlePass (rerunDone st)

/-- Go's loop in `settleAttestations`: the whole pass again until a pass changes nothing, at most `fuel` passes. A pass
changes nothing where it emits no effect, makes no task done and sets no task waiting for a verifying
(`verifyingWaits`): every other write of a pass comes with an effect it emits (`SettleFixpoint.settle_pass_quiet`). -/
def settleRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := settlePassDone st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else settleRounds fuel next

/-- Go's `settleAttestations`: the whole pass (`settlePassDone`) until a pass changes nothing, bounded by the task
count. A task the pass's own moves made finishable, rejoinable or releasable is settled in the same settle. One pass
more than the tasks suffices (`SettleFixpoint.settle_bound`), and the settle's result is a fixpoint of the pass
(`SettleFixpoint.settle_fixpoint`). -/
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

def pullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !p.own then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  -- A passed task whose own pull request merged to main stands as on main: its own pull request's event moves nothing
  -- (LEGION 2026-12-17 22:52Z, INFRA-3570: no step changes such a task except to close it).
  if onMain t && stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  -- LEGION 2026-12-18 16:29Z and 17:48Z: a pull request that can change no more holds no completion; one closed without
  -- merging, or merged at another head, ends the hold as the refusal the completion would have had then. LEGION
  -- 20:12Z: where the task's work is on main, it ends by applying the task's step as work on main. A task whose steps
  -- passed holds no completion to end (`standing` reads a passed task at its implementation step as implementing), so
  -- its settled pull request changes nothing more: ending its hold would owe its implementer's start again and leave
  -- it passed (Guarantee 1's Occupants and Carried, G1On10082's witness).
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers && !stepsPassed t then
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
  let current := reported == stands && (stands != StepPhase || runsAt s StepPhase r.role)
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

/-- Go's `returnsLacking`: the settle's last pass returns task `t` of `s`: the plan attests, the tree does not linger,
`t`'s own pull request did not merge to main (it would stand as on main, `standsOnMain`, or as merged at the merge's
gate, `mergeAttested`; a merge into another issue's branch is no merge of its work, spec v105), `t` passed, or merges
and waits for attestation at the merge's gate, which has not merged it, and `t` is in one of the pass's cases: its own
head's read stands and lacks an input (`readLacksInput`, LEGION's decisions of 2026-12-16 22:36Z and 22:53Z); or it
implements and cannot be read, no run of it at its place standing in the current generation (`unreadable`, LEGION's
decisions of 2026-12-17 06:33Z for a passed task and 08:05Z at the merge's gate). INFRA-3570. While a task verifies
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
which joins again such a task at its gate too). INFRA-3570. While a task verifies `rejoinAttester` holds such a task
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
attestation, records the verifying it waits for (`waitVerifying`; LEGION's rule and ruling (a), INFRA-3570). -/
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
first, then the attestation settle and the passes after it. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying st)) none)))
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
