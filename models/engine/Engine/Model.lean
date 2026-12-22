import Std

namespace Engine

abbrev IssueId := Nat
abbrev SessionId := Nat
abbrev DocumentId := Nat
abbrev ApprovalId := Nat
abbrev CheckId := Nat

inductive Part where
  | dispatch | daemon | agent | controller
  deriving DecidableEq, Repr

-- These are Dispatch wire values, not daemon task or phase names.
inductive IssueStatus where
  | triage | icebox | backlog | todo | in_progress | testing | needs_review | retro | done
  deriving DecidableEq, Repr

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
  | approval (issue : IssueId) (id : ApprovalId) (value : Approval)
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
  approvals : Table (IssueId × ApprovalId) Approval := fun _ => none
  checks : Table (IssueId × CheckId) CheckState := fun _ => none
  waitingForPerson : Table IssueId Bool := fun _ => none
  changes : List DispatchChange := []
  published : Nat := 0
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

def IssueObservation.receive (o : IssueObservation) (edit : DispatchChange) : IssueObservation :=
  let o := { o with consumed := o.consumed + 1 }
  match edit with
  | .status i v => { o with statuses := put o.statuses i (some v) }
  | _ => o

structure DaemonFacts where
  observations : IssueObservation := {}
  sessions : Table SessionId Session := fun _ => none
  requests : Table RequestId StatusRequest := fun _ => none

structure AgentFacts where
  observations : IssueObservation := {}
  wanted : Table SessionId (IssueId × Bool) := fun _ => none
  reports : Table SessionId Report := fun _ => none
  architectReceived : Table SessionId Report := fun _ => none
  requests : Table RequestId StatusRequest := fun _ => none

structure ControllerFacts where
  observations : IssueObservation := {}
  priority : Table IssueId Nat := fun _ => none
  admission : Table IssueId Bool := fun _ => none

structure State where
  dispatch : DispatchFacts := {}
  daemon : DaemonFacts := {}
  agent : AgentFacts := {}
  controller : ControllerFacts := {}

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
  o.consumed < d.published ∧ d.changes[o.consumed]? = some edit

inductive Action where
  | record (edit : DispatchChange)
  | publish (index : Nat) (edit : DispatchChange)
  | observe (index : Nat) (edit : DispatchChange)
  | wantSession (architect session : SessionId) (issue : IssueId) (wanted : Bool)
  | sessionState (session : SessionId) (value : Session)
  | report (session : SessionId) (value : Report)
  | receiveReport (architect worker : SessionId)
  | requestStatus (id : RequestId) (request : StatusRequest)
  | statusAnswer (id : RequestId) (request : StatusRequest) (reply : StatusReply)
  | prioritize (issue : IssueId) (priority : Nat)
  | admission (issue : IssueId) (allow : Bool)
  | idle
  deriving Repr

-- A component can read another's event but can only write its own portion of State.
inductive Step : State → Part → Action → State → Prop where
  | record (s : State) (c : DispatchChange) :
      Step s .dispatch (.record c) { s with dispatch := s.dispatch.applyChange c }
  | publish (s : State) (c : DispatchChange)
      (queued : s.dispatch.changes[s.dispatch.published]? = some c) :
      Step s .dispatch (.publish s.dispatch.published c) { s with dispatch := s.dispatch.publish }
  | answerStatus (s : State) (id : RequestId) (r : StatusRequest) (reply : StatusReply)
      (sent : s.request id = some r) (unanswered : s.dispatch.answers id = none)
      (valid : s.dispatch.validReply r reply) :
      Step s .dispatch (.statusAnswer id r reply) { s with dispatch := s.dispatch.answer id r reply }
  | daemonObserve (s : State) (c : DispatchChange)
      (published : Observes s.daemon.observations s.dispatch c) :
      Step s .daemon (.observe s.daemon.observations.consumed c) { s with daemon :=
        { s.daemon with observations := s.daemon.observations.receive c } }
  | architectObserve (s : State) (c : DispatchChange)
      (published : Observes s.agent.observations s.dispatch c) :
      Step s .agent (.observe s.agent.observations.consumed c) { s with agent :=
        { s.agent with observations := s.agent.observations.receive c } }
  | controllerObserve (s : State) (c : DispatchChange)
      (published : Observes s.controller.observations s.dispatch c) :
      Step s .controller (.observe s.controller.observations.consumed c) { s with controller :=
        { s.controller with observations := s.controller.observations.receive c } }
  | startArchitect (s : State) (a : SessionId) (i : IssueId)
      (observed : s.daemon.observations.statuses i = some .todo)
      (admitted : s.controller.admission i = some true) (fresh : s.daemon.sessions a = none) :
      Step s .daemon (.sessionState a ⟨i, .architect, .starting⟩) { s with daemon :=
        { s.daemon with sessions := put s.daemon.sessions a (some ⟨i, .architect, .starting⟩) } }
  | wantSession (s : State) (a worker : SessionId) (i : IssueId) (want : Bool)
      (architect : s.daemon.sessions a = some ⟨i, .architect, .running⟩) :
      Step s .agent (.wantSession a worker i want) { s with agent :=
        { s.agent with wanted := put s.agent.wanted worker (some (i, want)) } }
  | startWorker (s : State) (a : SessionId) (i : IssueId)
      (wanted : s.agent.wanted a = some (i, true)) (fresh : s.daemon.sessions a = none) :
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
  | architectReceives (s : State) (a worker : SessionId) (i : IssueId)
      (workerState : SessionState) (r : Report)
      (architect : s.daemon.sessions a = some ⟨i, .architect, .running⟩)
      (session : s.daemon.sessions worker = some ⟨i, .worker, workerState⟩)
      (sent : s.agent.reports worker = some r) (unread : s.agent.architectReceived worker = none) :
      Step s .agent (.receiveReport a worker) { s with agent :=
        { s.agent with architectReceived := put s.agent.architectReceived worker (some r) } }
  | requestInProgress (s : State) (a : SessionId) (k : Nat) (i : IssueId)
      (architect : s.daemon.sessions a = some ⟨i, .architect, .running⟩)
      (observed : s.daemon.observations.statuses i = some .todo)
      (fresh : s.freshAttempt ⟨.daemon, a, k⟩) :
      Step s .daemon (.requestStatus ⟨.daemon, a, k⟩ ⟨i, .todo, .in_progress⟩)
        { s with daemon := { s.daemon with
            requests := put s.daemon.requests ⟨.daemon, a, k⟩ (some ⟨i, .todo, .in_progress⟩) } }
  | requestDone (s : State) (a : SessionId) (k : Nat) (i : IssueId)
      (architect : s.daemon.sessions a = some ⟨i, .architect, .running⟩)
      (observed : s.agent.observations.statuses i = some .in_progress)
      (fresh : s.freshAttempt ⟨.architect, a, k⟩) :
      Step s .agent (.requestStatus ⟨.architect, a, k⟩ ⟨i, .in_progress, .done⟩)
        { s with agent := { s.agent with
            requests := put s.agent.requests ⟨.architect, a, k⟩ (some ⟨i, .in_progress, .done⟩) } }
  | prioritize (s : State) (i : IssueId) (p : Nat) :
      Step s .controller (.prioritize i p) { s with controller :=
        { s.controller with priority := put s.controller.priority i (some p) } }
  | admission (s : State) (i : IssueId) (allow : Bool)
      (observed : s.controller.observations.statuses i = some .todo) :
      Step s .controller (.admission i allow) { s with controller :=
        { s.controller with admission := put s.controller.admission i (some allow) } }
  | idle (s : State) (p : Part) : Step s p .idle s

end Engine
