import Cores.Workflow.Techread
import Cores.Workflow.Tree
import Cores.Workflow.Merger
import Cores.Workflow.Testing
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

/-- The place `agent_wait.go:63-68` reads when the running snapshot is unknown. -/
def runningPrimaryPlace (t : Task) : Int64 :=
  let (step, ok) := stepAt t t.«at»
  if ok && t.state == TaskHeldForChildren && step.phase == Merging && !t.ownersRetro then lastImplementation t
  else t.«at»

/-- `agent_wait.go:59-63`: an active repair occupies its own implementation agent. -/
def repairRunningAs (t : Task) (identity : AgentIdentity) : Bool :=
  t.ciFix.any fun f =>
    CIFix.runsAt t.ciFix f.place 0 &&
      let (step, ok) := stepAt t f.place
      ok && agentsMatch identity (agentOfStep step f.claim)

/-- `agent_wait.go:47-76`: the excluded reservation is exactly the requested task and place. -/
def agentRunning (s : State) (exceptTask : String) (exceptPlace : Int64) (identity : AgentIdentity) : Bool :=
  if s.runningAgentsKnown then
    s.runningAgents.any fun a =>
      (a.task != exceptTask || a.place != exceptPlace) && !a.childrenHeld &&
        agentsMatch identity { planned := a.agent, claim := a.claimAgent }
  else s.tasks.any fun t =>
    repairRunningAs t identity ||
      let place := runningPrimaryPlace t
      let (step, ok) := stepAt t place
      ok && (t.id != exceptTask || t.«at» != exceptPlace) &&
        (t.state == TaskRunning || t.state == TaskHeld || t.state == TaskHeldForChildren) &&
        t.wait == "" && !t.agentHeldByChildren && !step.owner && step.phase != Merging &&
        agentsMatch identity (agentOfStep step (claimOf s t place))

/-- Go's `rememberRunningAgent` (`agent_wait.go`): the task occupies the agent its step runs as at its place. The
claim agent it records is the one the start runs as (`startIdentity`), so a run stored under an agent-named claim
keeps that name in the snapshot the step leaves, as the record's own next read gives it. -/
def rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) : Stepping :=
  if !st.s.runningAgentsKnown || t.id == "" || claim == "" || step.owner || step.phase == Merging then st
  else
    let a := startIdentity st.s t step claim
    let occupant : AgentOccupant :=
      { task := t.id, place := t.«at», agent := a.planned, claimAgent := a.claim, childrenHeld := false }
    { st with s.runningAgents := put st.s.runningAgents occupant compareOccupants }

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
  if CIFix.runsAt t.ciFix w.place 0 || agentRunning s w.task w.place identity then return false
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
  if CIFix.runsAt t.ciFix t.«at» 0 || agentRunning s t.id t.«at» identity then return true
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
    reason, failed, fromAgentWait := fromAgent, fresh }
  st := rememberRunningAgent st t step claim
  st := tellEnded st ended
  if step.phase == Merging && onMainByOwnPullRequest t then
    st := (emit st { (default : Effect) with
      kind := EffectTellCloseHolds
      merge := { repo := t.pullRepo, number := t.pullNumber } }).2
  return st

/-- Go's `enter` and `enterFresh`: the start is fresh where `fresh` (`Owe.fresh`). The retry of a step no run has
entered passes the retry's Fresh (`retryJudge`); every move enters with `fresh` false. -/
def enter (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice)
    (fresh : Bool := false) : Stepping := Id.run do
  let st := forgetRunningAgent st t.id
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

/-- `ci_fix.go:118-124`. -/
def ciTell (st : Stepping) (place : Int64) (t : Task) (why : String) : Stepping :=
  let (step, ok) := stepAt t place
  if !ok then st else
    let tell : Tell := { claim := claimOf st.s t place, role := step.role, task := t.id, why }
    (emit st { (default : Effect) with kind := EffectTell, tell }).2

/-- Go's `strings.TrimSpace` removes Unicode White_Space at both ends. -/
private def goTrimSpace (s : String) : String :=
  let space := fun (c : Char) =>
    let n := c.toNat
    n == 0x20 || (0x09 ≤ n && n ≤ 0x0d) || n == 0x85 || n == 0xa0 || n == 0x1680 ||
      (0x2000 ≤ n && n ≤ 0x200a) || n == 0x2028 || n == 0x2029 || n == 0x202f || n == 0x205f || n == 0x3000
  String.ofList ((s.toList.dropWhile space).reverse.dropWhile space).reverse

/-- `ci_fix.go:351-356`. -/
def ciReportText (r : Handoff) : String :=
  if r.body == "" && r.summary == "" then "" else
    "\n\nThe " ++ r.role ++ " reported:\n" ++ goTrimSpace (r.summary ++ "\n" ++ r.body)

/-- `ci_fix.go:126-128`: `%q` on a string slice quotes each element. -/
def ciBrief (t : Task) (head : String) (checks : List String) : String :=
  s!"Task {t.id}: CI checks {fmtStrings (checks.map goQuote)} failed at {head}."

/-- `ci_fix.go:130-138`. -/
def ciOwner (st : Stepping) (t : Task) (head check : String) (detail : String := "") : Stepping :=
  let mark := ciMark st.s t ToldCIFailure head check
  if st.s.told.contains mark then st else
    let notice : Notice := { (default : Notice) with
      to := st.s.owner
      kind := NoticeCIFailed
      task := t.id
      place := t.«at»
      why := ciBrief t head [check] ++ detail }
    (emit { st with s.told := putTold st.s.told mark } { (default : Effect) with kind := EffectNotice, notice }).2

/-- `ci_fix.go:398-400`: only newly emitted starts of this task carry the recheck flag. -/
def markCIRecheck (task : String) (e : Effect) : Effect :=
  if e.owe.task == task && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) then
    { e with owe.ciRecheck := true }
  else e

/-- `ci_fix.go:394-402`: start with `enter` and mark the new start effects only. -/
def enterCI (st : Stepping) (t : Task) (movedBack : Bool) (reason : String) : Stepping :=
  let next := enter st t movedBack default reason default
  let effects := (next.effects.drop st.effects.length).map (markCIRecheck t.id)
  { next with effects := st.effects ++ effects }

/-- `ci_fix.go:624-629`: return the primary cursor and enter the chosen step after the repair. -/
def returnAfterCI (st : Stepping) (ti : Nat) (t : Task) (target : Int64) (reason : String) : Stepping :=
  let t := { t with «at» := target, wait := "", state := TaskRunning, pass := t.pass + 1 }
  enterCI { st with s.tasks := putTask st.s.tasks ti t } t true reason

/-- `ci_fix.go:475-480`: the earliest explicit return, or the first one named. -/
def earlierCIPlace (a b : Int64) : Int64 := if a == 0 then b else min a b

/-- `ci_fix.go:420-426`: a repair can wake only an actual attesting step. -/
def ciAttestingPlace (t : Task) : Int64 :=
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if ok && step.attests then place else 0

/-- `ci_fix.go:387-392`. -/
def wakeCIAttester (st : Stepping) (ti : Nat) (t : Task) (place : Int64) (why : String) : Stepping :=
  let t := { t with «at» := place, state := TaskRunning, wait := "" }
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  ciTell (enterCI st t false "Follow the separate failure notice for this task.") place t why

/-- `ci_fix.go:358-385`. -/
def ciAttester (st : Stepping) (ti : Nat) (t : Task) (head : String) (failed : List String) (finished : Bool) :
    Stepping := Id.run do
  let mut st := st
  let place := ciAttestingPlace t
  let mut fresh := []
  for check in failed do
    if finished || place == 0 then st := ciOwner st t head check
    if place != 0 && !(st.s.told.contains (ciMark st.s t ToldCIAttester head check)) then
      fresh := fresh ++ [check]
  if fresh.isEmpty || t.wait == WaitJoin || t.wait == WaitVerifying then return st
  if !finished && (t.«at» != place || t.wait != "") then return st
  for check in fresh do
    st := { st with s.told := putTold st.s.told (ciMark st.s t ToldCIAttester head check) }
  let why := ciBrief t head fresh ++ " Investigate the failure. If it concerns work you attest, fail this step and name only the affected input tasks."
  return if finished then wakeCIAttester st ti t place why else ciTell st place t why

/-- `ci_fix.go:258-260`: distinguish the reading of a check from earlier readings at the same head. -/
def ciFixAt (s : State) (t : Task) (head check : String) : Told :=
  let ts := (testedStatesOf s.tested t.id (ciHead t)).1
  let seq := (checkStateOf ts.states check).1.seq
  ciMark s t ToldCIFixAt head (appendInt seq 0 ++ ":" ++ check)

/-- `ci_fix.go:225-256`: attach newly failed checks, then start the original implementer when it is free. -/
def addFixChecks (st : Stepping) (ti : Nat) (f : CIFix) (t : Task) (failed : List String) : Stepping := Id.run do
  let mut st := st
  let mut next := f
  for check in failed do
    let mark := ciMark st.s t ToldCIFix f.head check
    if st.s.told.contains mark || next.checks.contains check then continue
    next := { next with checks := next.checks ++ [check] }
    st := { st with s.told := putTold (putTold st.s.told mark) (ciFixAt st.s t f.head check) }
    if next.entry > 0 then
      st := ciTell st f.place t (ciBrief t f.head [check] ++ " Take this check in the same fix.")
  st := { st with s.tasks := putTask st.s.tasks ti { t with ciFix := some next } }
  if next.entry > 0 || next.checks.isEmpty then return st
  let step := (stepAt t f.place).1
  if agentRunning st.s "" 0 (agentOfStep step f.claim) then return st
  let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
  let run : Run := { (default : Run) with
    task := t.id
    place := f.place
    role := step.role
    claim := f.claim
    entry
    phase := step.phase
    given := true }
  st := { st with
    s.runs := putRun st.s.runs run
    s.tasks := putTask st.s.tasks ti { t with ciFix := some { next with entry } } }
  st := rememberRunningAgent st { (default : Task) with id := t.id, «at» := f.place } step f.claim
  let reason := ciBrief t f.head next.checks ++
    " Use the task's working copy at this head. Read the job log. Fix failures caused by this change. Push a repair to the task branch. " ++
    "For a failure outside the change, push nothing. Record that failure before a rerun. Rerun the job at most once at this head." ++
    ciReportText next.stepReport
  return owe st EffectOweTask { (default : Owe) with
    claim := f.claim
    role := step.role
    task := t.id
    place := f.place
    entry
    phase := step.phase
    fixHead := f.head
    fixChecks := next.checks
    reason }

/-- `ci_fix.go:167-173,192-199`: tell the worker each ended failure once for this entry and head. -/
def tellCIStepFailures (st : Stepping) (t : Task) (head : String) (place entry : Int64) (failed : List String) :
    Stepping :=
  failed.foldl (fun st check =>
    let mark := ciMark st.s t ToldCIStep head (appendInt entry 0 ++ ":" ++ check)
    if st.s.told.contains mark then st else
      ciTell { st with s.told := putTold st.s.told mark } place t (ciBrief t head [check])) st

/-- `ci_fix.go:177-223`: settle a task with no current repair. `resume` applies an already cleared pass. -/
def settleTaskCIWithoutFix (resume : Stepping → Nat → Handoff → Stepping) (st : Stepping) (ti : Nat)
    (t : Task) (head : String) (failed : List String) : Stepping := Id.run do
  let mut st := st
  if failed.isEmpty then
    if t.wait == WaitCI && !ciBlocked st.s t then return resume st ti (lastReport st.s t)
    return st
  let i := t.line.findIdx? (·.implements)
  let first := i.elim 0 fun n => Int64.ofNat (n + 1)
  let step := (stepAt t t.«at»).1
  let finished := t.state == TaskPassed || t.wait == WaitCI || waitsAtMergeGate t
  if step.phase == Retro || step.phase == Merging then
    return failed.foldl (fun st check => ciOwner st t head check) st
  if step.implements && !finished then
    let entry := (entryRun st.s.runs t.id t.«at» step.role).1.entry
    return tellCIStepFailures st t head t.«at» entry failed
  if first == 0 then return ciAttester st ti t head failed finished
  if finished || (t.«at» > first && isStepPlace t t.«at») then
    let mut fresh := []
    for check in failed do
      if !(st.s.told.contains (ciMark st.s t ToldCIFix head check)) then
        fresh := fresh ++ [check]
      else if finished && !(st.s.told.contains (ciFixAt st.s t head check)) then
        st := ciOwner st t head check
    if fresh.isEmpty then return st
    let f : CIFix := { (default : CIFix) with place := first, head, claim := claimOf st.s t first }
    st := addFixChecks st ti f t fresh
    if ((st.s.tasks.getD ti default).ciFix.getD default).entry == 0 then
      st := ciTell st first t (ciBrief t head fresh ++ " A fix is waiting for you to finish your other step.")
    if !finished then
      st := ciTell st t.«at» t (ciBrief t head fresh ++
        " The implementer is taking the fix. Continue at the commit your step names; leave these failures to the fix and do not push to the task branch.")
  return st

/-- `ci_fix.go:153-176`: keep the current repair, or clear an unstarted repair for an old head. -/
def settleTaskCI (resume : Stepping → Nat → Handoff → Stepping) (st : Stepping) (ti : Nat) (task : Task) :
    Stepping :=
  let head := ciHead task
  let failed := ciFailures st.s task
  match task.ciFix with
  | none => settleTaskCIWithoutFix resume st ti task head failed
  | some f =>
    if f.endHead != "" then st
    else if f.entry == 0 && f.head != head then
      let t := { task with ciFix := none }
      let target := if f.received then earlierCIPlace f.returnTo f.place else f.returnTo
      if target != 0 then
        returnAfterCI st ti t target ("The task head changed before its CI fix started." ++ ciReportText f.stepReport)
      else settleTaskCIWithoutFix resume { st with s.tasks := putTask st.s.tasks ti t } ti t head failed
    else if f.head == head then addFixChecks st ti f task failed
    else tellCIStepFailures st task head f.place f.entry failed

/-- Go's `moveOn`: the run of the step it left ends as `worked` says, passed unless the caller named
another result. A task that moves on, or finishes past its last place, leaves its place: each start still owed to it
there is mooted, no longer wanted, before the move writes it (LEGION's decision of 2026-12-19 04:37:14Z, #10082
design row 3: no obligation outlives its task's standing). -/
def moveOnPrimary (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
  if held then
    if !waited && worked.role != "" then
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
  if worked.role != "" then
    st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- `ci_fix.go:437-442`: the caller has cleared the CI gate and repair. -/
def resumeCIPass (st : Stepping) (ti : Nat) (carried : Handoff) : Stepping :=
  let t := st.s.tasks.getD ti default
  moveOnPrimary { st with s.tasks := putTask st.s.tasks ti { t with wait := "" } } ti carried default default

/-- `ci_fix.go:140-151`: settle each live task's CI in task order. -/
def settleCI (st : Stepping) : Stepping := Id.run do
  if !st.s.leavesCI || st.s.outOfWorkflow || st.s.lingers || st.s.treeWaits then return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if (t.state == TaskRunning || t.state == TaskPassed) && !onMain t then
      st := settleTaskCI resumeCIPass st ti t
  return st

/-- `ci_fix.go:512-538`: join the completed repair with the primary step's deferred move. -/
def afterCIFix (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let some f := t.ciFix | return st
  if f.endHead == "" || (!f.deferred && t.wait != WaitCI && t.state != TaskPassed && !waitsAtMergeGate t) then
    return st
  let target := if (f.head != f.endHead || f.received) && isStepPlace t (f.place + 1) then
    earlierCIPlace f.returnTo (f.place + 1) else f.returnTo
  let mut t := { t with ciFix := none }
  if target != 0 then
    if target > f.place && f.head != f.endHead && f.report.verdict != VerdictFail then
      t := { t with passedHead := f.endHead, passedHeadOnMain := false }
    return returnAfterCI st ti t target ("Continue the task at " ++ f.endHead ++ " after its CI fix." ++
      ciReportText f.report ++ ciReportText f.stepReport)
  if f.head != f.endHead && f.report.verdict != VerdictFail && (t.state == TaskPassed || waitsAtMergeGate t) then
    t := { t with passedHead := f.endHead, joinedHead := f.endHead, passedHeadOnMain := false }
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  if f.deferred && (st.s.attests || isStepPlace t (t.«at» + 1) || !ciBlocked st.s t) then
    return resumeCIPass st ti f.stepReport
  return st

/-- `ci_fix.go:480-510`. -/
def deferCITransition (st : Stepping) (ti : Nat) (target : Int64) (carried : Handoff) (worked : StepRecord) :
    Option Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let some f := t.ciFix | return none
  if target == 0 && f.endHead == "" && isStepPlace t (t.«at» + 1) &&
      !(stepAt t (t.«at» + 1)).1.implements then return none
  let mut next := { f with deferred := true, stepReport := carried }
  let mut worked := worked
  let mut st := st
  if target != 0 then
    worked := { worked with result := ResultFailed }
    if target == f.place && f.endHead == "" then
      next := { next with received := true }
      if f.entry > 0 then st := ciTell st f.place t (ciReportText carried)
    else
      next := { next with returnTo := earlierCIPlace next.returnTo target }
  st := { st with s.tasks := putTask st.s.tasks ti { t with ciFix := some next, wait := WaitCI } }
  st := forgetRunningAgent st t.id
  if worked.entry > 0 then
    st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return some (afterCIFix st ti)

/-- `step.go:332`: a non-attesting plan holds its final, unmerged pass until CI clears. -/
def parksCIPass (s : State) (t : Task) : Bool :=
  !s.attests && isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1) && !onMain t && ciBlocked s t

/-- `ci_fix.go:496-504`: keep the last completion at its place and end that run once. -/
def parkCIPass (st : Stepping) (ti : Nat) (t : Task) (ended : Notice) (worked : StepRecord) : Stepping :=
  let parked := { t with wait := WaitCI }
  let st := forgetRunningAgent { st with s.tasks := putTask st.s.tasks ti parked } t.id
  if t.wait != WaitCI && worked.entry > 0 then
    tellEnded (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2 ended
  else st

/-- `step.go:326-335`: first defer to a repair; otherwise park the last pass if its check gate holds. -/
def moveOnCI (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) :
    Option Stepping :=
  match deferCITransition st ti 0 carried worked with
  | some next => some next
  | none =>
    let t := st.s.tasks.getD ti default
    if parksCIPass st.s t then
      let parked := parkCIPass st ti t ended worked
      some (settleTaskCI resumeCIPass parked ti (parked.s.tasks.getD ti default))
    else none

/-- `step.go:322-358`: apply the CI move before trying the primary move. -/
def moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping :=
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  match moveOnCI st ti carried ended worked with
  | some next => next
  | none => moveOnPrimary st ti carried ended worked

/-- `step.go` calls `reportCIFix` before classifying the primary report; `ci_fix.go:444-448` matches its run. -/
def repairReportOf (s : State) (t : Task) (r : Report) : Option CIFix :=
  if s.lingers || s.outOfWorkflow || (t.state != TaskRunning && t.state != TaskPassed) then none
  else t.ciFix.filter fun f => CIFix.runsAt t.ciFix f.place r.entry && r.entry == f.entry &&
    r.claim == f.claim && (stepAt t f.place).1.role == r.role

/-- `ci_fix.go:154-174`: after a same-head report, read the rerun or ask for its bound. -/
def checkUnchangedFix (st : Stepping) (t : Task) (f : CIFix) : Stepping := Id.run do
  if f.endHead != f.head || ciHead t != f.head then return st
  let ts := (testedStatesOf st.s.tested t.id f.head).1
  let mut st := st
  for check in f.checks do
    if st.s.told.contains (ciMark st.s t ToldCIFailure f.head check) then continue
    let state := (checkStateOf ts.states check).1
    if state.state == stateYes then continue
    if ciJobFailed state then
      st := ciOwner st t f.head check
    else
      st := askTestingBound st { (default : TestingWait) with
        task := t.id
        entry := f.entry
        completed := st.«at»
        tested := f.head
        fixCheck := check
        generation := st.s.generation }
  return st

/-- `ci_fix.go:176-192`: a rerun bound may tell the owner once for the unchanged task and head. -/
def ciFixBound (st : Stepping) (w : TestingWait) : Stepping := Id.run do
  if !st.s.leavesCI || st.s.outOfWorkflow || st.s.lingers || st.s.generation != w.generation then return st
  let (t, ok) := taskOf st.s.tasks w.task
  if !ok || (t.state != TaskRunning && t.state != TaskPassed) || onMain t || ciHead t != w.tested then return st
  let ts := (testedStatesOf st.s.tested t.id w.tested).1
  if !ts.setKnown || !ts.checks.contains w.fixCheck then return st
  let state := (checkStateOf ts.states w.fixCheck).1
  return if state.state == stateYes then st
    else ciOwner st t w.tested w.fixCheck " Dispatch still has no passing result after the fix."

/-- `ci_fix.go:519-530`: a matching repair report can still be refused before ending its step. -/
def repairReportRefusal (s : State) (t : Task) (f : CIFix) (r : Report) : String × String :=
  let current := ciHead t
  if current == "" || r.commit != current then
    ("HANDOFF_CI_HEAD_CHANGED", s!"Task {t.id} no longer holds repair commit {r.commit}. Complete again at its current head.")
  else if r.returnTo > 0 then
    let words := returnRefusal s.issue t f.place (stepAt t f.place).1.phase r.returnTo
    if words == "" then ("", "") else ("RETURN_REFUSED", words)
  else ("", "")

/-- `ci_fix.go`: the repair spends only the owe for its task, implementation place, and entry. -/
def repairOwedMatch (t : Task) (f : CIFix) (o : Owed) : Bool :=
  o.task == t.id && o.place == f.place && o.entry == f.entry

/-- `ci_fix.go:449-471`: spend the matched repair report, not the primary step's report. -/
def reportCIFix (st : Stepping) (ti : Nat) (t : Task) (f : CIFix) (r : Report) : Stepping := Id.run do
  let head := r.commit
  let report : Handoff := { (default : Handoff) with
    role := r.role
    summary := r.summary
    body := r.body
    head
    verdict := r.verdict
    version := r.version
    session := r.session }
  let mut next := { f with endHead := head, report }
  let mut result := ResultPassed
  if r.verdict == VerdictFail then
    result := ResultFailed
    next := { next with returnTo := earlierCIPlace f.returnTo (if r.returnTo == 0 then f.place else r.returnTo) }
  let mut st := closeOwed (spend st r) (repairOwedMatch t f) Core.Advanced
  let step : StepRecord := { (default : StepRecord) with
    task := t.id
    place := f.place
    role := r.role
    claim := r.claim
    entry := f.entry
    result
    record := r.record
    commit := head
    fixChecks := next.checks }
  st := (emit st { (default : Effect) with kind := EffectEndStep, step }).2
  if st.s.runningAgentsKnown then
    if let some i := st.s.runningAgents.findIdx? (fun a => a.task == t.id && a.place == f.place) then
      st := { st with s.runningAgents := st.s.runningAgents.take i ++ st.s.runningAgents.drop (i + 1) }
  st := { st with s.tasks := putTask st.s.tasks ti { t with ciFix := some next } }
  st := checkUnchangedFix st t next
  return afterCIFix st ti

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
  let current := st.s.tasks.getD ti default
  if let some next := deferCITransition st ti (returnPlace current returnTo) carried worked then return next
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
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report,
                         record := row.record } ended worked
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

def pullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  -- A passed task holds no completion, on main or not: its own pull request's event moves nothing and tells nothing
  -- (`standing` reads a passed task at its implementation step as implementing, while main's engine read it as done,
  -- `record.PhaseAt`, and never raised the event for it).
  if !found || standing (s.tasks.getD ti default) != Implementing || stepsPassed (s.tasks.getD ti default) then
    return (st.s, [])
  let t := s.tasks.getD ti default
  -- The row of the step t stands at, as the settle reads it, and that step's run: another step's completion moves no
  -- step.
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

/-- The task `id` runs at `place` and waits for nothing: the one case where a report behind its role's entry sends
that entry again (LEGION, 2026-12-16 16:31Z, on INFRA-6532's finding that the re-owe reached a task waiting for its
agent while another task held it). A task in any wait — for its agent, its children, an attestation or a join — gets
the refusal alone, and the release of its wait owes a fresh entry. -/
def freeTaskAt (tasks : List Task) (id : String) (place : Int64) : Bool :=
  (taskIndex tasks id).2 && (tasks.getD (taskIndex tasks id).1 default).state == TaskRunning &&
    (tasks.getD (taskIndex tasks id).1 default).wait == "" && (tasks.getD (taskIndex tasks id).1 default).«at» == place

/-- The phase on the line of the run's own task, at the run's place (rule 8c). -/
def entryStepPhase (tasks : List Task) (entry : Run) : Phase :=
  let (i, found) := taskIndex tasks entry.task
  if found then (stepAt (tasks.getD i default) entry.place).1.phase else ""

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

/-- Go's `decideTesting` (`testing.go`): the testing move of the task at `ti`, whose tester's report stands on the check
states, for `cause`; a report taken while its task waits for something of its own, its join, decides nothing and asks
its bound. A wait for the agent reaches no report of its own: rule 9a refuses a report of a task that runs no step
where it stands, which a wait for the agent leaves it. It answers whether it moved the task. -/
def decideTesting (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let (row, entry, ok) := standingTester st.s t
  if !ok then
    return (false, st)
  let head := row.testedHead
  if head == "" then
    if cause == testingCauseReport then
      return (false, tellTestingBoundOnce st t row entry { waitsFor := WaitsForTestedHead, record := row.record })
    return (false, st)
  if t.wait != "" then
    if cause == testingCauseReport then
      return (false, askTestingBound st (testingWaitOf t row entry head))
    return (false, st)
  let (former, observed) := formerHead t row head
  let owesRead := former != "" && !observed && !st.s.leavesCI
  let move := testingMoveOf st.s t row head
  let mut st := st
  if owesRead && (cause == testingCauseReport || cause == CauseHeadMove) then
    st := (emit st { (default : Effect) with kind := EffectReadTestedHead, wait := testingWaitOf t row entry head }).2
  if move.waitsFor != "" then
    if cause == testingCauseReport then
      st := askTestingBound st (testingWaitOf t row entry head)
    return (false, testingWaits st t row entry cause move)
  if move.failing.length > 0 then
    let (failed, main) := failedOnMain st t row
    if main then
      return (false, tellTestingOnMain st t row entry move failed)
  st := settleTesterEvidence st ti row entry (move.failing.length > 0)
  let (word, _) := handoffOf Testing
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := "", summary := row.summary, body := row.report }
  let (ended, worked) := endingOf st.s (st.s.tasks.getD ti default) Testing row entry
  st := { st with s.movedAt := st.«at» }
  if move.failing.length == 0 then
    return (true, moveOn st ti carried ended worked)
  let ended := { ended with why := move.sentence, head := move.head, failing := move.failing }
  return (true, returnWork st ti (namedReturn st.s.issue (st.s.tasks.getD ti default) row) carried move.sentence ended
    worked)

/-- Go's `testingEvent` (`testing.go`) for the task at `ti`: the end of a read and a wait's bound act only on the task
their wait names, while that wait's report still stands (a later run of the step leaves the report as it is); a report
stands through its task's wait for something of its own, its join, which no cause decides, and its bound then tells the
owner once what the task waits for. Go writes this inline in `testingEvent`'s loop; the copy names it so that
`TestingRules` can state it. -/
def testingEventStep (st : Stepping) (ti : Nat) (e : TestingEvent) : Bool × Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let (row, entry, ok) := standingTester st.s t
  if !ok then
    return (false, st)
  if e.cause == CauseHeadUnread || e.cause == CauseWaitBound then
    let w := e.wait
    if w.task != t.id || w.completed != row.completed || w.record != row.record || w.serial != row.serial then
      return (false, st)
  if t.wait != "" then
    if e.cause == CauseWaitBound then
      return (false, tellTestingBoundOnce st t row entry
        { head := row.testedHead, waitsFor := WaitsForTaskWait, recorded := t.wait, bound := true })
    return (false, st)
  return decideTesting st ti e.cause

/-- `ci_fix.go:262-285`: return a blocked merge to its first attester, not to already merged inputs. -/
def ciMergeReturn (st : Stepping) (w : TestingWait) : Stepping := Id.run do
  let (ti, ok) := taskIndex st.s.tasks w.task
  if !ok || st.s.outOfWorkflow || st.s.lingers then return st
  let t := st.s.tasks.getD ti default
  if t.state != TaskRunning || standing t != Merging || implements t || onMain t || ciHead t != w.tested then
    return st
  let (entry, found) := entryRun st.s.runs t.id t.«at» Merger
  let place := ciAttestingPlace t
  if !found || entry.entry != w.entry || place == 0 then return st
  let told := (ciFailures st.s t ++ [""]).foldl (fun marks check =>
    putTold marks (ciMark st.s t ToldCIAttester w.tested check)) st.s.told
  let st := mootOwed { st with s.told := told } (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
  let step : StepRecord := { (default : StepRecord) with
    task := t.id
    place := t.«at»
    role := Merger
    claim := entry.claim
    entry := entry.entry
    result := ResultFailed
    commit := w.tested }
  let st := (emit st { (default : Effect) with kind := EffectEndStep, step }).2
  return wakeCIAttester st ti t place (s!"Task {t.id} cannot merge at {w.tested}: {w.reason}. Investigate and name only the affected inputs in a failed attestation.")

/-- `ci_fix.go:313-319`. -/
def ciReviewHead (fixHead endHead current : String) : String :=
  if endHead != "" && endHead != current && fixHead != current then "" else fixHead

/-- `ci_fix.go:321-349`: decide the completed review at its pinned head. -/
def ciReviewResult (st : Stepping) (task : String) : Stepping := Id.run do
  let (ti, ok) := taskIndex st.s.tasks task
  if !ok || st.s.lingers || st.s.outOfWorkflow then return st
  let t := st.s.tasks.getD ti default
  let some f := t.ciFix | return st
  if t.state != TaskRunning || t.wait != "" || standing t != Reviewing then return st
  let row := rowAt st.s.rows t.id t.«at» Reviewer
  if row.completed == 0 || row.decision.state == "" || row.decision.head != ciReviewHead f.head f.endHead (ciHead t) then
    return st
  let report : Handoff := {
    word := (handoffOf Reviewing).1
    role := row.role
    version := row.version
    session := row.session
    head := row.commit
    summary := row.summary
    body := row.report
    verdict := row.verdict }
  let entry := (entryRun st.s.runs t.id t.«at» Reviewer).1
  let (ended, worked) := endingOf st.s t Reviewing row entry
  if row.decision.state == DecisionApproved then
    let (approved, st) := approveAttestation st t row
    return if approved then moveOn st ti report ended worked else st
  if row.decision.state == DecisionChangesRequested then
    let report := { report with summary := goTrimSpace (report.summary ++ "\n" ++ row.decision.body) }
    return returnWork st ti row.returnTo report row.decision.body ended worked
  return st

/-- `ci_fix.go:404-422`. -/
def ciStepReturn (st : Stepping) (w : TestingWait) : Stepping := Id.run do
  let (ti, ok) := taskIndex st.s.tasks w.task
  if !ok || st.s.outOfWorkflow || st.s.lingers then return st
  let t := st.s.tasks.getD ti default
  let (step, ok) := stepAt t t.«at»
  if !ok || t.ciFix.isNone || w.number ≤ 0 || w.number ≥ t.«at» then return st
  let (entry, found) := entryRun st.s.runs t.id t.«at» step.role
  if !found || entry.entry != w.entry then return st
  let carried : Handoff := { (default : Handoff) with role := step.role, summary := w.reason }
  let worked := (endingOf st.s t step.phase (rowAt st.s.rows t.id t.«at» step.role) entry).2
  return (deferCITransition st ti w.number carried { worked with claim := entry.claim }).getD st

/-- `ci_fix.go:297-311`: record failures of already merged inputs as defects. -/
def ciMergedDefects (st : Stepping) (t : Task) (r : Report) : Bool × Stepping := Id.run do
  let mut st := st
  let mut all := true
  for id in r.failedTasks do
    let (input, ok) := taskOf st.s.tasks id
    if !ok || !onMain input then
      all := false
      continue
    let body := s!"Task {t.id} reported a CI failure of input {id}, which is already on main." ++
      ciReportText { (default : Handoff) with role := r.role, summary := r.summary, body := r.body }
    let message : Message := { (default : Message) with role := r.role, body }
    let step : StepRecord := { (default : StepRecord) with commit := r.commit }
    st := (emit st { (default : Effect) with kind := EffectCIMergedDefect, message, step }).2
    let notice : Notice := { (default : Notice) with
      to := st.s.owner
      kind := "defect-reported"
      task := t.id
      place := t.«at»
      why := body }
    st := (emit st { (default : Effect) with kind := EffectNotice, notice }).2
  return (all, st)

def reportCIMergedDefects (st : Stepping) (t : Task) (r : Report) : Bool × Stepping :=
  if ciInputFailure st.s t r then ciMergedDefects st t r else (false, st)

/-- A marked CI input failure keeps the verdict in the report rather than handing it to a serial check decision. -/
def reportTesterRecord (ciFail : Bool) (t : Task) (r : Report) (reported : Phase) (row : Row)
    (kept : List Attestation) : Row × List Attestation :=
  if ciFail then
    ({ row with serial := 0, serialKnown := false, returnTo := 0, testedHead := "" }, kept)
  else testerRecord t r reported row kept

/-- Go's `testingEvent` (`testing.go`) up to its drop: each task's step (`testingEventStep`) in task order, and the
attestations settled where a decision moved a task. Go writes this inline in `testingEvent`; the copy names it so that
`TestingRules.wait_bound_drops_its_wait` reads the drop alone. -/
def testingDecisions (s : State) («at» : Core.Time) (e : TestingEvent) : Stepping := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  st := settleCI st
  let mut moved := false
  for ti in [0:st.s.tasks.length] do
    let (decided, next) := testingEventStep st ti e
    st := next
    if decided then
      moved := true
  if moved || st.s.leavesCI then
    st := settleAttestations st
  return st

/-- `testing.go:366-405`: repair commands take their own branch before testing decisions. -/
def testingDispatch (s : State) («at» : Core.Time) (e : TestingEvent) : Stepping :=
  let init : Stepping := { s, effects := [], «at» }
  if e.cause == CauseMergeReturn then ciMergeReturn init e.wait
  else if e.cause == CauseCIReview then ciReviewResult init e.wait.task
  else if e.cause == CauseCIStepReturn then ciStepReturn init e.wait
  else testingDecisions s «at» e

/-- A testing wait bound drops the matching wait after it decides (`testing.go:407-409`). -/
def testingEvent (s : State) («at» : Core.Time) (e : TestingEvent) : State × List Effect :=
  let st := testingDispatch s «at» e
  let st := if e.cause == CauseWaitBound then
    let st := if e.wait.fixCheck != "" then ciFixBound st e.wait else st
    { st with s.waitBounds := st.s.waitBounds.filter (· != e.wait) }
  else st
  (st.s, st.effects)

def branchOnlyImplementation (s : State) (t : Task) : Bool :=
  s.leavesCI && s.attests && t.id != "" && !merges t && s.pullRequest.state == "" && t.pullState == "" &&
    (t.branchHeadKnown || t.branchHead != "")

def branchCompletionChanged (s : State) (t : Task) (r : Report) : Bool :=
  branchOnlyImplementation s t && (t.branchHead == "" || t.branchHead != r.commit)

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
  if let some f := repairReportOf s t r then
    let (code, words) := repairReportRefusal s t f r
    if code == "HANDOFF_CI_HEAD_CHANGED" then return refuse st 409 code words
    if code != "" then return refuseSpent st r code words
    return settleStep (settleCI (reportCIFix st ti t f r))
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
      let owed : Owe := { (default : Owe) with
        claim := r.claim, role := entry.role, task := entry.task, place := entry.place,
        phase := entryStepPhase s.tasks entry, entry := entry.entry, movedBack := entry.movedBack }
      if freeTaskAt s.tasks entry.task entry.place then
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
  if current && stands == Implementing && branchCompletionChanged s t r then
    return refuse st 409 "HANDOFF_BRANCH_HEAD_CHANGED"
      (s!"Task {t.id} no longer holds completion commit {r.commit}. Complete again at its current branch head.")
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
  -- Rule 16: a rating refuses nothing; rule 17 writes it only when the report ends the retro.
  let endsRetro := current && stands == Retro

  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  let ciFail := ciInputFailure st.s t r
  let statesRecord := statesDecide r && reported == Testing && !ciFail
  let (recorded, kept) := reportTesterRecord ciFail t r reported row kept
  row := recorded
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
  let (ended, worked) := endingOf s t stands row entry
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if branchOnlyImplementation s t || appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if stands == Testing && statesRecord then
      st := (decideTesting st ti testingCauseReport).2
    else if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      let (mergedDefects, next) := reportCIMergedDefects st t r
      st := if mergedDefects then moveOn next ti carried ended { worked with result := ResultFailed }
        else returnWork next ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := if t.ciFix.isSome then ciReviewResult st t.id else settleRound st ti row before «at» carried ended worked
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
    let (holds, st') := holdsStart st t w.start.movedBack w.start.report default w.start.reason
    st := st'
    if holds then
      st := rememberHeldRetroAgent st t.id
      continue
    let t := st.s.tasks.getD ti default
    st := enterReady st t step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
      w.start.fresh
  return (st.s, st.effects)

/-- Go's `awaitAgent` (`agent_wait.go`), the core's answer to a start the engine hands it (its `Start`
door), free or busy. Its guard: the start's task runs at its place and waits neither for its attestation,
which its own step no longer runs for, nor at a verifying, which holds it in place of that wait, and the
step there is the start's Role, Phase and Claim; where a
valid core-owned wait of that task, place and Generation stands, nothing changes. Where the core already
owes a start of that task at that place and role on that claim, nothing changes either: that owe is the
live start, and judging it again would send the same work twice. Otherwise the core decides as a move's
entry decides (`enter`): where no claim of the agent holds it and no earlier waiter does (`agentBusy`), it
owes the start at once, as the release of its wait owes it (`agentAvailable`: `enterReady` with
`fromAgentWait`); else it waits for the agent as before. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t start.place
  if !ok || t.«at» != start.place || t.state != TaskRunning || t.wait == WaitAttestation ||
      t.wait == WaitVerifying || step.role != start.role ||
      step.phase != start.phase || claimOf s t start.place != start.claim then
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

def backwardToAttester (attests : Bool) (t : Task) (b : Backward) : Bool :=
  attests && b.role == Merger && b.to == Implementing && b.returnTo == 0 &&
    actStanding t == Merging && !implements t

def backwardWaitsForFix (t : Task) (target : Int64) : Bool :=
  t.id != "" && t.ciFix.isSome && isStepPlace t target

def currentBackwardMerger (s : State) (t : Task) (b : Backward) (entry : Run) : Bool :=
  !s.outOfWorkflow && entry.entry > 0 && (b.entry == 0 || b.entry == entry.entry) &&
    s.openRuns.any (fun r => r.generation == s.generation && r.task == t.id && r.place == t.«at» &&
      r.role == Merger && r.claim == entry.claim && r.entry == entry.entry)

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
  else if backwardToAttester s.attests t b then
    let pr := s.pullRequest
    if pr.state != PullRequestOpen || pr.head == "" then
      .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardNoOpenPullWords t.id s.issue }
    else if !currentBackwardMerger s t b (backwardEntry s t b.role).1 then
      .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardMergerEntryWords t.id s.issue }
    else if t.pullState != PullRequestOpen || pr.number <= 0 || pr.number != t.pullNumber ||
        pr.repo != t.pullRepo || pr.head != t.pullHead then
      .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardMergerPullWords t.id s.issue }
    else .applied ti target
  else if backwardWaitsForFix t target && (!(backwardEntry s t b.role).2 || s.outOfWorkflow) then
    .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardFixEntryWords t.id s.issue }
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
    else
      let ciPlace := if backwardToAttester s.attests t b then ciAttestingPlace t else 0
      if ciPlace > 0 && ciPlace < t.«at» then backwardGuard s b ti ciPlace []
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
  let entry := (backwardEntry s t b.role).1
  if backwardToAttester s.attests t b then
    ciMergeReturn st { (default : TestingWait) with task := t.id, entry := entry.entry, tested := t.pullHead, reason := b.reason }
  else if backwardWaitsForFix t target then
    ciStepReturn st { (default : TestingWait) with task := t.id, entry := entry.entry, number := target, reason := b.reason }
  else
    let stands := actStanding t
    let here := (stepAt t t.«at»).1
    let ending := endingOf s t stands (rowAt s.rows t.id t.«at» here.role) entry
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

/-- `settle.go:197-200`: a running or passed task can still run its CI repair at another place. -/
def activeCIRun (s : State) (t : Task) (r : OpenRun) : Bool :=
  !s.lingers && !s.outOfWorkflow && (t.state == TaskRunning || t.state == TaskPassed) &&
    CIFix.runsAt t.ciFix r.place r.entry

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
      if activeCIRun s t r then false
      else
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

/-- Go's `settle` (`settle.go`): where no task verifies, the end of each wait for a verifying (`releaseVerifying`)
first, then the attestation settle and the passes after it. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (settleCI (releaseVerifying st))) none)))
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
  else if e.kind == EventTesting then testingEvent s e.«at» e.testing
  else if e.kind == EventBackward then backward s e.«at» e.backward
  else if e.kind == EventRetry then retry s e.«at» e.retry
  else if e.kind == EventWorkerLost then workerLost s e.«at» e.workerLost
  else (s, [])

end Workflow
