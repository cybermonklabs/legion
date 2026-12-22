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

-- The spellings are the Dispatch wire values, not daemon task or phase names.
inductive IssueStatus where
  | triage | icebox | backlog | todo | in_progress | testing | needs_review | retro | done
  deriving DecidableEq, Repr

inductive Approval where
  | requested | approved | changesRequested
  deriving DecidableEq, Repr

inductive CheckState where
  | pending | passed | failed
  deriving DecidableEq, Repr

inductive DispatchChange where
  | status (issue : IssueId) (value : IssueStatus)
  | parent (issue : IssueId) (value : Option IssueId)
  | document (issue : IssueId) (id : DocumentId) (revision : Nat)
  | approval (issue : IssueId) (id : ApprovalId) (value : Approval)
  | check (issue : IssueId) (id : CheckId) (value : CheckState)
  | personWait (issue : IssueId) (waiting : Bool)
  deriving Repr

abbrev Table (Key Value : Type) := Key → Option Value

def put [DecidableEq Key] (rows : Table Key Value) (key : Key) (value : Option Value) :
    Table Key Value := fun i => if i = key then value else rows i

structure DispatchFacts where
  status : Table IssueId IssueStatus := fun _ => none
  parent : Table IssueId IssueId := fun _ => none
  documents : Table (IssueId × DocumentId) Nat := fun _ => none
  approvals : Table (IssueId × ApprovalId) Approval := fun _ => none
  checks : Table (IssueId × CheckId) CheckState := fun _ => none
  waitingForPerson : Table IssueId Bool := fun _ => none
  changes : List DispatchChange := []
  published : Nat := 0
  answered : Table SessionId Bool := fun _ => none

def DispatchFacts.applyChange (d : DispatchFacts) (edit : DispatchChange) : DispatchFacts :=
  let d := { d with changes := d.changes ++ [edit] }
  match edit with
  | .status i v => { d with status := put d.status i (some v) }
  | .parent i p => { d with parent := put d.parent i p }
  | .document i id v => { d with documents := put d.documents (i, id) (some v) }
  | .approval i id v => { d with approvals := put d.approvals (i, id) (some v) }
  | .check i id v => { d with checks := put d.checks (i, id) (some v) }
  | .personWait i v => { d with waitingForPerson := put d.waitingForPerson i (some v) }

def DispatchFacts.publish (d : DispatchFacts) : DispatchFacts :=
  { d with published := d.published + 1 }

structure Session where
  issue : IssueId
  alive : Bool
  deriving DecidableEq, Repr

inductive Report where
  | noStatusChange | propose (next : IssueStatus)
  deriving DecidableEq, Repr

structure StatusRequest where
  issue : IssueId
  expected : IssueStatus
  next : IssueStatus
  deriving DecidableEq, Repr

structure DaemonFacts where
  consumed : Nat := 0
  observed : Table IssueId IssueStatus := fun _ => none
  sessions : Table SessionId Session := fun _ => none
  reports : Table SessionId Report := fun _ => none
  requests : Table SessionId StatusRequest := fun _ => none

def DaemonFacts.observe (d : DaemonFacts) (edit : DispatchChange) : DaemonFacts :=
  let d := { d with consumed := d.consumed + 1 }
  match edit with
  | .status i v => { d with observed := put d.observed i (some v) }
  | _ => d

structure AgentFacts where
  reports : Table SessionId Report := fun _ => none

structure ControllerFacts where
  consumed : Nat := 0
  observed : Table IssueId IssueStatus := fun _ => none
  priority : Table IssueId Nat := fun _ => none
  admission : Table IssueId Bool := fun _ => none

def ControllerFacts.observe (c : ControllerFacts) (edit : DispatchChange) : ControllerFacts :=
  let c := { c with consumed := c.consumed + 1 }
  match edit with
  | .status i v => { c with observed := put c.observed i (some v) }
  | _ => c

structure State where
  dispatch : DispatchFacts := {}
  daemon : DaemonFacts := {}
  agent : AgentFacts := {}
  controller : ControllerFacts := {}

-- Names are protocol events in the abstraction, not API or broker message names.
inductive Action where
  | record (edit : DispatchChange)
  | publish (index : Nat) (edit : DispatchChange)
  | daemonObserve (index : Nat) (edit : DispatchChange)
  | start (session : SessionId) (issue : IssueId)
  | stop (session : SessionId)
  | report (session : SessionId) (value : Report)
  | receiveReport (session : SessionId)
  | requestStatus (session : SessionId) (request : StatusRequest)
  | statusAnswer (session : SessionId) (accepted : Bool)
  | controllerObserve (index : Nat) (edit : DispatchChange)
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
  | answerStatus (s : State) (a : SessionId) (r : StatusRequest) (accept : Bool)
      (sent : s.daemon.requests a = some r) (unanswered : s.dispatch.answered a = none)
      (accepted : accept = decide (s.dispatch.status r.issue = some r.expected)) :
      Step s .dispatch (.statusAnswer a accept) { s with dispatch :=
        let d := if accept then s.dispatch.applyChange (.status r.issue r.next) else s.dispatch
        { d with answered := put d.answered a (some accept) } }
  | daemonObserve (s : State) (c : DispatchChange)
      (visible : s.daemon.consumed < s.dispatch.published)
      (message : s.dispatch.changes[s.daemon.consumed]? = some c) :
      Step s .daemon (.daemonObserve s.daemon.consumed c) { s with daemon := s.daemon.observe c }
  | start (s : State) (a : SessionId) (i : IssueId) (v : IssueStatus)
      (observed : s.daemon.observed i = some v) (openIssue : v ≠ .done)
      (admitted : s.controller.admission i = some true) (fresh : s.daemon.sessions a = none) :
      Step s .daemon (.start a i) { s with daemon :=
        { s.daemon with sessions := put s.daemon.sessions a (some ⟨i, true⟩) } }
  | stop (s : State) (a : SessionId) (i : IssueId)
      (running : s.daemon.sessions a = some ⟨i, true⟩) :
      Step s .daemon (.stop a) { s with daemon :=
        { s.daemon with sessions := put s.daemon.sessions a (some ⟨i, false⟩) } }
  | report (s : State) (a : SessionId) (i : IssueId) (r : Report)
      (running : s.daemon.sessions a = some ⟨i, true⟩) (fresh : s.agent.reports a = none) :
      Step s .agent (.report a r) { s with agent := { reports := put s.agent.reports a (some r) } }
  | receiveReport (s : State) (a : SessionId) (r : Report)
      (sent : s.agent.reports a = some r) (unread : s.daemon.reports a = none) :
      Step s .daemon (.receiveReport a) { s with daemon :=
        { s.daemon with reports := put s.daemon.reports a (some r) } }
  | requestStatus (s : State) (a : SessionId) (r : StatusRequest)
      (running : s.daemon.sessions a = some ⟨r.issue, true⟩)
      (received : s.daemon.reports a = some (.propose r.next))
      (observed : s.daemon.observed r.issue = some r.expected) (changed : r.expected ≠ r.next)
      (fresh : s.daemon.requests a = none) :
      Step s .daemon (.requestStatus a r) { s with daemon :=
        { s.daemon with requests := put s.daemon.requests a (some r) } }
  | controllerObserve (s : State) (c : DispatchChange)
      (visible : s.controller.consumed < s.dispatch.published)
      (message : s.dispatch.changes[s.controller.consumed]? = some c) :
      Step s .controller (.controllerObserve s.controller.consumed c)
        { s with controller := s.controller.observe c }
  | prioritize (s : State) (i : IssueId) (p : Nat) :
      Step s .controller (.prioritize i p) { s with controller :=
        { s.controller with priority := put s.controller.priority i (some p) } }
  | admission (s : State) (i : IssueId) (v : IssueStatus) (allow : Bool)
      (observed : s.controller.observed i = some v) (openIssue : v ≠ .done) :
      Step s .controller (.admission i allow) { s with controller :=
        { s.controller with admission := put s.controller.admission i (some allow) } }
  | idle (s : State) (p : Part) : Step s p .idle s

end Engine
