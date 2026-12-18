import Cores.Workflow.NoObsoleteHold

/-!
# The seven obsolete holds as they stood: the step the planted faults run

LEGION's decision of 2026-12-17 22:45Z removed seven holds from the workflow copy (INFRA-3570 R29, R37, R41, R42).
Each `Faults/Hold*.lean` puts one back and refutes `NoObsoleteHold`'s guarantee. This module holds the step they run,
`stepToday`: the copy's step with today's rules put back on the paths a hold acted on, as they stood at `324e7d84`
(`Step.lean`, `Tree.lean`), reading today's loader inputs from `TreeToday`, which the copy's `State` no longer has:

- the lingering tree (`lingers`, `mergeCannotLand`): every settle pass but the run end stops, the run end also ends a
  run of a tree that lingers, the hand-on starts no held start, and a pull request event moves nothing;
- a start held at the retro, or at the merge outside a retro, while an issue is beneath (`beneath`), a root rests on
  the issue's approval (`resting`) or a Dispatch child is open (`openChildren`): the task stands `held_for_children`
  (`retroHoldOf`, `holdRetro`), and the settle's release pass holds it again while the hold still holds;
- a phase's start held while Dispatch shows an open child, on a plan of one task: the task stands `awaiting_children`
  (`childrenHold`, `awaitChildren`);
- a held start whose task's start the loader marks held by children (`childrenHeld`, today's
  `record.StartHeldByChildren`) is never ready, and is no earlier waiter in the queue;
- the release of a held retro waits while the tree waits for its promotion (`treeWaits`).

The hold is the task's state, or the start not made; today's notices of the holds and their told record
(`retroHeldTold`, `childrenWait`) carry no hold, so `stepToday` leaves them out. A report, a hand-off, a delivery and a
settle-start run the copy's step: a planted fault needs one path that puts the hold back. The `held` state (hold 7)
was never the core's to set: the engine wrote it on a failed claim, so its plant is the loader's contract
(`Faults/HoldHeldState.lean`).
-/

namespace Workflow.Faults.HoldsToday

open Workflow Workflow.NoObsoleteHold

/-- Today's loader inputs of the seven holds. -/
structure TreeToday where
  lingers : Bool := false
  mergeCannotLand : Bool := false
  beneath : List String := []
  resting : List String := []
  openChildren : List String := []
  treeWaits : Bool := false
  childrenHeld : List String := []

def TaskHeldForChildren : TaskState := "held_for_children"
def TaskAwaitingChildren : TaskState := "awaiting_children"
def EffectAwaitChildren : EffectKind := "await_children"

/-- Today's `heldBefore`: the retro, or the merge of a line with no retro. -/
def heldBefore (t : Task) : Bool :=
  let phase := (stepAt t t.«at»).1.phase
  phase == Retro || phase == Merging && !(t.line.any fun step => step.phase == Retro)

/-- Today's `retroHoldOf`, its holding answer: the task stands where a hold acts, and an issue is beneath it, a root
rests on its approval, or a Dispatch child of it is open. -/
def retroHolds (tr : TreeToday) (t : Task) : Bool :=
  heldBefore t && (tr.beneath.length > 0 || tr.resting.length > 0 || tr.openChildren.length > 0)

/-- Today's `holdRetro`: the task stands held for its children; the ended phase is told. -/
def holdRetro (st : Stepping) (ti : Nat) (t : Task) (ended : Notice) : Stepping :=
  tellEnded { st with s.tasks := putTask st.s.tasks ti { t with state := TaskHeldForChildren } } ended

/-- Today's `openChildHolds`. -/
def openChildHolds (p : Phase) : Bool :=
  p == Planning || p == Implementing || p == Testing || p == Reviewing || p == StepPhase || p == Accepting

/-- Today's `childrenHold`, with no children wait recorded (`childrenWait.start` empty). -/
def childrenHold (tr : TreeToday) (st : Stepping) (t : Task) («from» : Phase) : Bool :=
  let merged := st.s.pullRequest.state == PullRequestMerged && !st.s.pullRequest.mergedIntoIssueBase
  tr.openChildren.length > 0 && openChildHolds «from» && openChildHolds (stepAt t t.«at»).1.phase && !merged &&
    st.s.tasks.length <= 1

/-- Today's `awaitChildren`: the task stands awaiting its children, the start it holds is the `await_children`
effect, and the ended phase is told. -/
def awaitChildren (st : Stepping) (ti : Nat) (t : Task) (movedBack : Bool) (carried : Handoff) : Stepping :=
  let step := (stepAt t t.«at»).1
  let st := { st with s.tasks := putTask st.s.tasks ti { t with state := TaskAwaitingChildren } }
  (emit st { (default : Effect) with
    kind := EffectAwaitChildren
    owe := { (default : Owe) with
      claim := claimOf st.s t t.«at», role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack, report := carried } }).2

/-- Today's `holdsStart`. -/
def holdsStart (tr : TreeToday) (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (ended : Notice) :
    Bool × Stepping :=
  let ti := (taskIndex st.s.tasks t.id).1
  if retroHolds tr t then (true, holdRetro st ti t ended)
  else if childrenHold tr st t ended.phase then (true, tellEnded (awaitChildren st ti t movedBack carried) ended)
  else (false, st)

/-- Today's `enter`: a hold acts before the entry. -/
def enterToday (tr : TreeToday) (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String)
    (ended : Notice) : Stepping :=
  let st := forgetRunningAgent st t.id
  let (holds, st) := holdsStart tr st t movedBack carried ended
  if holds then st else enter st t movedBack carried reason ended

/-- Today's `moveOn`, entering by `enterToday`. -/
def moveOnToday (tr : TreeToday) (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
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
    st := enterToday tr st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- Today's `pullRequestEvent`: nothing moves while the tree lingers; a move enters by `enterToday`. -/
def pullRequestEventToday (tr : TreeToday) (s : State) («at» : Core.Time) (p : PullRequestEvent) :
    State × List Effect := Id.run do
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
    if !tr.lingers && letsImplementationMove pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOnToday tr st ti { word, version := row.version, role := row.role, session := row.session,
                                   head := row.commit, verdict := row.verdict, summary := row.summary,
                                   body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- Today's `runOver`: a run of a tree that lingers is over, unless it is a merge that can still land. -/
def runOverToday (tr : TreeToday) (s : State) (r : OpenRun) (starting : Option StartPlace) : Bool :=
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
      else tr.lingers && ((stepAt t place).1.phase != Merging || tr.mergeCannotLand)

/-- Today's `endOverRuns`, over `runOverToday`. -/
def endOverRunsToday (tr : TreeToday) (st : Stepping) (starting : Option StartPlace) : Stepping := Id.run do
  let settled := st.effects.length
  let mut st := st
  let mut kept : List OpenRun := []
  for r in st.s.openRuns do
    if !runOverToday tr st.s r starting then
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

/-- Today's `lastReport`. -/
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

/-- Today's `releaseHeldRetro`: no release while the tree lingers or waits for its promotion; a task held for its
children whose hold still holds is held again, any other runs and enters its place. -/
def releaseHeldRetro (tr : TreeToday) (st : Stepping) : Stepping := Id.run do
  if st.s.outOfWorkflow || tr.lingers || tr.treeWaits then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !(stepAt t t.«at»).2 || t.state != TaskHeldForChildren || !heldBefore t then
      continue
    if retroHolds tr t then
      st := holdRetro st ti t default
      continue
    let t := { t with state := TaskRunning }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := { st with s.movedAt := st.«at» }
    st := enterToday tr st t false (lastReport st.s t) "" default
  return st

/-- Today's `settle`: under a linger only the run end; else its five passes. -/
def settleToday (tr : TreeToday) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := if tr.lingers then endOverRunsToday tr st none
    else returnLacking (joinCarried (releaseHeldRetro tr (endOverRunsToday tr (settleAttestations st) none)))
  (st.s, st.effects)

/-- Today's `agentWaitReady`: a held start of a task whose start is held by children is never ready, and counts as no
earlier waiter. -/
def agentWaitReadyToday (tr : TreeToday) (s : State) (index : Nat) : Bool := Id.run do
  let w := s.agentWaiters.getD index default
  let (ti, ok) := taskIndex s.tasks w.task
  if !ok || (s.tasks.getD ti default).state != TaskRunning || tr.childrenHeld.contains w.task then return false
  let t := s.tasks.getD ti default
  let (step, found) := stepAt t w.place
  let identity : AgentIdentity :=
    if found then startIdentity s t step w.claim else { planned := w.agent, claim := w.claimAgent }
  if agentRunning s w.task identity then return false
  for earlier in s.agentWaiters.take index do
    if earlier.generation != s.generation || tr.childrenHeld.contains earlier.task || invalidAgentWait s earlier != ""
      then continue
    let (ti, ok) := taskIndex s.tasks earlier.task
    if ok && (s.tasks.getD ti default).state == TaskRunning &&
        agentsMatch identity { planned := earlier.agent, claim := earlier.claimAgent } then return false
  return true

/-- Today's `agentAvailable`: under a linger the stale waits are withdrawn and nothing starts; a ready held start's
entry meets today's holds first. -/
def agentAvailableToday (tr : TreeToday) (s : State) (at_ : Core.Time) (generation : Int64)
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
  if tr.lingers then return (st.s, st.effects)
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    let wrongPoint := point.any fun p => p.episode != w.episode || p.subject != agentWaitSubject st.s.issue w
    if w.episode == 0 || w.generation != generation || invalidAgentWait st.s w != "" || wrongPoint ||
        !agentWaitReadyToday tr st.s i then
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
    let (holds, st') := holdsStart tr st t w.start.movedBack w.start.report default
    st := st'
    if holds then
      continue
    let t := st.s.tasks.getD ti default
    st := enterReady st t step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
  return (st.s, st.effects)

/-- The copy's step with today's holds put back where they acted. -/
def stepToday (tr : TreeToday) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest then pullRequestEventToday tr s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailableToday tr s e.«at» e.agentGeneration none
  else if e.kind == EventSettle then settleToday tr s e.«at»
  else if e.kind == EventWorkPoint && e.point.kind == "start" then
    agentAvailableToday tr s e.«at» s.generation (some e.point)
  else step s e

/-! ## One fact of one event, and refuting the guarantee with it -/

/-- The fact of one event `e`, with no engine write before it, closed at the event's time with no engine act inside the
close (`Progress.factOf`): `e`, the `Settle`, the `AgentAvailable` of the generation. -/
def fact1 (stepFn : State → Event → State × List Effect) (s : State) (e : Event) : State :=
  Progress.factOf stepFn s [.event e] e.«at» []

/-- A state the contract `C` allows and one event that is no hand-off, at a time of the runner and minting ids above 0
at each of the fact's three steps, after whose fact `Inv` fails, refute the guarantee over `C`. -/
theorem refutes_under_of {C Inv : State → Prop} {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hs : C s) (hk : e.kind ≠ EventAwaitAgent) (he : e.«at» ≠ 0) (h1 : Progress.IdsPositive (stepFn s e).2)
    (h2 : Progress.IdsPositive (stepFn (stepFn s e).1 (NewSettle e.«at»)).2)
    (h3 : Progress.IdsPositive (stepFn (stepFn (stepFn s e).1 (NewSettle e.«at»)).1
      (NewAgentAvailable e.«at» (stepFn (stepFn s e).1 (NewSettle e.«at»)).1.generation)).2)
    (hn : ¬ Inv (fact1 stepFn s e)) : ¬ FactKeepsUnder C Inv stepFn := by
  intro h
  refine hn (h s [.event e] e.«at» [] hs ?_ ?_)
  · simp only [HoldActsOK]; exact ⟨trivial, EventGuard.of_kind hk, he, h1, trivial⟩
  · simp only [HoldCloseOK, HoldActsOK, Progress.runActs, List.foldl, Progress.applyAct]
    exact ⟨he, h2, trivial, h3⟩

/-- The same over the loader's contract, with the contract kept. -/
theorem refutes_of {Inv : State → Prop} {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hs : HoldContract s) (hk : e.kind ≠ EventAwaitAgent) (he : e.«at» ≠ 0) (h1 : Progress.IdsPositive (stepFn s e).2)
    (h2 : Progress.IdsPositive (stepFn (stepFn s e).1 (NewSettle e.«at»)).2)
    (h3 : Progress.IdsPositive (stepFn (stepFn (stepFn s e).1 (NewSettle e.«at»)).1
      (NewAgentAvailable e.«at» (stepFn (stepFn s e).1 (NewSettle e.«at»)).1.generation)).2)
    (hn : ¬ Inv (fact1 stepFn s e)) : ¬ FactKeeps Inv stepFn :=
  fun h => refutes_under_of hs hk he h1 h2 h3 hn h.under

instance (effects : List Effect) : Decidable (Progress.IdsPositive effects) := by
  unfold Progress.IdsPositive; infer_instance

/-! ## Fixtures the plants share -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "LEG-1/implementer", implements := true,
    type := TypeImplementation, agent := "ann" }
def testStep : LineStep :=
  { (default : LineStep) with
    phase := Testing, role := Tester, claim := "LEG-1/tester", type := TypeTesting, agent := "tess" }
def retroStep : LineStep :=
  { (default : LineStep) with phase := Retro, role := Implementer, claim := "LEG-1/implementer", agent := "ann" }

/-- The implementer's completed row of `task` at place 1, at commit `h1`. -/
def implRow (task : String) : Row :=
  { (default : Row) with
    task := task, place := 1, role := Implementer, claim := "LEG-1/implementer", commit := "h1",
    verdict := VerdictPass, summary := "done", record := "rec", version := 1, report := "the work", completed := 50 }

/-- The implementer's run of `task` at place 1. -/
def implRun (task : String) : Run :=
  { (default : Run) with
    task := task, place := 1, role := Implementer, claim := "LEG-1/implementer", entry := 1, given := true,
    phase := Implementing }

/-- The issue's pull request, open at `h1`. -/
def openPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "h1", repo := "o/r", number := 7, task := "t" }

/-- The pull request of task `task` at `h1`: the event that moves its implementation on. -/
def pullAt (task : String) : Event :=
  NewPullRequest 100 { task, pullRequest := { openPull with task }, own := true, tells := true }

end Workflow.Faults.HoldsToday
