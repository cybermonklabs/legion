import Cores.Workflow.NoObsoleteHold

/-!
# The obsolete holds, planted in the workflow step

These definitions restore the holds removed by INFRA-3570 R29, R37 and R41 on the paths where they acted. The loader
inputs are separate from the copy's state. The failed-claim hold is a loader contract, not a core step.
-/

namespace Workflow.Faults.HoldsToday

open Workflow Workflow.NoObsoleteHold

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

def heldBefore (t : Task) : Bool :=
  let phase := (stepAt t t.«at»).1.phase
  phase == Retro || phase == Merging && !(t.line.any fun step => step.phase == Retro)

def retroHolds (tr : TreeToday) (t : Task) : Bool :=
  heldBefore t && (tr.beneath.length > 0 || tr.resting.length > 0 || tr.openChildren.length > 0)

def holdRetro (st : Stepping) (ti : Nat) (t : Task) (ended : Notice) : Stepping :=
  tellEnded { st with s.tasks := putTask st.s.tasks ti { t with state := TaskHeldForChildren } } ended

def openChildHolds (p : Phase) : Bool :=
  p == Planning || p == Implementing || p == Testing || p == Reviewing || p == StepPhase || p == Accepting

def childrenHold (tr : TreeToday) (st : Stepping) (t : Task) («from» : Phase) : Bool :=
  let merged := st.s.pullRequest.state == PullRequestMerged && !st.s.pullRequest.mergedIntoIssueBase
  tr.openChildren.length > 0 && openChildHolds «from» && openChildHolds (stepAt t t.«at»).1.phase && !merged &&
    st.s.tasks.length <= 1

def awaitChildren (st : Stepping) (ti : Nat) (t : Task) (movedBack : Bool) (carried : Handoff) : Stepping :=
  let step := (stepAt t t.«at»).1
  let st := { st with s.tasks := putTask st.s.tasks ti { t with state := TaskAwaitingChildren } }
  (emit st { (default : Effect) with
    kind := EffectAwaitChildren
    owe := { (default : Owe) with
      claim := claimOf st.s t t.«at», role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack, report := carried } }).2

def holdsStart (tr : TreeToday) (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (ended : Notice) :
    Bool × Stepping :=
  let ti := (taskIndex st.s.tasks t.id).1
  if retroHolds tr t then (true, holdRetro st ti t ended)
  else if childrenHold tr st t ended.phase then (true, tellEnded (awaitChildren st ti t movedBack carried) ended)
  else (false, st)

/-- The copy's entry, with the historical holds before the entry. -/
def enterToday (tr : TreeToday) (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String)
    (ended : Notice) : Stepping :=
  let st := forgetRunningAgent st t.id
  let t := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  let (holds, st) := holdsStart tr st t movedBack carried ended
  if holds then st else enter st t movedBack carried reason ended

/-- The copy's move, entering through the planted holds. -/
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
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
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

def endHoldToday (tr : TreeToday) (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let t := { t with wait := "", pass := t.pass + 1 }
  let mut st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enterToday tr st t true default reason default
  return (emit st { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := t.«at» } }).2

def applyOnMainToday (tr : TreeToday) (st : Stepping) («at» : Core.Time) (ti : Nat) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) (head : String) : Stepping :=
  let st := moveOnToday tr { st with s.movedAt := «at» } ti carried ended worked
  let t := st.s.tasks.getD ti default
  let t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
  { st with s.tasks := putTask st.s.tasks ti t }

/-- The copy's pull request event, with lingering and entry holds restored. -/
def pullRequestEventToday (tr : TreeToday) (s : State) («at» : Core.Time) (p : PullRequestEvent) :
    State × List Effect := Id.run do
  if !p.own then return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then return (st.s, [])
  let t := s.tasks.getD ti default
  if onMain t && stepsPassed t then return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then return (st.s, [])
  let pr := p.pullRequest
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !stepsPassed t && !tr.lingers then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
        st := applyOnMainToday tr st «at» ti { word, version := row.version, role := row.role, session := row.session,
          head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report } ended worked (mainHead t pr)
      else
        st := endHoldToday tr st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
  else if row.commit == pr.head then
    if !tr.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOnToday tr st ti { word, version := row.version, role := row.role, session := row.session,
        head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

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

def endOverRunsToday (tr : TreeToday) (st : Stepping) (starting : Option StartPlace) : Stepping := Id.run do
  let settled := st.effects.length
  let mut st := st
  let mut kept : List OpenRun := []
  for r in st.s.openRuns do
    if !runOverToday tr st.s r starting then
      kept := kept ++ [r]
      continue
    if endedInStep st r settled then continue
    if r.entry > 0 && !restartsEntry starting r then
      st := mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd
    st := (emit st { (default : Effect) with kind := EffectEndStep
      step := { (default : StepRecord) with task := r.task, place := r.place, role := r.role, claim := r.claim,
        entry := r.entry, result := ResultStopped, generation := r.generation } }).2
  if kept.length != st.s.openRuns.length then st := { st with s.openRuns := kept }
  return st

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

def releaseHeldRetro (tr : TreeToday) (st : Stepping) : Stepping := Id.run do
  if st.s.outOfWorkflow || tr.lingers || tr.treeWaits then return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !(stepAt t t.«at»).2 || t.state != TaskHeldForChildren || !heldBefore t then continue
    if retroHolds tr t then
      st := holdRetro st ti t default
      continue
    let t := { t with state := TaskRunning }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := { st with s.movedAt := st.«at» }
    st := enterToday tr st t false (lastReport st.s t) "" default
  return st

def settleToday (tr : TreeToday) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := if tr.lingers then endOverRunsToday tr st none
    else returnLacking (joinCarried (releaseHeldRetro tr (endOverRunsToday tr (settleAttestations st) none)))
  (st.s, st.effects)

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
    if holds then continue
    let t := st.s.tasks.getD ti default
    st := enterReady st t step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
  return (st.s, st.effects)

def stepToday (tr : TreeToday) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest then pullRequestEventToday tr s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailableToday tr s e.«at» e.agentGeneration none
  else if e.kind == EventSettle then settleToday tr s e.«at»
  else if e.kind == EventWorkPoint && e.point.kind == "start" then
    agentAvailableToday tr s e.«at» s.generation (some e.point)
  else step s e

/-- A single event followed by the settle and hand-on, with no engine acts. -/
def fact1 (stepFn : State → Event → State × List Effect) (s : State) (e : Event) : State :=
  Progress.factOf stepFn s [.event e] e.«at» [] []

/-- A permitted event whose fact violates the invariant refutes the guarantee under the given loader contract. -/
theorem refutes_under_of {C Inv : State → Prop} {Ex : State → Event → Prop}
    {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hs : C s) (hk : e.kind ≠ EventAwaitAgent) (hx : ¬ Ex s e) (he : e.«at» ≠ 0)
    (h1 : Progress.IdsPositive (stepFn s e).2)
    (h2 : Progress.IdsPositive (stepFn (stepFn s e).1 (NewSettle e.«at»)).2)
    (h3 : Progress.IdsPositive (stepFn (stepFn (stepFn s e).1 (NewSettle e.«at»)).1
      (NewAgentAvailable e.«at» (stepFn (stepFn s e).1 (NewSettle e.«at»)).1.generation)).2)
    (hn : ¬ Inv (fact1 stepFn s e)) : ¬ FactKeepsUnder C Ex Inv stepFn := by
  intro h
  refine hn (h s [.event e] e.«at» [] [] hs ?_ ?_)
  · simp only [HoldActsOK]; exact ⟨trivial, EventGuard.of_kind hk, hx, he, h1, trivial⟩
  · simp only [HoldCloseOK, HoldActsOK, Progress.runActs, List.foldl, Progress.applyAct]
    exact ⟨he, h2, trivial, h3, trivial⟩

/-- The same refutation for the loader's contract and the invariant-and-contract guarantee. -/
theorem refutes_of {Inv : State → Prop} {Ex : State → Event → Prop}
    {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hs : HoldContract s) (hk : e.kind ≠ EventAwaitAgent) (hx : ¬ Ex s e) (he : e.«at» ≠ 0)
    (h1 : Progress.IdsPositive (stepFn s e).2)
    (h2 : Progress.IdsPositive (stepFn (stepFn s e).1 (NewSettle e.«at»)).2)
    (h3 : Progress.IdsPositive (stepFn (stepFn (stepFn s e).1 (NewSettle e.«at»)).1
      (NewAgentAvailable e.«at» (stepFn (stepFn s e).1 (NewSettle e.«at»)).1.generation)).2)
    (hn : ¬ Inv (fact1 stepFn s e)) : ¬ FactKeepsBut Ex Inv stepFn :=
  fun h => refutes_under_of hs hk hx he h1 h2 h3 hn h.under

instance (effects : List Effect) : Decidable (Progress.IdsPositive effects) := by
  unfold Progress.IdsPositive; infer_instance

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-1/implementer",
    implements := true, type := TypeImplementation, agent := "ann" }
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-1/tester", type := TypeTesting, agent := "tess" }
def retroStep : LineStep :=
  { (default : LineStep) with phase := Retro, role := Implementer, claim := "LEG-1/implementer", agent := "ann" }

def implRow (task : String) : Row :=
  { (default : Row) with task := task, place := 1, role := Implementer, claim := "LEG-1/implementer", commit := "h1",
    verdict := VerdictPass, summary := "done", record := "rec", version := 1, report := "the work", completed := 50 }

def implRun (task : String) : Run :=
  { (default : Run) with task := task, place := 1, role := Implementer, claim := "LEG-1/implementer", entry := 1,
    given := true, phase := Implementing }

def openPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "h1", repo := "o/r", number := 7, task := "t" }

def pullAt (task : String) : Event :=
  NewPullRequest 100 { task, pullRequest := { openPull with task }, own := true, tells := true }

/-- info: 'Workflow.Faults.HoldsToday.refutes_under_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_under_of
/-- info: 'Workflow.Faults.HoldsToday.refutes_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_of

end Workflow.Faults.HoldsToday
