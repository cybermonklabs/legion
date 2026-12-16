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

def rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) : Stepping :=
  if !st.s.runningAgentsKnown || t.id == "" || claim == "" || step.owner || step.phase == Merging then st
  else
    let a := agentOfStep step claim
    let occupant : AgentOccupant := { task := t.id, agent := a.planned, claimAgent := a.claim, childrenHeld := false }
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

/-- Go's `setAgentWaitFresh`: the start the agent wait `episode` holds begins a new session (design row 4). -/
def setAgentWaitFresh (st : Stepping) (episode : Core.EffectID) : Stepping := Id.run do
  let mut i := 0
  for w in st.s.agentWaiters do
    if w.episode == episode then
      return { st with s.agentWaiters := st.s.agentWaiters.set i { w with start.fresh := true } }
    i := i + 1
  return st

/-- Go's `setChildrenWaitFresh`: the start the wait on open children holds for `task` begins a new session
(design row 4). The core never resumes that start; the runner does, once the children close, and reads this. -/
def setChildrenWaitFresh (st : Stepping) (task : String) : Stepping :=
  if st.s.childrenWait.owner == task then { st with s.childrenWait.fresh := true } else st

def agentWaitReady (s : State) (index : Nat) : Bool := Id.run do
  let w := s.agentWaiters.getD index default
  let (ti, ok) := taskIndex s.tasks w.task
  if !ok || (s.tasks.getD ti default).state != TaskRunning || w.childrenHeld ||
      (s.tasks.getD ti default).agentHeldByChildren then return false
  let identity : AgentIdentity := { planned := w.agent, claim := w.claimAgent }
  if agentRunning s w.task identity then return false
  for earlier in s.agentWaiters.take index do
    if earlier.generation != s.generation || earlier.childrenHeld || invalidAgentWait s earlier != "" then continue
    let (ti, ok) := taskIndex s.tasks earlier.task
    if ok && (s.tasks.getD ti default).state == TaskRunning && !(s.tasks.getD ti default).agentHeldByChildren &&
        agentsMatch identity { planned := earlier.agent, claim := earlier.claimAgent } then return false
  return true

def agentBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Bool := Id.run do
  if t.id == "" || claim == "" || step.phase == Merging || step.owner then
    return false
  let identity := agentOfStep step claim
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

def takesMergeAtMove (s : State) : Bool :=
  s.pullRequest.state == PullRequestMerged && !s.pullRequest.mergedIntoIssueBase && !s.closeHeld

def takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) : Stepping := Id.run do
  let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
  let (ti, _) := taskIndex st.s.tasks t.id
  let mut st := { st with s.mergerOwed := ran && entry.given,
                          s.tasks := putTask st.s.tasks ti { t with state := TaskVerifying } }
  st := tellEnded st ended
  return (emit st { (default : Effect) with
    kind := EffectTakeMerge
    step := { (default : StepRecord) with task := t.id, place := t.«at», role := step.role, claim }
    merge := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2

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
  if step.phase == Merging && takesMergeAtMove st.s then
    return takeMerge st t step claim ended
  if step.phase == Merging && st.s.pullRequest.state == PullRequestMerged && st.s.pullRequest.mergedIntoIssueBase then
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
  if step.phase == Merging && st.s.pullRequest.state == PullRequestMerged && !st.s.pullRequest.mergedIntoIssueBase then
    st := (emit st { (default : Effect) with
      kind := EffectTellCloseHolds
      merge := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2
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

/-- Go's `resetReruns`: the step of the task at `ti` passed, so the count of its runs again in a row starts
over (design row 4: a pass of the step sets it to 0). -/
def resetReruns (st : Stepping) (ti : Nat) : Stepping :=
  { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with reruns := 0 } }

/-- Go's `moveOn`: the run of the step it left ends as `worked` says, passed unless the caller named
another result (failed, for a failure no return can take back, `defectOf`). The task's count of runs again
is 0 after it, whether the task moves to its next place, is done, or waits for attestation. -/
def moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
  let st := resetReruns st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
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

/-- Go's `oweFreshFrom`: the last start of `id` from `from` on (`owe_task`, `await_agent` or `await_children`)
begins a new session (design row 4); with it, the episode of an agent wait that holds it, and whether the wait
on open children holds it. -/
def oweFreshFrom (effects : List Effect) («from» : Nat) (id : String) :
    List Effect × Option Core.EffectID × Bool := Id.run do
  let mut found : Option Nat := none
  let mut i := 0
  for e in effects do
    if i >= «from» && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren) &&
        e.owe.task == id then
      found := some i
    i := i + 1
  match found with
  | none => return (effects, none, false)
  | some at_ =>
    let e := effects.getD at_ default
    return (effects.set at_ { e with owe.fresh := true }, if e.kind == EffectAwaitAgent then some e.id else none,
      e.kind == EffectAwaitChildren)

/-- Go's `rerunTells`, design row 4: where the step at `t`'s place ran `again`, the deployment's
`rerunFreshAfter` H is above 0 and `t.reruns` reaches H, the run again starts a fresh agent and its owner is
told; where it reaches 2H, the controller is told. Where the owner works the step, the controller is told at
H instead, and nothing more at 2H (LEGION's call; the sheet's settled question 6). -/
def rerunTells (s : State) (t : Task) (again : Bool) : Bool × List Effect :=
  let h := s.rerunFreshAfter
  let step := (stepAt t t.«at»).1
  let notice (to kind why : String) : Effect := { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with to, kind, task := t.id, place := t.«at», role := step.role, why } }
  let fresh := rerunFreshWords s.issue t.id t.«at» step.role t.reruns
  let still := rerunControllerWords s.issue t.id t.«at» step.role t.reruns
  if !again || h <= 0 then (false, [])
  else if t.reruns == h then
    if step.owner then (true, [notice "" NoticeRerunController fresh])
    else (true, [notice s.owner NoticeRerunFresh fresh])
  else if t.reruns == 2 * h && !step.owner then (false, [notice "" NoticeRerunController still])
  else (false, [])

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

/-- Go's `onMain`: `t`'s work is on main: its line holds its own merge, and it is done. -/
def onMain (t : Task) : Bool :=
  isDone t && merges t

/-- Go's `returnable`: an input a failure can send back (design row 1 of INFRA-3570): it passed, or it
is done with no merge of its own, so its work reaches main only through the tasks that read it. -/
def returnable (t : Task) : Bool :=
  t.state == TaskPassed || isDone t && !merges t

/-- Go's `returnInput`: the input `id` goes back to `place`, its last implementing place, running, its
Pass raised, a round counted on it where `counts`, and that place entered moved back with `reason`,
its owed start carrying `why`. -/
def returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (counts : Bool)
    (carried : Handoff) (reason : String) : Stepping := Id.run do
  let mut st := st
  let (ii, _) := taskIndex st.s.tasks id
  let mut input := st.s.tasks.getD ii default
  let «from» := input.«at»
  input := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1, reruns := 0 }
  let mut tells : List Effect := []
  if counts then
    let (counted, told) := countRound st.s input (ownPull input) «from»
    input := counted
    tells := told
  st := { st with s.tasks := putTask st.s.tasks ii input }
  let owed := st.effects.length
  st := enter st input true carried reason default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  for e in tells do
    st := (emit st e).2
  return st

/-- Go's `returnInputs`: each input of `ids` that may go back (`returnable`) and has an implementing
place returns there (`returnInput`), its owed start carrying `base` with its id and passed head, and a
round counted on it where `round` or it was done. -/
def returnInputs (st : Stepping) (ids : List String) (base : FailedInput) (round : Bool) (carried : Handoff)
    (reason : String) : Stepping := Id.run do
  let mut st := st
  for id in ids do
    let (ii, _) := taskIndex st.s.tasks id
    let input := st.s.tasks.getD ii default
    let place := lastImplementation input
    if !returnable input || place == 0 then
      continue
    st := returnInput st id place { base with input := id, head := input.passedHead } (round || isDone input) carried
      reason
  return st

def returnAttested (st : Stepping) (ti : Nat) (carried : Handoff) (round : Bool) : Bool × Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t t.«at»).length == 0 then
    return (false, st)
  let role := (stepAt t t.«at»).1.role
  let row := rowAt st.s.rows t.id t.«at» role
  let (entry, _) := entryRun st.s.runs t.id t.«at» role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length == 0 then
    return (true, st)
  st := waitAttestation st ti
  for id in failed do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  st := returnInputs st failed { (default : FailedInput) with
    task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } round carried ""
  return (true, st)

/-- Go's `failedFix`: the step `t` stands at is of the type implementation, so a failure there is a
failed fix. -/
def failedFix (t : Task) : Bool :=
  (stepAt t t.«at»).1.implements

/-- Go's `returnPlace`: the place a fail of `t`'s step returns the work to, and whether that return
counts a round: `returnTo` where the report names a step, not counted; else the first step before it
of the type implementation (`returnTarget`), counted where `t`'s own step is of that type (a failed
fix, design row 5 of INFRA-3570); else the step itself, which runs again, counted. -/
def returnPlace (t : Task) (returnTo : Int64) : Int64 × Bool :=
  if returnTo > 0 then (returnTo, false)
  else
    let target := returnTarget t
    if target != 0 then (target, failedFix t) else (t.«at», true)

/-- Go's `defectOf`: the defect a failure of `t`'s step records where no return can take its work
back, and whether it is one: `t` implements nothing, its step attests, and either its run attests no
input and the report names no step, or each input the failure failed is on main (done, with its own
merge). -/
def defectOf (s : State) (t : Task) (returnTo : Int64) : String × Bool := Id.run do
  let (step, ok) := stepAt t t.«at»
  if implements t || !ok || !step.attests then
    return ("", false)
  let summary := (rowAt s.rows t.id t.«at» step.role).summary
  if (attestedInputs s t t.«at»).length == 0 then
    return (noInputDefectWords s.issue t.id t.«at» step.role summary, returnTo == 0)
  let (entry, _) := entryRun s.runs t.id t.«at» step.role
  let failed := failedInputs s t t.«at» entry.entry
  for id in failed do
    let (input, found) := taskOf s.tasks id
    if !found || !onMain input then
      return ("", false)
  return (doneInputsDefectWords s.issue t.id t.«at» step.role summary failed, failed.length > 0)

/-- Go's `recordDefect` (LEGION, 22:33Z): a defect is recorded once. While a defect with the same
`{Task, Place, Why}` waits for its next change to start (`openDefects`), a second failure records
nothing new. -/
def recordDefect (st : Stepping) (d : Defect) : Stepping :=
  if st.s.openDefects.contains d then st
  else
    let st := (emit st { (default : Effect) with kind := EffectRecordDefect, defect := d }).2
    { st with s.openDefects := st.s.openDefects ++ [d] }

def returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let (why, isDefect) := defectOf st.s (st.s.tasks.getD ti default) returnTo
  if isDefect then
    let t := st.s.tasks.getD ti default
    let st := recordDefect st { task := t.id, place := t.«at», why }
    return moveOn st ti carried ended { worked with result := ResultFailed }
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttested st ti carried round
  if returned then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let (target, counts) := returnPlace t returnTo
  if target == 0 then
    return st
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  let «from» := t.«at»
  let again := target == «from»
  t := { t with «at» := target, pass := t.pass + 1, reruns := if again then t.reruns + 1 else 0 }
  let mut tells : List Effect := []
  if round || counts then
    let (counted, told) := countRound st.s t st.s.pullRequest «from»
    t := counted
    tells := told
  st := { st with s.tasks := putTask st.s.tasks ti t }
  let owed := st.effects.length
  st := enter st t true carried reason ended
  let (fresh, rerunTold) := rerunTells st.s t again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed t.id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st t.id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- Go's `endOpenRuns` (LEGION, 22:33Z): each open run of task `id`, of any entry and generation, ends
failed, returning to `target` where it is at `place` and to no step elsewhere, and leaves the open runs. -/
def endOpenRuns (st : Stepping) (id : String) (place target : Int64) : Stepping := Id.run do
  let mut st := st
  for r in st.s.openRuns do
    if r.task == id then
      st := (emit st { (default : Effect) with
        kind := EffectEndStep
        step := { (default : StepRecord) with
          task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
          result := ResultFailed, returnedTo := if r.place == place then target else 0,
          generation := r.generation } }).2
  return { st with s.openRuns := st.s.openRuns.filter (·.task != id) }

/-- Go's `undelivered`: a start of task `id` is owed and not yet delivered: an owed task waits for its
delivery, or an agent wait holds its start. -/
def undelivered (s : State) (id : String) : Bool :=
  s.owed.any (·.task == id) || s.agentWaiters.any (·.task == id)

/-- Go's `repeatHeadFailed` (design row 1 of INFRA-3570; LEGION, 00:01Z): a `head_failed` at the head of
`t`'s last return makes no second return: no move, no round, no run again, no moot, and no run ends. The
checks it names that the last return did not carry (`newly`) still reach the work. They join
`t.lastReturn.failing` (the union, in order). Where `t` implements, that work is `t`; otherwise it is each
of `t`'s inputs that runs. For each, where its start is not yet delivered, the core emits nothing more: the
runner delivers that start naming `t.lastReturn.failing`, because a start the carrier already queued stays
queued (`apply.go:410` at `b833e401` deletes only the kept row). Otherwise the claim of the step it stands at is told
the newly failing checks, and the fix under way is not restarted. -/
def repeatHeadFailed (s : State) («at» : Core.Time) (ti : Nat) (t : Task) (hf : HeadFailed) :
    State × List Effect := Id.run do
  let newly := hf.failing.filter (fun c => !t.lastReturn.failing.contains c)
  if newly.isEmpty then
    return (s, [])
  let t := { t with lastReturn := { t.lastReturn with failing := t.lastReturn.failing ++ newly } }
  let mut st : Stepping := { s := { s with tasks := putTask s.tasks ti t }, effects := [], «at» }
  let more := headFailedMoreWords s.issue t.id hf.head newly
  let work := if implements t then [t.id] else
    (implementationInputs s.tasks t).filter (fun id => (taskOf s.tasks id).1.state == TaskRunning)
  for id in work do
    let u := (taskOf st.s.tasks id).1
    if !undelivered st.s id then
      st := (emit st { (default : Effect) with
        kind := EffectTell
        tell := { claim := claimOf st.s u u.«at», role := (stepAt u u.«at»).1.role, task := u.id, why := more } }).2
  return (st.s, st.effects)

/-- Go's `headFailed` (design row 1 of INFRA-3570): a check of CI or the merge failed at the head of
task `hf.task`. It changes nothing where that task is none of the state's, the tree lingers, the head
is not the task's own pull request's head (stale), or the task does not run or wait for attestation
at a step of its line. At the head of the task's last return it makes no second return
(`repeatHeadFailed`; LEGION, 00:01Z). A task that implements goes back as a failed step that names no
step does (`returnPlace`, its first implementation step), counted, its passed head cleared; where that is
its own place, the step runs again, which counts toward `rerunFreshAfter` (design row 4; LEGION, 21:28Z).
A task that implements nothing, where every task it reads is on main, records a defect (once:
`recordDefect`) and is cancelled with the defect as the reason (R16's disposition, which the runner
carries out): not merged and with no pass. Otherwise it waits, passed, with its join cleared, so the settle
joins it again once its inputs passed and reruns it from its first attesting step, and each input that may
go back returns, counted. A return records its head and failing checks (`lastReturn`). In every case but
the repeat, each open run of the task, of any entry, ends (`endOpenRuns`; LEGION, 22:33Z). -/
def headFailed (s : State) («at» : Core.Time) (hf : HeadFailed) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks hf.task
  let t := s.tasks.getD ti default
  if !found || s.lingers || hf.head == "" || hf.head != t.pullHead ||
      !(t.state == TaskRunning || t.state == TaskPassed) || !(stepAt t t.«at»).2 then
    return (s, [])
  if t.lastReturn.head == hf.head then
    return repeatHeadFailed s «at» ti t hf
  let why := headFailedWords s.issue t.id hf
  let returned : HeadReturn := { head := hf.head, failing := hf.failing }
  let mut st : Stepping := { s, effects := [], «at» }
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  if implements t then
    let (target, _) := returnPlace t 0
    let again := target == t.«at»
    let (counted, tells) := countRound st.s
      { t with «at» := target, state := TaskRunning, wait := "", pass := t.pass + 1, passedHead := "",
               reruns := if again then t.reruns + 1 else 0, lastReturn := returned } (ownPull t)
      t.«at»
    st := { st with s.tasks := putTask st.s.tasks ti counted }
    let owed := st.effects.length
    st := enter st counted true default why default
    let (fresh, rerunTold) := rerunTells st.s counted again
    if fresh then
      let (effects, waited, held) := oweFreshFrom st.effects owed t.id
      st := { st with effects }
      if let some episode := waited then st := setAgentWaitFresh st episode
      if held then st := setChildrenWaitFresh st t.id
    for e in tells ++ rerunTold do
      st := (emit st e).2
    st := endOpenRuns st t.id t.«at» target
    return (st.s, st.effects)
  let inputs := implementationInputs s.tasks t
  if inputs.all (fun id => onMain (taskOf s.tasks id).1) then
    let defectWhy := headFailedDefectWords s.issue t.id hf
    st := recordDefect st { task := t.id, place := t.«at», why := defectWhy }
    let cancelled := { t with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] }
    st := { st with s.tasks := putTask st.s.tasks ti cancelled }
    st := (emit st { (default : Effect) with
      kind := EffectCancelTask, defect := { task := t.id, place := t.«at», why := defectWhy } }).2
    st := endOpenRuns st t.id t.«at» 0
    return (st.s, st.effects)
  let waiting := { t with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [], lastReturn := returned }
  st := { st with s.tasks := putTask st.s.tasks ti waiting }
  st := returnInputs st inputs { (default : FailedInput) with task := t.id, place := t.«at» } true default why
  st := endOpenRuns st t.id t.«at» 0
  return (st.s, st.effects)

def settleRound (st : Stepping) (ti : Nat) (row : Row) (before : Round) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return st
    return returnWork st ti 0 carried r.body true ended worked
  else if r.outcome == .roundApproved then
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return st
    return moveOn st ti carried ended worked
  else if r.outcome == .roundStuck then
    if r.cause == .stuckMergeState then
      return tellStuckMergeState st t row r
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

def settleAttestations (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready && (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t then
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
    if !implements t && (rejected || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

def pullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !p.own then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if row.commit == pr.head then
    if !s.lingers && letsImplementationMove pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  if r.returnTo < 0 then
    return refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo)
  let (a, ok) := appliedOf s.applied r.key
  if ok then
    if a.report == r.body then
      return (s, [])
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  if r.write == WriteKeyReused then
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  else if r.write == WriteFailed then
    return refuse st 502 "DISPATCH_WRITE_FAILED" (writeFailedWords s.issue)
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
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s.tasks stands r.role then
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
      if owes s.owed r.claim entry then
        st := (emit st { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
      else
        st := owe st EffectOweEntry owed
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  let current := reported == stands && (stands != StepPhase || runsAt s.tasks StepPhase r.role)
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
    else if letsImplementationMove pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" (stands == StepPhase && reviewFails t) ended worked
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

def agentWaitsWithdrawn (s : State) (at_ : Core.Time) (generation : Int64)
    (by_ : Core.Withdrawal) : State × List Effect := Id.run do
  if by_ != Core.RunEnd && by_ != Core.Backlog && by_ != Core.ProjectPause then return (s, [])
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  let mut i := 0
  for _ in s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    if w.episode != 0 && w.generation == generation then st := mootAgentWait st i by_
    else i := i + 1
  return (st.s, st.effects)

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
    let owed := st.effects.length
    st := enterReady st t step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
    if w.start.fresh then st := { st with effects := (oweFreshFrom st.effects owed t.id).1 }
  return (st.s, st.effects)

/-- Go's `awaitAgent` (`agent_wait.go`). -/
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
    if r.entry > 0 then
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

/-- Go's `settle` (`settle.go`). -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none))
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
  else if e.kind == EventAgentWaitsWithdrawn then agentWaitsWithdrawn s e.«at» e.agentGeneration e.agentWithdrawal
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settle s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else if e.kind == EventHeadFailed then headFailed s e.«at» e.headFailed
  else (s, [])

/-- Go's `Recorded`. -/
def recorded (s : State) (r : Report) : Bool :=
  let (a, ok) := appliedOf s.applied r.key
  ok && a.report == r.body || !ok && r.write != WriteKeyReused && r.write != WriteFailed && recoversByReceipt s r

end Workflow
