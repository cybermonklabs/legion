import Std

namespace Engine

abbrev IssueId := Nat
abbrev SessionId := Nat
abbrev DocumentId := Nat
abbrev CheckId := Nat
abbrev DocumentVersion := DocumentId × Nat

inductive Part where
  | dispatch | daemon | agent | controller
  deriving DecidableEq, Repr

-- These are Dispatch wire values, not daemon task or phase names.
inductive IssueStatus where
  | triage | icebox | backlog | todo | in_progress | testing | needs_review | retro | done
  deriving DecidableEq, Repr

def IssueStatus.working : IssueStatus → Bool
  | .todo | .in_progress | .testing | .needs_review | .retro => true
  | _ => false

inductive ArchitectMove : IssueStatus → IssueStatus → Prop where
  | test : ArchitectMove .in_progress .testing
  | review : ArchitectMove .testing .needs_review
  | reworkTest : ArchitectMove .testing .in_progress
  | reworkReview : ArchitectMove .needs_review .in_progress
  | retro : ArchitectMove .needs_review .retro
  | close : ArchitectMove .retro .done

inductive Approval where
  | requested | approved | changesRequested
  deriving DecidableEq, Repr

inductive CheckState where
  | unknown | holds | stale | failed
  deriving DecidableEq, Repr

inductive DispatchChange where
  | status (issue : IssueId) (value : IssueStatus)
  | parent (issue : IssueId) (value : Option IssueId)
  | managed (issue : IssueId) (value : Bool)
  | document (issue : IssueId) (id : DocumentId) (revision : Nat)
  | approval (issue : IssueId) (version : DocumentVersion) (value : Approval)
  | check (issue : IssueId) (id : CheckId) (value : CheckState)
  | personWait (issue : IssueId) (waiting : Bool)
  deriving Repr

abbrev Table (Key Value : Type) := Key → Option Value

def put [DecidableEq Key] (rows : Table Key Value) (key : Key) (value : Option Value) :
    Table Key Value := fun i => if i = key then value else rows i

inductive Requester where
  | daemon | architect
  deriving DecidableEq, Repr

structure RequestId where
  requester : Requester
  session : SessionId
  attempt : Nat
  deriving DecidableEq, Repr

structure StatusRequest where
  issue : IssueId
  expected : IssueStatus
  next : IssueStatus
  deriving DecidableEq, Repr

inductive Refusal where
  | staleStatus | checksNotHolding
  deriving DecidableEq, Repr

inductive StatusReply where
  | committed | refused (why : Refusal)
  deriving DecidableEq, Repr

structure DispatchFacts where
  status : Table IssueId IssueStatus := fun _ => none
  parent : Table IssueId IssueId := fun _ => none
  managed : Table IssueId Bool := fun _ => none
  documents : Table (IssueId × DocumentId) Nat := fun _ => none
  approvals : Table (IssueId × DocumentVersion) Approval := fun _ => none
  checks : Table (IssueId × CheckId) CheckState := fun _ => none
  waitingForPerson : Table IssueId Bool := fun _ => none
  changes : List DispatchChange := []
  published : Nat := 0
  retainedFrom : Nat := 0
  answers : Table RequestId StatusReply := fun _ => none

def DispatchFacts.applyChange (d : DispatchFacts) (edit : DispatchChange) : DispatchFacts :=
  let d := { d with changes := d.changes ++ [edit] }
  match edit with
  | .status i v => { d with status := put d.status i (some v) }
  | .parent i p => { d with parent := put d.parent i p }
  | .managed i v => { d with managed := put d.managed i (some v) }
  | .document i id v => { d with documents := put d.documents (i, id) (some v) }
  | .approval i id v => { d with approvals := put d.approvals (i, id) (some v) }
  | .check i id v => { d with checks := put d.checks (i, id) (some v) }
  | .personWait i v => { d with waitingForPerson := put d.waitingForPerson i (some v) }

def DispatchFacts.publish (d : DispatchFacts) : DispatchFacts :=
  { d with published := d.published + 1 }

def DispatchFacts.checksHold (d : DispatchFacts) (i : IssueId) : Prop :=
  ∀ k v, d.checks (i, k) = some v → v = .holds

def DispatchFacts.validReply (d : DispatchFacts) (r : StatusRequest) : StatusReply → Prop
  | .committed => d.status r.issue = some r.expected ∧ (r.next = .done → d.checksHold r.issue)
  | .refused .staleStatus => d.status r.issue ≠ some r.expected
  | .refused .checksNotHolding => r.next = .done ∧ ¬ d.checksHold r.issue

def DispatchFacts.answer (d : DispatchFacts) (id : RequestId) (r : StatusRequest)
    (reply : StatusReply) : DispatchFacts :=
  let d := match reply with
    | .committed => d.applyChange (.status r.issue r.next)
    | .refused _ => d
  { d with answers := put d.answers id (some reply) }

inductive Role where
  | architect | worker
  deriving DecidableEq, Repr

inductive SessionState where
  | starting | running | waiting | ended | dead
  deriving DecidableEq, Repr

structure Session where
  issue : IssueId
  role : Role
  state : SessionState
  deriving DecidableEq, Repr

inductive Report where
  | stillWorking | workReady | needsAttention
  deriving DecidableEq, Repr

structure IssueObservation where
  consumed : Nat := 0
  statuses : Table IssueId IssueStatus := fun _ => none

def IssueObservation.receive (o : IssueObservation) (d : DispatchFacts)
    (edit : DispatchChange) : IssueObservation :=
  let o := { o with consumed := o.consumed + 1 }
  match edit with
  | .status i _ => { o with statuses := put o.statuses i (d.status i) }
  | _ => o

def IssueObservation.rescan (d : DispatchFacts) : IssueObservation :=
  { consumed := d.published, statuses := d.status }

structure DaemonFacts where
  observations : IssueObservation := {}
  sessions : Table SessionId Session := fun _ => none
  architectHolder : Table IssueId SessionId := fun _ => none
  slots : List IssueId := []
  capacity : Nat := 1
  requests : Table RequestId StatusRequest := fun _ => none

structure AgentFacts where
  observations : IssueObservation := {}
  parents : Table IssueId IssueId := fun _ => none
  approvals : Table (IssueId × DocumentVersion) Approval := fun _ => none
  plan : Table IssueId DocumentVersion := fun _ => none
  permission : Table IssueId DocumentVersion := fun _ => none
  stoppedAt : Table IssueId DocumentVersion := fun _ => none
  waitingForChild : Table IssueId IssueId := fun _ => none
  personWait : Table IssueId Bool := fun _ => none
  wanted : Table SessionId (IssueId × Bool) := fun _ => none
  reports : Table SessionId Report := fun _ => none
  architectReceived : Table SessionId Report := fun _ => none
  requests : Table RequestId StatusRequest := fun _ => none

def AgentFacts.observe (g : AgentFacts) (d : DispatchFacts) (edit : DispatchChange) : AgentFacts :=
  let g := { g with observations := g.observations.receive d edit }
  match edit with
  | .parent i _ => { g with parents := put g.parents i (d.parent i) }
  | .approval i version _ => { g with approvals := put g.approvals (i, version) (d.approvals (i, version)) }
  | _ => g

def AgentFacts.canAskForWorker (g : AgentFacts) (d : DispatchFacts) (i : IssueId) : Prop :=
  ∃ version, g.plan i = some version ∧ g.permission i = some version ∧
    d.approvals (i, version) = some .approved ∧ g.stoppedAt i ≠ some version ∧
    ∀ child, g.waitingForChild i = some child → d.status child = some .done

structure ControllerFacts where
  observations : IssueObservation := {}
  priority : Table IssueId Nat := fun _ => none

structure State where
  dispatch : DispatchFacts := {}
  daemon : DaemonFacts := {}
  agent : AgentFacts := {}
  controller : ControllerFacts := {}

def State.liveArchitect (s : State) (i : IssueId) (a : SessionId) : Prop :=
  s.daemon.architectHolder i = some a ∧ s.daemon.sessions a = some ⟨i, .architect, .running⟩

def State.eligible (s : State) (i : IssueId) : Prop :=
  s.dispatch.managed i = some true ∧
    ∃ status, s.dispatch.status i = some status ∧ status.working = true

def State.toldPersonWait (s : State) (i : IssueId) : Bool :=
  s.dispatch.waitingForPerson i == some true && s.agent.personWait i == some true

def State.rank (s : State) (i : IssueId) : Nat := (s.controller.priority i).getD i

def State.canAdmit (s : State) (i : IssueId) : Prop :=
  s.eligible i ∧ s.toldPersonWait i = false ∧ i ∉ s.daemon.slots ∧
    s.daemon.slots.length < s.daemon.capacity ∧
    ∀ j, s.eligible j → j ∉ s.daemon.slots →
      s.rank i < s.rank j ∨ (s.rank i = s.rank j ∧ i ≤ j)

def State.request (s : State) (id : RequestId) : Option StatusRequest :=
  match id.requester with
  | .daemon => s.daemon.requests id
  | .architect => s.agent.requests id

-- A requester can send a fresh attempt after a reasoned refusal. The next action is
-- not forced here, and another attempt uses the requester's own current observation.
def State.freshAttempt (s : State) (id : RequestId) : Prop :=
  s.request id = none ∧ (id.attempt = 0 ∨ ∃ old < id.attempt, ∃ reason,
    s.dispatch.answers { id with attempt := old } = some (.refused reason))

def Observes (o : IssueObservation) (d : DispatchFacts) (edit : DispatchChange) : Prop :=
  d.retainedFrom ≤ o.consumed ∧ o.consumed < d.published ∧
    d.changes[o.consumed]? = some edit

inductive Action where
  | record (edit : DispatchChange)
  | prune (first : Nat)
  | readGap
  | publish (index : Nat) (edit : DispatchChange)
  | observe (index : Nat) (edit : DispatchChange)
  | givePlan (issue : IssueId) (version : DocumentVersion)
  | allowWork (issue : IssueId) (version : DocumentVersion)
  | stopPlan (issue : IssueId) (version : DocumentVersion)
  | awaitPerson (issue : IssueId)
  | awaitChild (issue child : IssueId)
  | wantSession (architect session : SessionId) (issue : IssueId) (wanted : Bool)
  | sessionState (session : SessionId) (value : Session)
  | report (session : SessionId) (value : Report)
  | receiveReport (architect worker : SessionId)
  | requestStatus (id : RequestId) (request : StatusRequest)
  | statusAnswer (id : RequestId) (request : StatusRequest) (reply : StatusReply)
  | prioritize (issue : IssueId) (priority : Nat)
  | repeatStatus (id : RequestId) (request : StatusRequest)
  | replayStatusAnswer (id : RequestId) (reply : StatusReply)
  | releaseSlot (issue : IssueId)
  | idle
  deriving Repr

-- A component can read another's event but can only write its own portion of State.
inductive Step : State → Part → Action → State → Prop where
  | record (s : State) (c : DispatchChange) :
      Step s .dispatch (.record c) { s with dispatch := s.dispatch.applyChange c }
  | publish (s : State) (c : DispatchChange)
      (queued : s.dispatch.changes[s.dispatch.published]? = some c) :
      Step s .dispatch (.publish s.dispatch.published c) { s with dispatch := s.dispatch.publish }
  | prune (s : State) (first : Nat) (advance : s.dispatch.retainedFrom < first)
      (published : first ≤ s.dispatch.published) :
      Step s .dispatch (.prune first) { s with dispatch := { s.dispatch with retainedFrom := first } }
  | answerStatus (s : State) (id : RequestId) (r : StatusRequest) (reply : StatusReply)
      (sent : s.request id = some r) (unanswered : s.dispatch.answers id = none)
      (valid : s.dispatch.validReply r reply) :
      Step s .dispatch (.statusAnswer id r reply) { s with dispatch := s.dispatch.answer id r reply }
  | repeatDaemonStatus (s : State) (id : RequestId) (r : StatusRequest)
      (daemon : id.requester = .daemon) (sent : s.request id = some r)
      (pending : s.dispatch.answers id = none) : Step s .daemon (.repeatStatus id r) s
  | repeatArchitectStatus (s : State) (id : RequestId) (r : StatusRequest)
      (agent : id.requester = .architect) (sent : s.request id = some r)
      (pending : s.dispatch.answers id = none) : Step s .agent (.repeatStatus id r) s
  | replayStatusAnswer (s : State) (id : RequestId) (reply : StatusReply)
      (answered : s.dispatch.answers id = some reply) : Step s .dispatch (.replayStatusAnswer id reply) s
  | daemonObserve (s : State) (c : DispatchChange)
      (published : Observes s.daemon.observations s.dispatch c) :
      Step s .daemon (.observe s.daemon.observations.consumed c) { s with daemon :=
        { s.daemon with observations := s.daemon.observations.receive s.dispatch c } }
  | architectObserve (s : State) (c : DispatchChange)
      (published : Observes s.agent.observations s.dispatch c) :
      Step s .agent (.observe s.agent.observations.consumed c)
        { s with agent := s.agent.observe s.dispatch c }
  | controllerObserve (s : State) (c : DispatchChange)
      (published : Observes s.controller.observations s.dispatch c) :
      Step s .controller (.observe s.controller.observations.consumed c) { s with controller :=
        { s.controller with observations := s.controller.observations.receive s.dispatch c } }
  | daemonReadGap (s : State) (gap : s.daemon.observations.consumed < s.dispatch.retainedFrom) :
      Step s .daemon .readGap { s with daemon :=
        { s.daemon with observations := .rescan s.dispatch } }
  | architectReadGap (s : State) (gap : s.agent.observations.consumed < s.dispatch.retainedFrom) :
      Step s .agent .readGap { s with agent :=
        { s.agent with
          observations := .rescan s.dispatch
          parents := s.dispatch.parent
          approvals := s.dispatch.approvals } }
  | controllerReadGap (s : State) (gap : s.controller.observations.consumed < s.dispatch.retainedFrom) :
      Step s .controller .readGap { s with controller :=
        { s.controller with observations := .rescan s.dispatch } }
  | startArchitect (s : State) (a : SessionId) (i : IssueId)
      (current : s.dispatch.status i = some .todo)
      (admitted : s.canAdmit i)
      (vacant : s.daemon.architectHolder i = none) (fresh : s.daemon.sessions a = none) :
      Step s .daemon (.sessionState a ⟨i, .architect, .starting⟩) { s with daemon :=
        { s.daemon with
          sessions := put s.daemon.sessions a (some ⟨i, .architect, .starting⟩)
          architectHolder := put s.daemon.architectHolder i (some a)
          slots := i :: s.daemon.slots } }
  | givePlan (s : State) (a : SessionId) (i : IssueId) (version : DocumentVersion)
      (architect : s.liveArchitect i a) :
      Step s .agent (.givePlan i version) { s with agent :=
        { s.agent with plan := put s.agent.plan i (some version) } }
  | allowWork (s : State) (a : SessionId) (i : IssueId) (version : DocumentVersion)
      (architect : s.liveArchitect i a) (plan : s.agent.plan i = some version)
      (approved : s.dispatch.approvals (i, version) = some .approved) :
      Step s .agent (.allowWork i version) { s with agent :=
        { s.agent with permission := put s.agent.permission i (some version) } }
  | stopPlan (s : State) (a : SessionId) (i : IssueId) (version : DocumentVersion)
      (architect : s.liveArchitect i a) (plan : s.agent.plan i = some version) :
      Step s .agent (.stopPlan i version) { s with agent :=
        { s.agent with stoppedAt := put s.agent.stoppedAt i (some version) } }
  | awaitChild (s : State) (a : SessionId) (i child : IssueId)
      (architect : s.liveArchitect i a) (parent : s.dispatch.parent child = some i) :
      Step s .agent (.awaitChild i child) { s with agent :=
        { s.agent with waitingForChild := put s.agent.waitingForChild i (some child) } }
  | wantSession (s : State) (a worker : SessionId) (i : IssueId) (want : Bool)
      (architect : s.liveArchitect i a) (ready : want = true → s.agent.canAskForWorker s.dispatch i) :
      Step s .agent (.wantSession a worker i want) { s with agent :=
        { s.agent with wanted := put s.agent.wanted worker (some (i, want)) } }
  | startWorker (s : State) (a : SessionId) (i : IssueId)
      (wanted : s.agent.wanted a = some (i, true)) (fresh : s.daemon.sessions a = none)
      (slot : i ∈ s.daemon.slots) (eligible : s.eligible i) (noWait : s.toldPersonWait i = false) :
      Step s .daemon (.sessionState a ⟨i, .worker, .starting⟩) { s with daemon :=
        { s.daemon with sessions := put s.daemon.sessions a (some ⟨i, .worker, .starting⟩) } }
  | running (s : State) (a : SessionId) (i : IssueId) (role : Role)
      (starting : s.daemon.sessions a = some ⟨i, role, .starting⟩) :
      Step s .daemon (.sessionState a ⟨i, role, .running⟩) { s with daemon :=
        { s.daemon with sessions := put s.daemon.sessions a (some ⟨i, role, .running⟩) } }
  | endWorker (s : State) (a : SessionId) (i : IssueId) (prior : SessionState)
      (wanted : s.agent.wanted a = some (i, false))
      (session : s.daemon.sessions a = some ⟨i, .worker, prior⟩) :
      Step s .daemon (.sessionState a ⟨i, .worker, .ended⟩) { s with daemon :=
        { s.daemon with sessions := put s.daemon.sessions a (some ⟨i, .worker, .ended⟩) } }
  | died (s : State) (a : SessionId) (i : IssueId) (role : Role) (prior : SessionState)
      (session : s.daemon.sessions a = some ⟨i, role, prior⟩)
      (live : prior = .starting ∨ prior = .running ∨ prior = .waiting) :
      Step s .daemon (.sessionState a ⟨i, role, .dead⟩) { s with daemon :=
        { s.daemon with sessions := put s.daemon.sessions a (some ⟨i, role, .dead⟩) } }
  | report (s : State) (a : SessionId) (i : IssueId) (role : Role) (r : Report)
      (running : s.daemon.sessions a = some ⟨i, role, .running⟩) (fresh : s.agent.reports a = none) :
      Step s .agent (.report a r) { s with agent :=
        { s.agent with reports := put s.agent.reports a (some r) } }
  -- A new report may give the same judgement as the previous report.
  | reportAgain (s : State) (a : SessionId) (i : IssueId) (role : Role) (r : Report)
      (running : s.daemon.sessions a = some ⟨i, role, .running⟩)
      (unchanged : s.agent.reports a = some r) : Step s .agent (.report a r) s
  | architectReceives (s : State) (a worker : SessionId) (i : IssueId)
      (workerState : SessionState) (r : Report)
      (architect : s.liveArchitect i a)
      (session : s.daemon.sessions worker = some ⟨i, .worker, workerState⟩)
      (sent : s.agent.reports worker = some r) (unread : s.agent.architectReceived worker = none) :
      Step s .agent (.receiveReport a worker) { s with agent :=
        { s.agent with architectReceived := put s.agent.architectReceived worker (some r) } }
  | requestInProgress (s : State) (a : SessionId) (k : Nat) (i : IssueId)
      (architect : s.liveArchitect i a)
      (current : s.dispatch.status i = some .todo)
      (fresh : s.freshAttempt ⟨.daemon, a, k⟩) :
      Step s .daemon (.requestStatus ⟨.daemon, a, k⟩ ⟨i, .todo, .in_progress⟩)
        { s with daemon := { s.daemon with
            requests := put s.daemon.requests ⟨.daemon, a, k⟩ (some ⟨i, .todo, .in_progress⟩) } }
  | requestArchitectMove (s : State) (a : SessionId) (k : Nat) (r : StatusRequest)
      (architect : s.liveArchitect r.issue a)
      (current : s.dispatch.status r.issue = some r.expected)
      (legal : ArchitectMove r.expected r.next)
      (fresh : s.freshAttempt ⟨.architect, a, k⟩) :
      Step s .agent (.requestStatus ⟨.architect, a, k⟩ r)
        { s with agent := { s.agent with requests := put s.agent.requests ⟨.architect, a, k⟩ (some r) } }
  | prioritize (s : State) (i : IssueId) (p : Nat) :
      Step s .controller (.prioritize i p) { s with controller :=
        { s.controller with priority := put s.controller.priority i (some p) } }
  | awaitPerson (s : State) (a : SessionId) (i : IssueId)
      (architect : s.liveArchitect i a) (openToldAsk : s.dispatch.waitingForPerson i = some true) :
      Step s .agent (.awaitPerson i) { s with agent :=
        { s.agent with personWait := put s.agent.personWait i (some true) } }
  | releaseSlot (s : State) (i : IssueId)
      (held : i ∈ s.daemon.slots)
      (release : ¬ s.eligible i ∨ s.toldPersonWait i = true ∨
        ∀ a role state, s.daemon.sessions a = some ⟨i, role, state⟩ →
          state = .dead ∨ state = .ended) :
      Step s .daemon (.releaseSlot i) { s with daemon :=
        { s.daemon with slots := s.daemon.slots.filter (· != i) } }
  | idle (s : State) (p : Part) : Step s p .idle s

end Engine
