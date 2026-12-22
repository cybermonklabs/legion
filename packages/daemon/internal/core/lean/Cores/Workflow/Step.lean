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
can differ until that run ends. A merge uses its own merger identity, not the implementer identity the
record reads for the retro beside the merge (`agent_wait.go:36–39` at `3e34672a`). -/
def startIdentity (s : State) (t : Task) (step : LineStep) (claim : String) : AgentIdentity :=
  let a := agentOfStep step claim
  if !s.runningAgentsKnown || step.phase == Merging then a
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

def auxiliaryRunOpen (s : State) (run : Run) : Bool :=
  s.openRuns.any (fun r => r.auxiliary && r.generation == s.generation && r.task == run.task &&
    r.place == run.place && r.role == run.role && r.claim == run.claim && r.entry == run.entry) ||
  s.owed.any (fun o => o.auxiliary && o.task == run.task && o.place == run.place &&
    o.role == run.role && o.claim == run.claim && o.entry == run.entry)

def auxiliaryAgentHeld (s : State) (identity : AgentIdentity) : Bool :=
  s.runs.any fun run =>
    let (step, found) := stepAt (taskOf s.tasks run.task).1 run.place
    run.auxiliaryRead.isSome && auxiliaryRunOpen s run && found && agentsMatch identity (agentOfStep step run.claim)

/-- Go's `takesMergeAtMove`: the task's own pull request merged to main and no link holds the close. -/
def takesMergeAtMove (s : State) (t : Task) : Bool :=
  onMainByOwnPullRequest t && !s.closeHeld

/-- A merge starts no merger if its entry takes the merge GitHub already made, or if that merge
was into another issue's branch (`step.go:559–561` at `3e34672a`). -/
def startsNoMerger (s : State) (t : Task) : Bool :=
  takesMergeAtMove s t || (t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase)

def mergerHolds (s : State) (except : String) (identity : AgentIdentity) (u : Task) : Bool :=
  let step := stepAt u u.«at»
  u.id != except && step.2 && step.1.phase == Merging && (u.state == TaskRunning || u.state == TaskHeld) &&
    u.wait == "" && !startsNoMerger s u && agentsMatch identity (agentOfStep step.1 (claimOf s u u.«at»))

/-- The merger of another task holds this agent while that task stands at its merge, running or held
and waiting for nothing (`step.go:542–554` at `3e34672a`, used by `agent_wait.go:298`). -/
def mergerHeld (s : State) (except : String) (identity : AgentIdentity) : Bool :=
  s.tasks.any (mergerHolds s except identity)

def agentHeld (s : State) (except : String) (step : LineStep) (identity : AgentIdentity) : Bool :=
  auxiliaryAgentHeld s identity ||
    (if step.phase == Merging then mergerHeld s except identity else agentRunning s except identity)

/-- An extra attestation checks both the step's usual holders and mergers that reserve an agent by
standing. Merger occupants are not in the ordinary snapshot (`auxiliary.go`, `8165d029`). -/
def auxiliaryStartHeld (s : State) (step : LineStep) (identity : AgentIdentity) : Bool :=
  agentHeld s "" step identity || mergerHeld s "" identity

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
  if let some read := w.start.auxiliaryRead then
    return if auxiliaryWaitCurrent s w read then "" else Core.NoLongerWanted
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

def giveAuxiliary (st : Stepping) (o : Owe) : Stepping :=
  let o := { o with entry := max (highestEntry st.s.runs o.role) (roleEntry st.s.entries o.role) + 1 }
  let run : Run :=
    { (default : Run) with
      task := o.task, place := o.place, role := o.role, claim := o.claim
      entry := o.entry, given := true, phase := o.phase, auxiliaryRead := o.auxiliaryRead }
  owe { st with s.runs := putRun st.s.runs run } EffectOweTask o

/-- A separate attestation run never changes the task's current place or its ordinary row
(`workflow/auxiliary.go`, `requestAuxiliary`). -/
def requestAuxiliary (st : Stepping) (t : Task) (place : Int64) (read : AuxiliaryRead) : Stepping := Id.run do
  let (step, found) := stepAt t place
  let inputs := read.inputs.getD []
  if !found || !isStepPlace t place || !step.attests || step.owner || inputs.isEmpty || st.s.lingers ||
      st.s.outOfWorkflow || aTaskVerifies st.s.tasks || auxiliaryPending st.s t.id place then return st
  let targets := attestedInputs st.s t place
  let mut previous : Option String := none
  for input in inputs do
    if input.head == "" || !targets.contains input.key ||
        previous.any (fun key => compare key input.key != .lt) then return st
    previous := some input.key
  if st.s.openRuns.any (fun r => r.generation == st.s.generation && r.task == t.id && r.place == place) then
    return st
  let o : Owe :=
    { (default : Owe) with
      task := t.id, place, role := step.role, claim := claimOf st.s t place
      phase := step.phase, auxiliaryRead := some read }
  if o.claim == "" then return st
  let a := agentOfStep step o.claim
  if !auxiliaryStartHeld st.s step a && !st.s.agentWaiters.any (fun w =>
      !w.childrenHeld && invalidAgentWait st.s w == "" && agentsMatch a { planned := w.agent, claim := w.claimAgent }) then
    return giveAuxiliary st o
  let identity : AgentWaitIdentity :=
    { generation := st.s.generation, since := st.«at», agent := a.planned, claimAgent := a.claim }
  let (id, st) := emit st { (default : Effect) with kind := EffectAwaitAgent, owe := o, agentWait := identity }
  let w : AgentWaiter :=
    { generation := identity.generation, task := t.id, place, role := o.role, claim := o.claim
      agent := a.planned, claimAgent := a.claim, since := st.«at», episode := id, childrenHeld := false, start := o }
  let st := { st with s.agentWaiters := put st.s.agentWaiters w fun x y =>
    (compare x.since y.since).then <| (compare x.task y.task).then (compare x.episode y.episode) }
  let opened : Core.Open :=
    { kind := "start", subject := agentWaitSubject st.s.issue w, episode := id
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
  let auxiliary := w.start.auxiliaryRead.isSome
  let t := s.tasks.getD ti default
  if !ok || !auxiliary && t.state != TaskRunning || w.childrenHeld || t.agentHeldByChildren ||
      auxiliary && aTaskVerifies s.tasks then return false
  let (step, found) := stepAt t w.place
  let identity : AgentIdentity :=
    if !auxiliary && found then startIdentity s t step w.claim else { planned := w.agent, claim := w.claimAgent }
  let held := if auxiliary then auxiliaryStartHeld s step identity else agentHeld s w.task step identity
  if held then return false
  for earlier in s.agentWaiters.take index do
    if earlier.generation != s.generation || earlier.childrenHeld || invalidAgentWait s earlier != "" then continue
    let (ti, ok) := taskIndex s.tasks earlier.task
    if ok && ((s.tasks.getD ti default).state == TaskRunning || earlier.start.auxiliaryRead.isSome) &&
        !(s.tasks.getD ti default).agentHeldByChildren &&
        agentsMatch identity { planned := earlier.agent, claim := earlier.claimAgent } then return false
  return true

/-- Go's `agentBusy` (`step.go`) under the agent `identity`: the step of `t` at its place waits for that agent
rather than starts, because a claim of it works another task's step, or another task's wait for it stands already.
It reads the one step at the task's place, which is the whole rule under the input contract that no plan the daemon
registers runs two steps together (README, "The input's contracts": `plan.Refusals` refuses every join,
`stepReasons`, cause `joinOff`). The engine's own read covers each step of a join (`stepAgentsForStart`,
`workflow/effects.go:1134-1148`), and the pull request that turns joins back on gives `LineStep` a `Together` and
`Task` a `JoinReported` for this read first. -/
def agentBusyUnder (s : State) (t : Task) (step : LineStep) (claim : String) (identity : AgentIdentity) :
    Bool := Id.run do
  if t.id == "" || claim == "" || step.owner || (step.phase == Merging && startsNoMerger s t) then
    return false
  if agentHeld s t.id step identity then return true
  if s.runningAgentsKnown then
    for w in s.agentWaiters do
      if (w.task != t.id || w.start.auxiliaryRead.isSome) && w.generation == s.generation && !w.childrenHeld &&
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

/-- `workflow.lastToFinish` (`step.go:615–617` at `3e34672a`). -/
def lastToFinish (tasks : List Task) (task : String) : Bool :=
  !(tasks.any (fun u => u.id != task && !stepsPassed u))

def mergerDebtAfterTake (debts : List MergerDebt) (task : String) (entry : Run × Bool) : List MergerDebt :=
  let remaining := dropMergerDebt debts task
  if entry.2 && entry.1.given then
    put remaining ({ task, entry := entry.1.entry } : MergerDebt) (fun x y => compare x.task y.task)
  else remaining

def takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) : Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let entry := entryRun st.s.runs t.id t.«at» step.role
  let (ti, _) := taskIndex st.s.tasks t.id
  let debt := mergerDebtAfterTake st.s.mergerOwed t.id entry
  let state := if lastToFinish st.s.tasks t.id then TaskVerifying else TaskDone
  let mut st := { st with s.mergerOwed := debt, s.tasks := putTask st.s.tasks ti { t with state } }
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
  else if step.role == Reviewer then
    let (row, stands) := rowOf st.s.rows t.id t.«at» step.role
    if stands && !row.decision.person && row.decision.state != "" then
      st := { st with s.rows := putRow st.s.rows { row with decision := default } }
  st := mootOwed st (fun o => !o.auxiliary && o.task == t.id && o.place == t.«at» && o.role == step.role)
    Core.EntrySuperseded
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
    reason, failed, fromAgentWait := fromAgent, fresh }
  st := rememberRunningAgent st t step claim
  st := tellEnded st ended
  if step.phase == Merging && onMainByOwnPullRequest t then
    st := (emit st { (default : Effect) with
      kind := EffectTellCloseHolds
      merge := { repo := t.pullRepo, number := t.pullNumber } }).2
  return st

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
  let st := clearSignOff (forgetRunningAgent st t.id) t
  let (holds, st) := holdsStart st t movedBack carried ended reason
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
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason, fresh } st.«at»
    return tellEnded st ended
  return enterReady st t step claim movedBack carried reason ended false default fresh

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

/-- Go's `returnInput`: the input `id` goes back to `place`, its last implementing place, running, its
Pass raised, and that place entered moved back, its owed start carrying `why`. The return is the task's own work again,
so it no longer stands as an ended change left it: its carried mark ends (`endedUnmerged`), and a join or an attester
reads its next pass. An input that leaves its place for it leaves no start owed there: each is mooted, no longer wanted
(`leftFrom`, LEGION 2026-12-19 04:37:14Z). -/
def returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  let (ii, _) := taskIndex st.s.tasks id
  let mut input := st.s.tasks.getD ii default
  st := leftFrom st input place
  input := { input with
    «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1, endedUnmerged := false }
  st := { st with s.tasks := putTask st.s.tasks ii input }
  let owed := st.effects.length
  st := enter st input true carried "" default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  return st

def endAuxiliary (st : Stepping) (ending : StepRecord) : Stepping :=
  let st := { st with s.openRuns := st.s.openRuns.filter (fun r =>
    !(r.auxiliary && r.task == ending.task && r.place == ending.place && r.role == ending.role &&
      r.claim == ending.claim && r.entry == ending.entry)) }
  (emit st { (default : Effect) with kind := EffectEndStep, step := ending }).2

def completeAuxiliary (st : Stepping) (run : Run) (read : AuxiliaryRead) (r : Report) : State × List Effect := Id.run do
  if !auxiliaryRunOpen st.s run then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" "the extra attestation run is no longer open"
  let (t, found) := taskOf st.s.tasks run.task
  if !found || st.s.lingers || st.s.outOfWorkflow then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" "the extra attestation run no longer belongs to an active plan"
  let inputs := read.inputs.getD []
  if r.commit != read.head || r.read.head != read.head || r.read.task != run.task || r.read.position != run.place ||
      r.read.entry != run.entry || r.read.inputs != inputs then
    return refuse st 409 "ATTESTATION_STALE_READ" staleReadWords
  if r.verdict != VerdictPass && r.verdict != VerdictFail then
    return refuse st 400 "STEP_VERDICT_REQUIRED" "the extra attestation must report pass or fail"
  let ending : StepRecord :=
    { (default : StepRecord) with
      task := run.task, place := run.place, role := run.role, claim := run.claim
      entry := run.entry, commit := r.commit, result := ResultStopped
      generation := st.s.generation, auxiliary := true }
  let matchesRun := fun o : Owed => o.auxiliary && o.task == run.task && o.place == run.place && o.role == run.role &&
    o.claim == run.claim && o.entry == run.entry
  if !auxiliaryInputsCurrent st.s t run.place read then
    let st := endAuxiliary (mootOwed (spend st r) matchesRun Core.EntrySuperseded) ending
    return (st.s, st.effects)
  let (failed, code, words) := attestationReport t.id (inputs.map (·.key)) r.failedTasks (r.verdict == VerdictFail)
  if code != "" then return refuse st 409 code words
  if onMainFailure st.s failed then return refuse st 409 "FAILED_INPUTS_ON_MAIN" (onMainWords t.id failed)
  let mut st := endAuxiliary (closeOwed (spend st r) matchesRun Core.Delivered)
    { ending with result := if r.verdict == VerdictFail then ResultFailed else ResultPassed, record := r.record }
  let carried : Handoff :=
    { word := (handoffOf run.phase).1, version := r.version, role := r.role, session := r.session
      head := r.commit, verdict := r.verdict, summary := r.summary, body := r.body
      auxiliary := some { phase := run.phase, record := r.record } }
  for input in inputs do
    let verdict := if failed.contains input.key then VerdictFail else VerdictPass
    let evidence : Attestation :=
      { task := input.key, attester := t.id, position := run.place, entry := run.entry
        attempt := t.joinAttempt, sourceHead := input.head, readHead := read.head, verdict, report := r.record }
    st := { st with s.evidence := putAttestation st.s.evidence evidence }
    if verdict == VerdictFail then
      let (u, found) := taskOf st.s.tasks input.key
      if found && revocable u then
        st := tellInputHead st input.key input.head verdict read.head
        let place := lastImplementation u
        if place != 0 then
          if aTaskVerifies st.s.tasks then
            st := waitVerifying st (taskIndex st.s.tasks input.key).1
          else
            let why : FailedInput :=
              { (default : FailedInput) with
                task := t.id, place := run.place, input := input.key, head := input.head }
            st := returnInput st input.key place why carried
  return (st.s, st.effects)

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
      to := ownerOfTask st.s t, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := byCompletion,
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
attesting step to read its inputs' corrected work: a pass is counted, the task's owed tasks are withdrawn, its carried
mark ends (`endedUnmerged`: the rejoin is the task's own work again), and the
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
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1,
                endedUnmerged := false }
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
    -- holds none (`rejoinedRow`). An approval stands at its head and at each later head to which only merges of main
    -- lead from it (`carriedTo`).
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && carriedTo t row.decision.head &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := moveEnding st.s t step.phase row entry
    st := acceptedMove step.phase t st.effects.length
      (moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                      verdict := row.verdict, summary := row.summary, body := row.report,
                      record := row.record } ended worked)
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

/-- Go's `keepPartsReport` (`sub_owner.go:129-139`), reached only after `checkPartsReport`. -/
def keepPartsReport (st : Stepping) (ti : Nat) (r : Report) : Stepping :=
  let t := st.s.tasks.getD ti default
  let (parts, _, _) := partsOf st.s.tasks t.id
  let mark : Told := { kind := KeptPartsReport, key := partsReportVisit st.s t ++ partFence parts }
  let inputs := (r.parts.map (·.inputs)).getD []
  let t := { t with
    passedHeadOnMain := t.passedHeadOnMain && t.passedHead == r.commit
    passedHead := r.commit
    joinedHead := r.commit
    joinedInputs := inputs.foldl (fun joined p => putInput joined p.input) t.joinedInputs }
  { st with s.told := putTold st.s.told mark, s.tasks := putTask st.s.tasks ti t }

/-- At the checked report cut, the group's heads and sink inputs are written before any
move. The only other write is the fence of the report whose row already stands. -/
theorem keepPartsReport_fields (st : Stepping) (ti : Nat) (r : Report) (hi : ti < st.s.tasks.length) :
    let t := st.s.tasks.getD ti default
    let out := keepPartsReport st ti r
    let group := out.s.tasks.getD ti default
    group.passedHead = r.commit ∧ group.joinedHead = r.commit ∧
    group.joinedInputs = ((r.parts.map (·.inputs)).getD []).foldl
      (fun inputs p => putInput inputs p.input) t.joinedInputs ∧
    out.s.told = putTold st.s.told {
      kind := KeptPartsReport, key := partsReportVisit st.s t ++ partFence (partsOf st.s.tasks t.id).1 } ∧
    out.s.applied = st.s.applied ∧ out.effects = st.effects := by
  simp only [keepPartsReport, putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some,
    and_self]

/-- Go's `returnSubOwner` (`sub_owner.go:184-192`): invalidate the group's old start and enter its
first step at a new visit. -/
def returnSubOwner (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  let st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  let t := { t with «at» := 1, state := TaskRunning, wait := "", pass := t.pass + 1, passedHeadOnMain := false }
  let st := { st with s.tasks := putTask st.s.tasks ti t, s.movedAt := st.«at» }
  enter st t true default "A part of this task returned. Join the current parts and report again." default

def partsDoneWords (t : Task) (parts : List Task) (read : PartsRead) : String :=
  let lines := read.inputs.map fun p =>
    let part := (taskOf parts p.task).1
    if p.repo != "" then s!"Part {p.task}: sub-workflow {part.bound.child} {p.repo}@{p.head}\n"
    else s!"Part {p.task}: {part.branch} @ {p.head}\n"
  s!"Task: {t.id}\nBranch: {t.branch}\n" ++ String.join lines ++ "Join these heads into your task branch." ++
    (if merges t then " Open the task's pull request." else "") ++
    " Report the joined commit with handoff_complete."

def settlePart (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if !subOwnerTask t || t.«at» == 0 then return st
  let (parts, read, ready) := partsOf st.s.tasks t.id
  let fence := partFence parts
  let visit := partsReportVisit st.s t
  if visit != "" && st.s.told.any (fun m => m.kind == KeptPartsReport && m.key.startsWith visit) then
    if (!ready || !st.s.told.any (fun m => m.kind == KeptPartsReport && m.key == visit ++ fence)) && !onMain t then
      return returnSubOwner st ti
    return st
  if t.state != TaskRunning || t.«at» != 1 || t.wait != "" || !ready || parts.isEmpty then return st
  let key := partVisit st.s t ++ fence
  if st.s.told.any (fun m => m.kind == ToldPartsDone && m.key == key) then return st
  let mark : Told := { kind := ToldPartsDone, key := key }
  let marked := { st with s.told := putTold st.s.told mark }
  let notice : Notice := { (default : Notice) with
    to := ownerOfTask st.s t, kind := NoticePartsDone, task := t.id, place := t.«at»
    role := SubOwner, phase := StepPhase, why := partsDoneWords t parts read }
  return (emit marked { (default : Effect) with kind := EffectNotice, notice := notice }).2

/-- Go's `settleParts` (`sub_owner.go:154-182`): return groups with a changed report fence, or tell
the waiting sub-owner once per visit and ready part fence. -/
def settleParts (st : Stepping) : Stepping := Id.run do
  if st.s.lingers || st.s.outOfWorkflow || aTaskVerifies st.s.tasks then return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    st := settlePart st ti
  return st

theorem settleParts_of_lingers (st : Stepping) (h : st.s.lingers = true) : settleParts st = st := by
  simp [settleParts, h]

theorem settlePart_cases (st : Stepping) (ti : Nat) :
    settlePart st ti = st ∨ (settlePart st ti = returnSubOwner st ti ∧
      subOwnerTask (st.s.tasks.getD ti default) = true ∧ onMain (st.s.tasks.getD ti default) = false) ∨
      ∃ mark notice, settlePart st ti =
        (emit { st with s.told := putTold st.s.told mark } { (default : Effect) with
          kind := EffectNotice, notice := notice }).2 := by
  unfold settlePart
  dsimp only
  repeat' split
  all_goals first
    | exact Or.inl rfl
    | exact Or.inr (Or.inr ⟨_, _, rfl⟩)
    | refine Or.inr (Or.inl ⟨rfl, ?_, ?_⟩) <;>
        simp_all only [Bool.or_eq_true, Bool.and_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false]

/-- One round in Go's `settleAttestations` (`attest.go:1140-1151`): check parts, apply the owner's
sign-offs, then run the attestation pass. -/
def attestRound (st : Stepping) : Stepping :=
  settlePass (settleSignOffs (settleParts st))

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

/-- Go's `verifyUnmerged` guard (`attest.go:1161-1176`). A bound task uses its child's readiness
even if its listed steps are done. A parts-only plan has no independent verifying wait. -/
def canVerifyUnmerged (s : State) : Bool :=
  s.ownState == "" && !s.lingers && !s.partsOnly && !s.tasks.isEmpty &&
    s.tasks.all (fun t =>
      let needed := t.partOf != "" || s.tasks.any (fun u => u.needs.contains t.id)
      let bound := t.bound.child != ""
      let done := if bound then t.boundReady else t.state == TaskDone
      t.id != "" && done && !merges t && (needed || noWork t || bound))

/-- Go's `verifyUnmerged` (`attest.go:1148-1160`): enter the issue's verifying wait without a merge. -/
def verifyUnmerged (st : Stepping) : Stepping :=
  if canVerifyUnmerged st.s then
    (emit { st with s.ownState := Verifying } { (default : Effect) with kind := EffectVerifyUnmerged }).2
  else st

theorem verifyUnmerged_of_guard_false (st : Stepping) (h : canVerifyUnmerged st.s = false) :
    verifyUnmerged st = st := by
  simp [verifyUnmerged, h]

@[simp] theorem verifyUnmerged_tasks (st : Stepping) : (verifyUnmerged st).s.tasks = st.s.tasks := by
  unfold verifyUnmerged
  split <;> rfl

theorem verifyUnmerged_again (st : Stepping) : verifyUnmerged (verifyUnmerged st) = verifyUnmerged st := by
  apply verifyUnmerged_of_guard_false
  unfold verifyUnmerged
  split
  · simp [canVerifyUnmerged, Verifying, emit]
  · rename_i h
    simpa using h


/-- Go's settle budget (`attest.go:1228–1236`, `6aa82d27`): a group's return can use a
round and leave its renewed parts notice for another. -/
def settleFuel (tasks : List Task) : Nat :=
  tasks.length + 1 + 2 * tasks.countP subOwnerTask

/-- Go's `settleAttestations` (`attest.go:1227–1246`): run part handling, sign-offs and
attestation until the round is quiet or the budget is spent, then apply deferred verification. -/
def settleAttestations (st : Stepping) : Stepping :=
  verifyUnmerged (settleRounds (settleFuel st.s.tasks) st)

private def doneWithoutWork : Stepping :=
  { s := { (default : State) with
      tasks := [{ (default : Task) with
        id := "a", «at» := 1, state := TaskDone
        line := [{ (default : LineStep) with phase := Accepting, role := Architect, owner := true }] }] },
    effects := [], «at» := 0 }

-- A quiet round is not a no-op settle: the issue enters verifying after the rounds.
example : (attestRound doneWithoutWork).s = doneWithoutWork.s ∧ (attestRound doneWithoutWork).effects = [] ∧
    (settleAttestations doneWithoutWork).s.ownState = Verifying ∧
    (settleAttestations doneWithoutWork).effects.map (·.kind) = [EffectVerifyUnmerged] := by
  decide +kernel

-- Controls: a lingering tree or an issue already verifying does not enter the wait.
example : let lingering := { doneWithoutWork with s.lingers := true }
    (settleAttestations lingering).s = lingering.s ∧ (settleAttestations lingering).effects = [] := by
  decide +kernel

example : let verifying := { doneWithoutWork with s.ownState := Verifying }
    (settleAttestations verifying).s = verifying.s ∧ (settleAttestations verifying).effects = [] := by
  decide +kernel

-- A bound group's own task can be done before its child: only the child's readiness decides.
example :
    let t : Task := { (default : Task) with id := "a", state := TaskDone, bound := { child := "LEG-8" } }
    let st := { doneWithoutWork with s.tasks := [t] }
    canVerifyUnmerged st.s = false ∧
      canVerifyUnmerged { st.s with tasks := [{ t with state := TaskRunning, boundReady := true }] } = true := by
  decide +kernel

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

def pullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  -- A passed task holds no completion, on main or not: its own pull request's event moves nothing and tells nothing
  -- (`standing` reads a passed task at its implementation step as implementing, while main's engine read it as done,
  -- `record.PhaseAt`, and never raised the event for it).
  if !found || stepsPassed (s.tasks.getD ti default) then
    return (st.s, [])
  let t := s.tasks.getD ti default
  let stands := standing t
  -- The row of the step t stands at, as the settle reads it, and that step's run: another step's completion moves no
  -- step.
  let row := stepRow s t
  if !implementationCompletion t stands row.verdict || (row.commit == "" && row.record == "") then
    return (st.s, [])
  let pr := p.pullRequest
  -- LEGION 2026-12-18 16:29Z and 17:48Z: a pull request that can change no more holds no completion; one closed without
  -- merging, or merged at another head, ends the hold as the refusal the completion would have had then. LEGION
  -- 20:12Z: where the task's work is on main, it ends by applying the task's step as work on main.
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers then
      let (ended, worked) := endingOf s t stands row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf stands
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report, record := row.record } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr) worked
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf stands
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role
      let (ended, worked) := endingOf s t stands row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report,
                           record := row.record } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellImplementationAtAnotherHead st t stands row pr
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

/-- The report would write the row of an acceptance (INFRA-3570 S4, the acceptance report guard): the place of the
row it resolved (`row`: the reporting task's, or, through the role's highest-entry run, another task's) is an
Accepting step on that task's line. Only the owner's sign-off completes an acceptance's row, so a worker's report to
it is refused, whatever its role, active or not. The row of the reporting task reads that task; only the fallback
reads the other task by its id (Go's `report`, `core/workflow/step.go`). -/
def writesAcceptance (s : State) (t : Task) (row : Row) : Bool :=
  let u := if row.task == t.id then t else (taskOf s.tasks row.task).1
  let (step, ok) := stepAt u row.place
  ok && step.phase == Accepting

/-- Go's `partsReport` guard (`step.go:179`): only a current report at the group's first step. -/
def isPartsReport (t : Task) (place : Int64) (r : Report) (current : Bool) : Bool :=
  current && place == 1 && r.role == SubOwner && subOwnerTask t

def partsReportRefusal (s : State) (t : Task) (r : Report) (partsReport : Bool) : Option Refusal :=
  if partsReport then checkPartsReport s t r else none

@[simp] theorem isPartsReport_late (t : Task) (place : Int64) (r : Report) :
    isPartsReport t place r false = false := rfl

@[simp] theorem partsReportRefusal_off (s : State) (t : Task) (r : Report) :
    partsReportRefusal s t r false = none := rfl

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
  if let some run := exactReportRun s.runs r then
    if let some read := run.auxiliaryRead then
      if run.task != r.task then
        return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" "the extra attestation belongs to another task"
      return completeAuxiliary st run read r
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if r.role == Merger && auxiliaryPending s t.id 0 then
    return refuse st 409 "ATTESTATION_WAITING" attestationWaitingWords
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := reportPlace s t r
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
  if writesAcceptance s t row then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if r.returnTo > 0 then
    let words := returnRefusal s.issue t place reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
  if code != "" then
    return refuse st 409 code words
  let partsReport := isPartsReport t place r current
  if let some refusal := partsReportRefusal s t r partsReport then
    return refuse st refusal.status refusal.code refusal.words
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if partsReport && r.record != "" then
    word := SubOwner
  if takes && r.body == "" then
    return refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word)
  if !takes && !partsReport && r.body != "" then
    return refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue)
  -- Rule 16: a rating refuses nothing; rule 17 writes it only when the report ends the retro.
  let endsRetro := current && stands == Retro

  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row }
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
  st := closeOwed st (fun o => !o.auxiliary && o.task == entry.task && o.place == entry.place && o.role == r.role &&
    o.entry == entry.entry) Core.Advanced
  if current && s.attests then
    st := keepAttestations st ti r kept
  if partsReport then
    st := keepPartsReport st ti r
  if !current then
    if r.role == Merger && (stands == Verifying || stands == Done) && owesMerger s t.id then
      st := mergerCompleted st t r entry
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return settleStep st
  if !takes && (!partsReport || r.record == "") then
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
  let (ended, worked) := endingOf s t stands row entry
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if implementationCompletion t stands r.verdict then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellImplementationAtAnotherHead st t stands row pr
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead row entry r) }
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
    let step := (stepAt t w.place).1
    let close : Core.Close := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
                                outcome := Core.Started }
    st := (emit st { (default : Effect) with kind := EffectClose, close }).2
    st := removeAgentWait st i
    if w.start.auxiliaryRead.isSome then
      st := giveAuxiliary st w.start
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
  return (st.s, st.effects)

/-- A matching stored owe is not live at a merge that starts no merger
(`agent_wait.go:359–365` at `d5028e69`). -/
def stillOwesStart (s : State) (t : Task) (step : LineStep) (claim : String) : Bool :=
  !(step.phase == Merging && startsNoMerger s t) &&
    s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == claim)

/-- Go's `awaitAgent` (`agent_wait.go`), the core's answer to a start the engine hands it.
The task must run at the named step, role, phase and claim. A valid core-owned wait or a live
matching owe changes nothing. Otherwise a free agent enters the start; a busy agent waits. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  if let some read := start.auxiliaryRead then
    let st := requestAuxiliary { s, effects := [], «at» := at_ } t start.place read
    return (st.s, st.effects)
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
    if stillOwesStart s t step start.claim then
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
      if r.auxiliary then
        let (step, found) := stepAt t r.place
        s.lingers || s.outOfWorkflow || !found || !step.attests || step.role != r.role
      else
        let (place, stands) := stepStanding t
        if !stands || place != r.place then true
        else s.lingers && ((stepAt t place).1.phase != Merging || s.mergeCannotLand)

/-- Go's `endedInStep` (`settle.go`): an end_step of `r`'s task and place among the first `settled`
effects, those written before `endOverRuns` began. -/
def endedInStep (st : Stepping) (r : OpenRun) (settled : Nat) : Bool :=
  r.generation == st.s.generation && (st.effects.take settled).any fun e =>
    e.kind == EffectEndStep && e.step.task == r.task && e.step.place == r.place &&
      e.step.auxiliary == r.auxiliary && (!r.auxiliary || e.step.entry == r.entry)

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
        result := ResultStopped, generation := r.generation, auxiliary := r.auxiliary } }).2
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
gate, `mergeAttested`; a merge into another issue's branch is no merge of its work), `t` passed, or merges and waits for
attestation at the merge's gate, which has not merged it, and `t` is in one of the pass's cases: its own head's read
stands and lacks an input (`readLacksInput`); or it implements and cannot be read, no run of it at its place standing in
the current generation (`unreadable`); or it implements and its pass went stale (`passMoved`). If it has an
implementation place, the pass holds it instead while a task in the pass's initial state verifies (`returnLacking`). -/
def returnsLacking (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    (readLacksInput s t || implements t && unreadable s t || implements t && passMoved s t)

/-- Go's `rejoinsUnread`: the settle's last pass rejoins task `t` of `s` (`rejoinAttester`: a new join, its own step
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

/-- Go's `returnLacking`, the settle's last pass: each task of the state the pass begins with (`s0`) that the pass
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

/-- For each finished attester, collect its stale inputs read by at least one waiting merge.
On main this requests a separate run; otherwise it rejoins through the ordinary path. -/
def repairStaleFinishedAttesters (st : Stepping) : Stepping := Id.run do
  let s := st.s
  if !s.attests || s.lingers || aTaskVerifies s.tasks then return st
  let gates := s.tasks.filter (fun t => t.state == TaskRunning && waitsAtMergeGate t && !onMain t)
  if gates.isEmpty then return st
  let mut st := st
  let mut i := 0
  for t in s.tasks do
    if t.state == TaskDone && !implements t then
      let mut place : Int64 := 1
      for _ in t.line do
        if isStepPlace t place then
          let mut inputs : List Input := []
          for id in attestedInputs s t place do
            let (input, found) := taskOf s.tasks id
            if found && (input.state == TaskPassed || input.state == TaskDone) && input.passedHead != "" &&
                !merges input && gates.any (fun gate => reads s.tasks gate.id id) && !attestationCovered s t place id then
              inputs := putInput inputs { key := id, head := input.passedHead }
          if !inputs.isEmpty then
            if !onMain t then
              st := rejoinAttester st i false
              break
            if h : t.passedHead ≠ "" then
              st := requestAuxiliary st t place ⟨t.passedHead, some inputs, h⟩
        place := place + 1
    i := i + 1
  return st

/-- Go's `settle` (`settle.go`): where no task verifies, the end of each wait for a verifying (`releaseVerifying`)
first, then the attestation settle, whose rounds begin with the owner's sign-offs, then the run end, the release, the
carried joins and the return of the tasks a read cannot serve. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := repairStaleFinishedAttesters
    (returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying st)) none))))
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
