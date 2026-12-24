import Engine.Outcomes

namespace Engine.V6

structure Issue where
  row : V3.IssueRow
  custody : IssueCustody := {}
  closeBasis : CloseBasis := {}
  closed : Option EscalationKey := none
  stopped : Option StopReceipt := none
  modeEpoch : Nat := 0
  stepless : Bool := true

def Issue.key (x : Issue) (issue : IssueId) : EscalationKey := ⟨issue, x.row.basis.epoch⟩

def Issue.active (x : Issue) : Prop :=
  x.row.status = .in_progress ∨ x.row.status = .testing ∨ x.row.status = .needs_review ∨ x.row.status = .retro

structure AuthoredReport where
  key : EscalationKey
  attempt : SessionId
  obligation : Nat
  outcome : Report
  modeEpoch : Nat
  request : V3.RequestKey
  evidence : Nat
  deriving DecidableEq, Repr

structure AuthoredDecision where
  actor : Nat
  architectAttempt : SessionId
  key : EscalationKey
  modeEpoch : Nat
  request : V3.RequestKey
  work : V3.WorkRequest
  deriving DecidableEq, Repr


/-- Dispatch's rejection envelope for a decision that never entered the sender outbox. -/
structure WorkRejection where
  transport : Nat
  decision : AuthoredDecision
  deriving DecidableEq, Repr
/-- An obligation keeps its owed time. Only an obligation that transfers a
declared wait keeps that wait's deadline (R54); no other obligation has one. -/
structure OwedRecord where
  key : EscalationKey
  since : Nat
  deadline : Option Nat
  deriving DecidableEq, Repr

/-- R54: "A declaring agent gives the daemon a wait identifier, the typed
events that end the wait and its deadline." Event kinds are opaque. -/
structure WaitDeclaration where
  id : Nat
  attempt : SessionId
  key : EscalationKey
  child : IssueId
  deadline : Nat
  kinds : List Nat
  deriving DecidableEq, Repr

inductive AttemptPhase where
  | pending | running | ended
  deriving DecidableEq, Repr

structure Attempt where
  key : EscalationKey
  role : Role
  phase : AttemptPhase
  deriving DecidableEq, Repr

structure WorkerTurn where
  key : EscalationKey
  request : V3.RequestKey
  work : V3.WorkRequest
  attempt : SessionId
  modeEpoch : Nat
  deriving DecidableEq, Repr

structure DeadlockWatch where
  nextEpisode : Nat := 0
  announced : Bool := false
  notices : List Nat := []
  deriving DecidableEq, Repr

-- An announcement remains set while the condition holds. Only a sample that
-- observes the condition cleared ends the episode, not a repeated send.
def DeadlockWatch.sample (w : DeadlockWatch) (blocked : Bool) : DeadlockWatch :=
  if blocked then
    if w.announced then w else ⟨w.nextEpisode + 1, true, w.nextEpisode :: w.notices⟩
  else { w with announced := false }

structure Dispatch where
  issues : Table IssueId Issue := fun _ => none
  parents : Table IssueId IssueId := fun _ => none
  parentLinkGenerations : Table IssueId Nat := fun _ => none
  rank : Table IssueId Nat := fun _ => none
  recordedReports : Table Nat AuthoredReport := fun _ => none
  obligations : Table Nat OwedRecord := fun _ => none
  work : IssueId → V3.WorkRecord := fun _ _ => none
  decided : Table Nat V3.WorkRequest := fun _ => none
  personAsks : Table Nat PersonAsk := fun _ => none
  personAnswers : Table Nat Unit := fun _ => none
  acceptedLate : Table Nat AuthoredReport := fun _ => none
  creationOrdinals : Table IssueId Nat := fun _ => none
  nextCreationOrdinal : Nat := 0
  workRejections : Table Nat WorkRejection := fun _ => none

def Dispatch.createIssue (s : Dispatch) (i : IssueId) (parent : Option IssueId) (row : V3.IssueRow) : Dispatch :=
  { s with
    issues := put s.issues i (some { row := row })
    parents := put s.parents i parent
    creationOrdinals := put s.creationOrdinals i (some s.nextCreationOrdinal)
    nextCreationOrdinal := s.nextCreationOrdinal + 1 }

def Dispatch.creationOrdinal (s : Dispatch) (i : IssueId) : Nat :=
  (s.creationOrdinals i).getD 0

/-- Creation starts at generation zero. Only a change to the authoritative
parent link allocates the child's next link incarnation. -/
def Dispatch.parentLinkGeneration (s : Dispatch) (child : IssueId) : Nat :=
  (s.parentLinkGenerations child).getD 0

def Dispatch.reparentIssue (s : Dispatch) (child parent : IssueId) (row : Issue) : Dispatch :=
  { s with
    parents := put s.parents child (some parent)
    parentLinkGenerations := if s.parents child = some parent then s.parentLinkGenerations
      else put s.parentLinkGenerations child (some (s.parentLinkGeneration child + 1))
    issues := put s.issues child (some { row with row := row.row.edit row.row.status false }) }

theorem Dispatch.changedParentLinkAdvances (s : Dispatch) (child parent : IssueId) (row : Issue)
    (changed : s.parents child ≠ some parent) :
    (s.reparentIssue child parent row).parentLinkGeneration child = s.parentLinkGeneration child + 1 := by
  simp [Dispatch.reparentIssue, Dispatch.parentLinkGeneration, changed, put]

theorem Dispatch.sameParentLinkKeepsGeneration (s : Dispatch) (child parent : IssueId) (row : Issue)
    (same : s.parents child = some parent) :
    (s.reparentIssue child parent row).parentLinkGeneration child = s.parentLinkGeneration child := by
  simp [Dispatch.reparentIssue, Dispatch.parentLinkGeneration, same]

theorem Dispatch.reparentKeepsOtherParentLinkGeneration (s : Dispatch) (child parent other : IssueId)
    (row : Issue) (different : other ≠ child) :
    (s.reparentIssue child parent row).parentLinkGeneration other = s.parentLinkGeneration other := by
  by_cases same : s.parents child = some parent <;>
    simp [Dispatch.reparentIssue, Dispatch.parentLinkGeneration, same, put, different]

structure Daemon where
  slots : List IssueId := []
  attempts : Table SessionId Attempt := fun _ => none
  acceptedWaits : Table IssueId WaitDeclaration := fun _ => none
  deadlock : DeadlockWatch := {}
  exhausted : List EscalationKey := []
  runtimeOutbox : Table SessionId EscalationKey := fun _ => none
  workerTickets : Table SessionId WorkerTurn := fun _ => none
  workerOutbox : List WorkerTurn := []
  personWaits : Table IssueId Nat := fun _ => none
  architectAuthority : Table EscalationKey SessionId := fun _ => none

/-- Emit one work-bearing first turn, using the exact action stamped when
the worker intent was made. An architect ready has no worker dispatch. -/
def Daemon.emitWorkerTurn (d : Daemon) (id : SessionId) (role : Role) : List WorkerTurn :=
  match role, d.workerTickets id with
  | .worker, some turn => turn :: d.workerOutbox
  | _, _ => d.workerOutbox

/-- R49: a worker run is its work request. A retry is a fresh attempt of the
same run, after an earlier attempt of that run has ended. -/
def Daemon.workerRetryOf (d : Daemon) (key : EscalationKey) (request : V3.RequestKey) : Prop :=
  ∃ old turn, d.workerTickets old = some turn ∧ turn.key = key ∧ turn.request = request ∧
    d.attempts old = some ⟨key, .worker, .ended⟩

structure Agents where
  reports : Table Nat AuthoredReport := fun _ => none
  decisions : Table Nat AuthoredDecision := fun _ => none
  waitRequests : Table IssueId WaitDeclaration := fun _ => none
  personAskIntents : Table Nat PersonAsk := fun _ => none
  personWaitIntents : Table IssueId Nat := fun _ => none

structure Controller where
  proposedRank : Table IssueId Nat := fun _ => none

structure World where
  dispatch : Dispatch := {}
  daemon : Daemon := {}
  agents : Agents := {}
  controller : Controller := {}

def World.workerDispatchAt (before after : World) (issue : IssueId) (request : V3.RequestKey) : Prop :=
  ∃ turn, turn.key = ⟨issue, request.runEpoch⟩ ∧ turn.request = request ∧
    after.daemon.workerOutbox = turn :: before.daemon.workerOutbox

/-- One exact worker attempt's first-turn dispatch: the appended turn names
that attempt. -/
def World.attemptDispatchAt (before after : World) (issue : IssueId) (request : V3.RequestKey)
    (attempt : SessionId) : Prop :=
  ∃ turn, turn.key = ⟨issue, request.runEpoch⟩ ∧ turn.request = request ∧ turn.attempt = attempt ∧
    after.daemon.workerOutbox = turn :: before.daemon.workerOutbox

/-- The request's one logical execution: its first dispatched attempt. A
permitted retry of the same request after that attempt failed (R49) is a
fresh attempt with its own first-turn dispatch, not a second execution. -/
def World.requestExecutedAt (before after : World) (issue : IssueId) (request : V3.RequestKey) : Prop :=
  before.workerDispatchAt after issue request ∧
    ∀ turn ∈ before.daemon.workerOutbox, ¬ (turn.key = ⟨issue, request.runEpoch⟩ ∧ turn.request = request)

def Issue.withStop (row : Issue) (key : EscalationKey) (actor : StopActor) : Issue :=
  { row with row := row.row.edit .backlog true, stopped := some ⟨key, actor, key.epoch + 1⟩ }

/-- A nonempty chain of links in the pre-commit Dispatch parent table. -/
inductive Descendant (parents : Table IssueId IssueId) : IssueId → IssueId → Prop where
  | child {i p} : parents i = some p → Descendant parents i p
  | through {i p root} : parents i = some p → Descendant parents p root → Descendant parents i root

theorem Descendant.trans {parents : Table IssueId IssueId} {i p root}
    (lower : Descendant parents i p) (upper : Descendant parents p root) : Descendant parents i root := by
  induction lower with
  | child edge => exact .through edge upper
  | through edge _ ih => exact .through edge (ih upper)

noncomputable def World.stopDescendant (s : World) (root i : IssueId) : Bool :=
  match s.dispatch.parents i with
  | none => false
  | some parent =>
    if parent = root then true else @decide (Descendant s.dispatch.parents parent root) (Classical.propDecidable _)

theorem World.stopDescendant_exact (s : World) (root i : IssueId) :
    s.stopDescendant root i = true ↔ Descendant s.dispatch.parents i root := by
  cases linked : s.dispatch.parents i with
  | none =>
    rw [World.stopDescendant, linked]
    constructor
    · intro impossible; cases impossible
    · intro chain
      cases chain with
      | child h => rw [linked] at h; cases h
      | through h _ => rw [linked] at h; cases h
  | some parent =>
    rw [World.stopDescendant, linked]
    by_cases immediate : parent = root
    · subst parent
      simp [Descendant.child linked]
    · simp only [ite_eq_right immediate, decide_eq_true_eq]
      constructor
      · exact Descendant.through linked
      · intro chain
        cases chain with
        | child h => exact (immediate (Option.some.inj (linked.symm.trans h))).elim
        | through h upper =>
          have same := Option.some.inj (linked.symm.trans h)
          exact same.symm ▸ upper

noncomputable def World.stopFamily (s : World) (key : EscalationKey) (row : Issue) (actor : StopActor) : World :=
  let children i :=
    if s.stopDescendant key.issue i then
      (s.dispatch.issues i).map fun child =>
        if child.row.status = .done then child else child.withStop (child.key i) actor
    else s.dispatch.issues i
  { s with dispatch := { s.dispatch with issues := put children key.issue (some (row.withStop key actor)) } }

theorem World.stopFamilyCommitsDescendant (s : World) (key : EscalationKey) (row child : Issue) (actor : StopActor)
    (i : IssueId) (different : i ≠ key.issue) (descendant : Descendant s.dispatch.parents i key.issue)
    (found : s.dispatch.issues i = some child) (openChild : child.row.status ≠ .done) :
    (s.stopFamily key row actor).dispatch.issues i = some (child.withStop (child.key i) actor) := by
  have affected := (s.stopDescendant_exact key.issue i).mpr descendant
  simp [stopFamily, put, different, affected, found, openChild]


theorem World.stopFamilyCommitsChild (s : World) (key : EscalationKey) (row child : Issue) (actor : StopActor)
    (i : IssueId) (different : i ≠ key.issue) (parent : s.dispatch.parents i = some key.issue)
    (found : s.dispatch.issues i = some child) (openChild : child.row.status ≠ .done) :
    (s.stopFamily key row actor).dispatch.issues i = some (child.withStop (child.key i) actor) :=
  s.stopFamilyCommitsDescendant key row child actor i different (.child parent) found openChild

def IssueCustody.authorizesResume (custody : IssueCustody) : StopActor → Prop
  | .architect _ => False
  | actor => custody.authorizesStop actor

def World.resume (s : World) (issue : IssueId) (row : Issue) : World :=
  { s with dispatch := { s.dispatch with
    issues := put s.dispatch.issues issue (some { row with row := row.row.edit .todo false }) } }

def World.currentArchitect (s : World) (key : EscalationKey) (id : SessionId) : Prop :=
  s.daemon.architectAuthority key = some id ∧
    s.daemon.attempts id = some ⟨key, .architect, .running⟩

/-- The report's attempt is an attempt of its request: the request's first
attempt or a retry whose ticket records that request (R49). -/
def World.reportMayCommit (s : World) (id : Nat) (r : AuthoredReport) (x : Issue) : Prop :=
  x.stepless = true ∧ r.modeEpoch = x.modeEpoch ∧ r.request.runEpoch = r.key.epoch ∧
    (∃ work, s.dispatch.work r.key.issue r.request = some work ∧
      (work.worker = r.attempt ∨
        ∃ mode, s.daemon.workerTickets r.attempt = some ⟨r.key, r.request, work, r.attempt, mode⟩)) ∧
    (s.daemon.attempts r.attempt = some ⟨r.key, .worker, .running⟩ ∨
      s.dispatch.acceptedLate id = some r)

def World.decisionMayCommit (s : World) (d : AuthoredDecision) (x : Issue) : Prop :=
  d.key = x.key d.key.issue ∧ d.actor = x.custody.architect ∧
    x.stepless = true ∧ d.modeEpoch = x.modeEpoch ∧ s.currentArchitect d.key d.architectAttempt

/-- An accepted work row claims its worker address across all issues. Work
rows are durable, so ending the associated attempt does not free the ID. -/
def World.workerIdUnclaimed (s : World) (id : SessionId) : Prop :=
  ∀ issue request work, s.dispatch.work issue request = some work → work.worker ≠ id

/-- This guard is for the first application of an authored decision. An
exact completed replay uses its recorded result instead. -/
def World.canClaimWorker (s : World) (d : AuthoredDecision) : Prop :=
  s.dispatch.work d.key.issue d.request = none ∧
    s.daemon.attempts d.work.worker = none ∧ s.workerIdUnclaimed d.work.worker

/-- The author had to be live when writing the durable decision. Dispatch does
not require that same process to remain live when it consumes the record. -/
def World.workDecisionMayApply (s : World) (id : Nat) (d : AuthoredDecision) (x : Issue) : Prop :=
  d.key = x.key d.key.issue ∧ d.actor = x.custody.architect ∧ x.stepless = true ∧
    d.modeEpoch = x.modeEpoch ∧ x.active ∧ s.dispatch.workRejections id = none ∧ s.canClaimWorker d

def World.workDecisionInvalid (s : World) (d : AuthoredDecision) (x : Issue) : Prop :=
  d.request.report ≠ d.work.report ∨ d.request.runEpoch ≠ d.key.epoch ∨
    d.actor ≠ x.custody.architect ∨ d.modeEpoch ≠ x.modeEpoch ∨
    (∃ other, s.daemon.architectAuthority d.key = some other ∧ other ≠ d.architectAttempt) ∨
    ¬ s.canClaimWorker d

def World.openPersonWait (s : World) (key : EscalationKey) : Prop :=
  ∃ id ask, s.daemon.personWaits key.issue = some id ∧
    s.dispatch.personAsks id = some ask ∧ ask.key = key ∧ s.dispatch.personAnswers id = none


inductive Fact where
  | issue | parent | committedRank | reportRecord | obligation | workRecord
  | slot | attempt | acceptedWait | deadlockNotice | replacementNotice | runtimeOutbox
  | workerTicket | workerDispatch
  | authoredReport | workDecision | waitDeclaration | rankProposal
  | decisionRecord | workRejection
  | personAsk | personAnswer | personWait | personAskIntent | personWaitIntent
  | lateReportApproval | architectAuthority
  | creationOrder
  deriving DecidableEq, Repr

def Fact.owner : Fact → Part
  | .issue | .parent | .committedRank | .reportRecord | .obligation | .workRecord | .decisionRecord | .workRejection
  | .personAsk | .personAnswer | .lateReportApproval | .creationOrder => .dispatch
  | .slot | .attempt | .acceptedWait | .deadlockNotice | .replacementNotice | .runtimeOutbox
  | .personWait | .architectAuthority | .workerTicket | .workerDispatch => .daemon
  | .authoredReport | .workDecision | .waitDeclaration | .personAskIntent | .personWaitIntent => .agent
  | .rankProposal => .controller

def Fact.Value : Fact → Type
  | .issue => Table IssueId Issue
  | .parent => Table IssueId IssueId × Table IssueId Nat
  | .committedRank | .rankProposal => Table IssueId Nat
  | .reportRecord | .authoredReport => Table Nat AuthoredReport
  | .obligation => Table Nat OwedRecord
  | .workRecord => IssueId → V3.WorkRecord
  | .slot => List IssueId
  | .attempt => Table SessionId Attempt
  | .acceptedWait | .waitDeclaration => Table IssueId WaitDeclaration
  | .deadlockNotice => DeadlockWatch
  | .replacementNotice => List EscalationKey
  | .runtimeOutbox => Table SessionId EscalationKey
  | .workerTicket => Table SessionId WorkerTurn
  | .workerDispatch => List WorkerTurn
  | .workDecision => Table Nat AuthoredDecision
  | .decisionRecord => Table Nat V3.WorkRequest
  | .workRejection => Table Nat WorkRejection
  | .personAsk | .personAskIntent => Table Nat PersonAsk
  | .personAnswer => Table Nat Unit
  | .personWait | .personWaitIntent => Table IssueId Nat
  | .lateReportApproval => Table Nat AuthoredReport
  | .architectAuthority => Table EscalationKey SessionId
  | .creationOrder => Table IssueId Nat × Nat

def World.read (s : World) : (f : Fact) → f.Value
  | .issue => s.dispatch.issues
  | .parent => (s.dispatch.parents, s.dispatch.parentLinkGenerations)
  | .committedRank => s.dispatch.rank
  | .rankProposal => s.controller.proposedRank
  | .reportRecord => s.dispatch.recordedReports
  | .authoredReport => s.agents.reports
  | .obligation => s.dispatch.obligations
  | .workRecord => s.dispatch.work
  | .slot => s.daemon.slots
  | .attempt => s.daemon.attempts
  | .acceptedWait => s.daemon.acceptedWaits
  | .waitDeclaration => s.agents.waitRequests
  | .deadlockNotice => s.daemon.deadlock
  | .replacementNotice => s.daemon.exhausted
  | .runtimeOutbox => s.daemon.runtimeOutbox
  | .workerTicket => s.daemon.workerTickets
  | .workerDispatch => s.daemon.workerOutbox
  | .workDecision => s.agents.decisions
  | .decisionRecord => s.dispatch.decided
  | .workRejection => s.dispatch.workRejections
  | .personAsk => s.dispatch.personAsks
  | .personAnswer => s.dispatch.personAnswers
  | .personWait => s.daemon.personWaits
  | .personAskIntent => s.agents.personAskIntents
  | .personWaitIntent => s.agents.personWaitIntents
  | .lateReportApproval => s.dispatch.acceptedLate
  | .architectAuthority => s.daemon.architectAuthority
  | .creationOrder => (s.dispatch.creationOrdinals, s.dispatch.nextCreationOrdinal)

def World.blocked (s : World) (capacity : Nat) : Bool :=
  !s.daemon.slots.isEmpty && decide (capacity ≤ s.daemon.slots.length) &&
    s.daemon.slots.all fun parent =>
      match s.dispatch.issues parent, s.daemon.acceptedWaits parent with
      | some issue, some wait =>
        wait.key == issue.key parent && s.dispatch.parents wait.child == some parent &&
        !(s.daemon.slots.contains wait.child) && (s.dispatch.issues wait.child).any (·.row.status == .todo)
      | _, _ => false

inductive Event where
  | create (issue : IssueId) | reserve (issue : IssueId) | admit (issue : IssueId)
  | close (issue : IssueId) | stop (issue : IssueId) | stopByParent (issue : IssueId) | release (issue : IssueId)
  | basisRecorded (issue : IssueId)
  | rankProposed (issue : IssueId) | rankCommitted (issue : IssueId)
  | reportAuthored (id : Nat) | reportRecorded (id : Nat) | workDecided (id : Nat)
  | lateReportApproved (id : Nat) | modeFenced (issue : IssueId)
  | reparented (child : IssueId)
  | resumed (issue : IssueId)
  | workCommitted (obligation : Nat) (decision : AuthoredDecision)
  | waitDeclared (issue : IssueId) | waitAccepted (issue : IssueId)
  | intent (issue : IssueId) (attempt : SessionId)
  | sendStart (attempt : SessionId) | receiveRunning (attempt : SessionId)
  | attemptEnded (attempt : SessionId) | replacementFailed (key : EscalationKey)
  | sampleDeadlock (capacity : Nat) | reboot
  | authorAsk (id : Nat) (attempt : SessionId) | commitAsk (id : Nat) | answerAsk (id : Nat)
  | declarePersonWait (issue : IssueId) (id : Nat) (attempt : SessionId)
  | acceptPersonWait (issue : IssueId) | wakePersonWait (issue : IssueId)
  | wakeDeclaredWait (issue : IssueId) | waitEvent (issue : IssueId) (waitId : Nat) (kind : Nat)
  deriving DecidableEq, Repr

-- Every writer of the current design takes this transition. Historical
-- IssueStep, TimerStep and work-cycle counterexamples remain separate models.
inductive Move : World → Part → Event → World → Prop where
  | create (s : World) (i : IssueId) (parent : Option IssueId) (row : V3.IssueRow)
      (new : s.dispatch.issues i = none) (todo : row.status = .todo) :
      Move s .dispatch (.create i) { s with dispatch := s.dispatch.createIssue i parent row }
  | reserve (s : World) (i : IssueId) (x : Issue) (capacity : Nat)
      (found : s.dispatch.issues i = some x) (todo : x.row.status = .todo)
      (unheld : i ∉ s.daemon.slots) (free : s.daemon.slots.length < capacity) :
      Move s .daemon (.reserve i) { s with daemon := { s.daemon with slots := i :: s.daemon.slots } }
  | admit (s : World) (i : IssueId) (x : Issue) (read : V3.Basis)
      (current : s.dispatch.issues i = some x) (slot : i ∈ s.daemon.slots)
      (row : V3.IssueRow) (grant : V3.Grant)
      (committed : V3.grantAdmission x.row read true = some (row, grant)) :
      Move s .dispatch (.admit i) { s with dispatch := { s.dispatch with
        issues := put s.dispatch.issues i (some { x with row }) } }
  | resume (s : World) (i : IssueId) (x : Issue) (actor : StopActor)
      (found : s.dispatch.issues i = some x) (stopped : x.row.status = .backlog)
      (authorized : IssueCustody.authorizesResume x.custody actor) :
      Move s .dispatch (.resumed i) (s.resume i x)
  | reparent (s : World) (child parent : IssueId) (x newParent : Issue) (actor : Nat)
      (found : s.dispatch.issues child = some x)
      (destination : s.dispatch.issues parent = some newParent) (distinct : child ≠ parent)
      (authorized : actor = x.custody.person) :
      Move s .dispatch (.reparented child) { s with dispatch := s.dispatch.reparentIssue child parent x }
  | recordBasis (s : World) (i : IssueId) (x : Issue) (basis : CloseBasis)
      (existing : s.dispatch.issues i = some x) (current : basis.issueRevision = x.row.basis.revision) :
      Move s .dispatch (.basisRecorded i) { s with dispatch := { s.dispatch with
        issues := put s.dispatch.issues i (some { x with closeBasis := basis }) } }
  | close (s : World) (i : IssueId) (x : Issue) (actor : Nat) (key : EscalationKey)
      (current : s.dispatch.issues i = some x) (epoch : key = x.key i)
      (custody : actor = x.custody.architect) (active : x.active)
      (complete : x.closeBasis.holds x.row.basis.revision) :
      Move s .dispatch (.close i) { s with dispatch := { s.dispatch with
        issues := put s.dispatch.issues i (some { x with row := x.row.edit .done true, closed := some key }) } }
  | stop (s : World) (i : IssueId) (x : Issue) (actor : StopActor) (key : EscalationKey)
      (current : s.dispatch.issues i = some x) (epoch : key = x.key i)
      (authorized : x.custody.authorizesStop actor) (active : x.active) :
      Move s .dispatch (.stop i) (s.stopFamily key x actor)
  /-- R35, R36: the managing parent architect, the architect of the child's
  current parent, stops its active child. Dispatch makes the same write as any
  stop: the child's run epoch rises and each open descendant stops with it. -/
  | stopByParent (s : World) (i parent : IssueId) (x row : Issue) (architect : Nat) (key : EscalationKey)
      (current : s.dispatch.issues i = some x) (epoch : key = x.key i)
      (linked : s.dispatch.parents i = some parent) (managing : s.dispatch.issues parent = some row)
      (custody : architect = row.custody.architect) (active : x.active) :
      Move s .dispatch (.stopByParent i) (s.stopFamily key x (.managingArchitect architect))
  | release (s : World) (i : IssueId) (x : Issue) (found : s.dispatch.issues i = some x)
      (terminal : x.row.status = .done ∨ x.row.status = .backlog) :
      Move s .daemon (.release i) { s with daemon := { s.daemon with slots := s.daemon.slots.filter (· != i) } }
  | proposeRank (s : World) (i : IssueId) (rank : Nat) :
      Move s .controller (.rankProposed i) { s with controller :=
        { s.controller with proposedRank := put s.controller.proposedRank i (some rank) } }
  | commitRank (s : World) (i : IssueId) (rank : Nat) (proposed : s.controller.proposedRank i = some rank) :
      Move s .dispatch (.rankCommitted i) { s with dispatch := { s.dispatch with rank := put s.dispatch.rank i (some rank) } }
  | authorReport (s : World) (id : Nat) (r : AuthoredReport)
      (running : ∃ a, s.daemon.attempts r.attempt = some a ∧ a.key = r.key ∧ a.phase = .running)
      (x : Issue) (current : s.dispatch.issues r.key.issue = some x)
      (epoch : r.key = x.key r.key.issue) (mode : r.modeEpoch = x.modeEpoch)
      (stepless : x.stepless = true)
      (fresh : s.agents.reports id = none) :
      Move s .agent (.reportAuthored id) { s with agents := { s.agents with reports := put s.agents.reports id (some r) } }
  | approveLateReport (s : World) (id actor : Nat) (attempt : SessionId) (r : AuthoredReport) (x : Issue)
      (submitted : s.agents.reports id = some r) (found : s.dispatch.issues r.key.issue = some x)
      (epoch : r.key = x.key r.key.issue) (mode : r.modeEpoch = x.modeEpoch)
      (custody : actor = x.custody.architect) (current : s.currentArchitect r.key attempt) :
      Move s .dispatch (.lateReportApproved id) { s with dispatch := { s.dispatch with
        acceptedLate := put s.dispatch.acceptedLate id (some r) } }
  | fenceMode (s : World) (i : IssueId) (x : Issue) (stepless : Bool)
      (found : s.dispatch.issues i = some x) :
      Move s .dispatch (.modeFenced i) { s with dispatch := { s.dispatch with
        issues := put s.dispatch.issues i (some { x with modeEpoch := x.modeEpoch + 1, stepless }) } }
  | recordReport (s : World) (id now : Nat) (r : AuthoredReport) (x : Issue)
      (authored : s.agents.reports id = some r) (found : s.dispatch.issues r.key.issue = some x)
      (epoch : r.key = x.key r.key.issue) (fresh : s.dispatch.recordedReports id = none)
      (newOwed : s.dispatch.obligations r.obligation = none) (allowed : s.reportMayCommit id r x) :
      Move s .dispatch (.reportRecorded id) { s with dispatch := { s.dispatch with
        recordedReports := put s.dispatch.recordedReports id (some r)
        obligations := put s.dispatch.obligations r.obligation (some ⟨r.key, now, none⟩) } }
  | decideWork (s : World) (id : Nat) (owed : OwedRecord) (x : Issue) (d : AuthoredDecision)
      (found : s.dispatch.obligations id = some owed) (current : s.dispatch.issues d.key.issue = some x)
      (answers : owed.key = d.key) (custody : s.decisionMayCommit d x)
      (fresh : s.agents.decisions id = none) :
      Move s .agent (.workDecided id) { s with agents := { s.agents with decisions := put s.agents.decisions id (some d) } }
  | commitWork (s : World) (id : Nat) (d : AuthoredDecision)
      (owed : OwedRecord) (x : Issue) (record : V3.WorkRecord)
      (obligation : s.dispatch.obligations id = some owed) (answers : owed.key = d.key)
      (current : s.dispatch.issues owed.key.issue = some x)
      (decision : s.agents.decisions id = some d) (authority : s.workDecisionMayApply id d x)
      (uncommitted : s.dispatch.decided id = none)
      (check : V3.writeWork x.row ((s.daemon.architectAuthority d.key).getD (d.architectAttempt + 1))
        d.architectAttempt d.request d.work (s.dispatch.work owed.key.issue) = some record) :
      Move s .dispatch (.workCommitted id d) { s with dispatch := { s.dispatch with
        work := fun i => if i = owed.key.issue then record else s.dispatch.work i
        decided := put s.dispatch.decided id (some d.work) } }
  | declareWait (s : World) (w : WaitDeclaration)
      (running : ∃ a, s.daemon.attempts w.attempt = some a ∧ a.key = w.key ∧ a.phase = .running) :
      Move s .agent (.waitDeclared w.key.issue) { s with agents := { s.agents with
        waitRequests := put s.agents.waitRequests w.key.issue (some w) } }
  | acceptWait (s : World) (w : WaitDeclaration) (x : Issue)
      (sent : s.agents.waitRequests w.key.issue = some w)
      (found : s.dispatch.issues w.key.issue = some x) (current : w.key = x.key w.key.issue)
      (fresh : s.daemon.acceptedWaits w.key.issue ≠ some w) :
      Move s .daemon (.waitAccepted w.key.issue) { s with daemon := { s.daemon with
        acceptedWaits := put s.daemon.acceptedWaits w.key.issue (some w) } }
  | intent (s : World) (i : IssueId) (x : Issue) (id : SessionId) (role : Role)
      (found : s.dispatch.issues i = some x) (active : x.active) (slot : i ∈ s.daemon.slots)
      (fresh : s.daemon.attempts id = none) :
      Move s .daemon (.intent i id) { s with daemon := { s.daemon with
        attempts := put s.daemon.attempts id (some ⟨x.key i, role, .pending⟩) } }
  | intentWorker (s : World) (key : EscalationKey) (id : SessionId) (x : Issue)
      (request : V3.RequestKey) (work : V3.WorkRequest)
      (found : s.dispatch.issues key.issue = some x) (current : key = x.key key.issue)
      (active : x.active) (slot : key.issue ∈ s.daemon.slots)
      (committed : s.dispatch.work key.issue request = some work)
      (runEpoch : request.runEpoch = key.epoch)
      (attemptId : work.worker = id ∨ s.daemon.workerRetryOf key request)
      (fresh : s.daemon.attempts id = none) :
      Move s .daemon (.intent key.issue id) { s with daemon := { s.daemon with
        attempts := put s.daemon.attempts id (some ⟨key, .worker, .pending⟩)
        workerTickets := put s.daemon.workerTickets id (some ⟨key, request, work, id, x.modeEpoch⟩) } }
  | sendStart (s : World) (id : SessionId) (a : Attempt) (x : Issue)
      (intent : s.daemon.attempts id = some a) (pending : a.phase = .pending)
      (found : s.dispatch.issues a.key.issue = some x) (epoch : a.key = x.key a.key.issue) :
      Move s .daemon (.sendStart id) { s with daemon := { s.daemon with
        runtimeOutbox := put s.daemon.runtimeOutbox id (some a.key) } }
  | receiveRunning (s : World) (id : SessionId) (a : Attempt) (x : Issue)
      (intent : s.daemon.attempts id = some a) (pending : a.phase = .pending)
      (requested : s.daemon.runtimeOutbox id = some a.key)
      (found : s.dispatch.issues a.key.issue = some x) (epoch : a.key = x.key a.key.issue) :
      Move s .daemon (.receiveRunning id) { s with daemon := { s.daemon with
        attempts := put s.daemon.attempts id (some { a with phase := .running })
        architectAuthority := if a.role = .architect then put s.daemon.architectAuthority a.key (some id)
          else s.daemon.architectAuthority
        workerOutbox := s.daemon.emitWorkerTurn id a.role } }
  | endAttempt (s : World) (id : SessionId) (a : Attempt)
      (current : s.daemon.attempts id = some a) (notEnded : a.phase ≠ .ended) :
      Move s .daemon (.attemptEnded id) { s with daemon := { s.daemon with
        attempts := put s.daemon.attempts id (some { a with phase := .ended }) } }
  | replacementFailed (s : World) (key : EscalationKey) (fresh : key ∉ s.daemon.exhausted) :
      Move s .daemon (.replacementFailed key) { s with daemon := { s.daemon with exhausted := key :: s.daemon.exhausted } }
  | sampleDeadlock (s : World) (capacity : Nat) :
      Move s .daemon (.sampleDeadlock capacity) { s with daemon := { s.daemon with
        deadlock := s.daemon.deadlock.sample (s.blocked capacity) } }
  | authorAsk (s : World) (id actor : Nat) (attempt : SessionId) (ask : PersonAsk) (x : Issue)
      (found : s.dispatch.issues ask.key.issue = some x) (custody : actor = x.custody.architect)
      (epoch : ask.key = x.key ask.key.issue) (fresh : s.agents.personAskIntents id = none)
      (current : s.currentArchitect ask.key attempt) (held : ask.key.issue ∈ s.daemon.slots) :
      Move s .agent (.authorAsk id attempt) { s with agents := { s.agents with
        personAskIntents := put s.agents.personAskIntents id (some ask) } }
  | commitAsk (s : World) (id : Nat) (ask : PersonAsk) (x : Issue)
      (authored : s.agents.personAskIntents id = some ask)
      (found : s.dispatch.issues ask.key.issue = some x) (epoch : ask.key = x.key ask.key.issue)
      (fresh : s.dispatch.personAsks id = none) :
      Move s .dispatch (.commitAsk id) { s with dispatch := { s.dispatch with
        personAsks := put s.dispatch.personAsks id (some ask) } }
  | answerAsk (s : World) (id obligation now : Nat) (ask : PersonAsk)
      (openAsk : s.dispatch.personAsks id = some ask) (unanswered : s.dispatch.personAnswers id = none)
      (fresh : s.dispatch.obligations obligation = none) :
      Move s .dispatch (.answerAsk id) { s with dispatch := { s.dispatch with
        personAnswers := put s.dispatch.personAnswers id (some ())
        obligations := put s.dispatch.obligations obligation (some ⟨ask.key, now, none⟩) } }
  | declarePersonWait (s : World) (id actor : Nat) (attempt : SessionId) (ask : PersonAsk) (x : Issue)
      (openAsk : s.dispatch.personAsks id = some ask)
      (found : s.dispatch.issues ask.key.issue = some x) (custody : actor = x.custody.architect)
      (epoch : ask.key = x.key ask.key.issue)
      (current : s.currentArchitect ask.key attempt) (held : ask.key.issue ∈ s.daemon.slots) :
      Move s .agent (.declarePersonWait ask.key.issue id attempt) { s with agents := { s.agents with
        personWaitIntents := put s.agents.personWaitIntents ask.key.issue (some id) } }
  | acceptPersonWait (s : World) (i : IssueId) (id : Nat)
      (sent : s.agents.personWaitIntents i = some id) (unrecorded : s.daemon.personWaits i = none) :
      Move s .daemon (.acceptPersonWait i) { s with daemon := { s.daemon with
        personWaits := put s.daemon.personWaits i (some id) } }
  | wakePersonWait (s : World) (i : IssueId) (id : Nat)
      (registered : s.daemon.personWaits i = some id) (answered : s.dispatch.personAnswers id = some ()) :
      Move s .daemon (.wakePersonWait i) { s with daemon := { s.daemon with
        personWaits := put s.daemon.personWaits i none } }
  -- R54: the deadline of an accepted declared wait wakes the session. The
  -- write is the one a person wake makes: the registration is cleared.
  | wakeDeclaredWait (s : World) (i : IssueId) (w : WaitDeclaration)
      (accepted : s.daemon.acceptedWaits i = some w) :
      Move s .daemon (.wakeDeclaredWait i) { s with daemon := { s.daemon with
        acceptedWaits := put s.daemon.acceptedWaits i none } }
  -- R54: an event of a kind the accepted wait names wakes it, with the same
  -- write as its deadline wake. The wake names the wait identifier; a wake
  -- for a superseded identifier is not a move, so it changes nothing.
  | wakeOnWaitEvent (s : World) (i : IssueId) (waitId kind : Nat) (w : WaitDeclaration)
      (accepted : s.daemon.acceptedWaits i = some w) (same : w.id = waitId) (named : kind ∈ w.kinds) :
      Move s .daemon (.waitEvent i waitId kind) { s with daemon := { s.daemon with
        acceptedWaits := put s.daemon.acceptedWaits i none } }
  | reboot (s : World) : Move s .daemon .reboot s

/-- R54: the deadline wake and the event wake of a declared wait make the
same write, so a woken session is treated alike whichever ended its wait. -/
theorem Move.declaredWakesShareWrite {s t t' : World} {i : IssueId} {waitId kind : Nat}
    (deadline : Move s .daemon (.wakeDeclaredWait i) t) (event : Move s .daemon (.waitEvent i waitId kind) t') :
    t = t' := by
  cases deadline
  cases event
  rfl

/-- R54: "A wake for a superseded identifier changes nothing." An event wake
is a move only for the identifier of the wait accepted now. -/
theorem Move.waitEventCurrentId {s t : World} {i : IssueId} {waitId kind : Nat}
    (move : Move s .daemon (.waitEvent i waitId kind) t) :
    ∃ w, s.daemon.acceptedWaits i = some w ∧ w.id = waitId ∧ kind ∈ w.kinds := by
  cases move
  exact ⟨_, by assumption, by assumption, by assumption⟩

#print axioms Move.declaredWakesShareWrite
#print axioms Move.waitEventCurrentId

theorem Move.parentLinkGenerationUnchanged {s t : World} {p : Part} {e : Event}
    (step : Move s p e t) (child : IssueId) (unchanged : e ≠ .reparented child) :
    t.dispatch.parentLinkGeneration child = s.dispatch.parentLinkGeneration child := by
  cases step <;> try rfl
  case reparent =>
    apply Dispatch.reparentKeepsOtherParentLinkGeneration
    intro same
    subst child
    exact unchanged rfl

#print axioms Dispatch.changedParentLinkAdvances
#print axioms Dispatch.sameParentLinkKeepsGeneration
#print axioms Move.parentLinkGenerationUnchanged

theorem Move.readyDispatchesWorkerTurn {s t : World} {id : SessionId} {turn : WorkerTurn}
    (step : Move s .daemon (.receiveRunning id) t)
    (pendingAttempt : s.daemon.attempts id = some ⟨turn.key, .worker, .pending⟩)
    (stamped : s.daemon.workerTickets id = some turn) :
    t.daemon.workerOutbox = turn :: s.daemon.workerOutbox := by
  cases step
  expose_names
  have same := Option.some.inj (intent.symm.trans pendingAttempt)
  subst a
  simp [Daemon.emitWorkerTurn, stamped]

#print axioms Move.readyDispatchesWorkerTurn

theorem everyWriteUsesFactOwner {before after : World} {p : Part} {event : Event}
    (step : Move before p event after) (fact : Fact) (other : p ≠ fact.owner) :
    after.read fact = before.read fact := by
  cases step <;> cases fact <;> first | rfl | exact (other rfl).elim

end Engine.V6
