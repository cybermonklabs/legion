import Engine.TimedFleet
import Engine.OpaqueModeDrain

namespace Engine.V7.NativeDrain

open Engine.V6
open OpaqueModeDrain (Mode Phase Kind Effect Disposition Process)

abbrev Addr := Kind × Nat

def address (e : Effect) : Addr := (e.kind, e.id)

def world (s : TimedFleet.State) : World := s.fleet.engine.world

def issueMode (x : Issue) : Mode := if x.stepless then .a2 else .a1

structure Control where
  phase : Phase := .active .a2
  epoch : Nat := 0
  process : Process := .running

structure Rows where
  effects : Table Addr Effect := fun _ => none
  receipts : Table Addr Nat := fun _ => none
  dispositions : Table Addr Disposition := fun _ => none
  transfers : Table Addr Nat := fun _ => none
  startCancellation : Table SessionId Nat := fun _ => none
  issuedAt : Table Addr Nat := fun _ => none

structure Ledger extends Control, Rows where

/-- This is a committed work request, not a start ticket. Both its reserved
attempt and its original owed time predate the mode fence. -/
structure CommittedWorker where
  obligation : Nat
  decision : AuthoredDecision
  clock : OwedRecord
  deriving DecidableEq, Repr

structure WorkerCancellation where
  source : CommittedWorker
  fence : Nat
  successor : Option Nat
  deriving DecidableEq, Repr

structure State where
  control : Table IssueId Control := fun _ => none
  rows : IssueId → Rows := fun _ => {}
  committedWorkers : List CommittedWorker := []
  workerCuts : Table (IssueId × Nat) (List CommittedWorker) := fun _ => none
  workerCancellations : Table SessionId WorkerCancellation := fun _ => none

def State.ledger (s : State) (f : TimedFleet.State) (i : IssueId) : Ledger where
  toControl := (s.control i).getD
    ((((world f).dispatch.issues i).map fun x =>
      ({ phase := .active (issueMode x), epoch := x.modeEpoch } : Control)).getD {})
  toRows := s.rows i

def State.setControl (s : State) (i : IssueId) (c : Control) : State :=
  { s with control := put s.control i (some c) }

def State.setRows (s : State) (i : IssueId) (r : Rows) : State :=
  { s with rows := fun j => if j = i then r else s.rows j }

def Rows.dispose (r : Rows) (addr : Addr) (d : Disposition) : Rows :=
  { r with dispositions := put r.dispositions addr (some d) }

def Ledger.covered (l : Ledger) : Prop :=
  ∀ a e, l.effects a = some e → ∃ d, l.dispositions a = some d

def Ledger.activeAt (l : Ledger) (x : Issue) (e : Effect) : Prop :=
  l.process ≠ .crashed ∧ l.phase = .active e.mode ∧ l.epoch = e.epoch ∧
    x.modeEpoch = e.epoch ∧ issueMode x = e.mode

def InDrain (s : State) (f : TimedFleet.State) (i : IssueId) : Prop :=
  let l := s.ledger f i
  l.process ≠ .crashed ∧ ∃ old target, l.phase = .draining old target

-- Read only the row addressed by the event. The work-answer case uses the
-- durable request to identify the affected work, and the keyed before/after
-- decision rows to distinguish a commit from a replay of its answer.
private def authors (f t : TimedFleet.State) (e : TimedFleet.Event)
    (i : IssueId) (a : Addr) : Bool :=
  let b := world f
  let c := world t
  let (kind, id) := a
  match e, kind with
  | .start k sid, .start | .worker k sid, .start | .retryWorker k _ sid, .start =>
      decide (sid = id ∧ k.issue = i ∧ f.starts id = none) &&
        ((t.starts id).any fun ticket => decide (ticket.key = k))
  | .base (.admission (.reserve rid)), .admissionGrant generation =>
      decide (rid = id ∧ f.fleet.grants id = none) &&
        ((t.fleet.grants id).any fun r => decide (r.key.issue = i)) &&
        ((b.dispatch.issues i).any fun x => decide (x.modeEpoch = generation))
  | .base (.engine (.engine (.reportAuthored rid))), .reportAcceptance =>
      decide (rid = id ∧ b.agents.reports id = none) &&
        ((c.agents.reports id).any fun r => decide (r.key.issue = i))
  | .base (.engine (.engine (.workDecided did))), .workDecision =>
      decide (did = id ∧ b.agents.decisions id = none) &&
        ((c.agents.decisions id).any fun d => decide (d.key.issue = i))
  | .base (.terminal (.submit rid)), .terminalRequest =>
      decide (rid = id ∧ f.fleet.finalRequests id = none) &&
        ((t.fleet.finalRequests id).any fun r => decide (r.key.issue = i))
  | .base (.engine (.engine (.authorAsk rid _))), .personAsk =>
      decide (rid = id ∧ b.agents.personAskIntents id = none) &&
        ((c.agents.personAskIntents id).any fun r => decide (r.key.issue = i))
  | .base (.engine (.engine (.waitDeclared wi))), .wait dl =>
      decide (wi = i ∧ b.agents.waitRequests i ≠ c.agents.waitRequests i) &&
        ((c.agents.waitRequests i).any fun w => decide (w.id = id ∧ w.key.issue = i ∧ w.deadline = dl))
  | _, _ => false

private def authoredEpoch (t : TimedFleet.State) (e : TimedFleet.Event) (x : Issue)
    (id : Nat) : Nat :=
  match e with
  | .base (.engine (.engine (.reportAuthored _))) =>
      ((world t).agents.reports id).map AuthoredReport.modeEpoch |>.getD x.modeEpoch
  | .base (.engine (.engine (.workDecided _))) =>
      ((world t).agents.decisions id).map AuthoredDecision.modeEpoch |>.getD x.modeEpoch
  | .base (.terminal (.submit _)) =>
      (t.fleet.finalRequests id).map (fun
        | .close _ _ epoch _ | .stop _ _ epoch _ => epoch) |>.getD x.modeEpoch
  | _ => x.modeEpoch

/-- A send queues the execution grant for the connection using the durable
intent's stamp, not the epoch at connection time. -/
def captureQueue (s : State) (f t : TimedFleet.State) (e : TimedFleet.Event)
    (i : IssueId) (a : Addr) : Option Effect :=
  match e, a.1 with
  | .send id, .executionGrant =>
    if a.2 = id then
      match (world f).daemon.attempts id, (s.rows i).effects (.start, id) with
      | some attempt, some intent =>
        if attempt.key.issue = i ∧ t.sent id = some () then
          some { intent with kind := .executionGrant } else none
      | _, _ => none
    else none
  | _, _ =>
    if authors f t e i a then
      ((world f).dispatch.issues i).map fun x => ⟨a.2, a.1, issueMode x, authoredEpoch t e x a.2⟩
    else none

/-- A receipt describes an actual consumer edge, not an authored input or a
transport reply. Merge train events do not enter this classifier. -/
def captureCommit (f t : TimedFleet.State) (e : TimedFleet.Event)
    (i : IssueId) (a : Addr) : Bool :=
  let b := world f
  let c := world t
  let (kind, id) := a
  match e, kind with
  | .send sid, .start =>
      decide (sid = id ∧ t.sent id = some ()) &&
        ((b.daemon.attempts id).any fun attempt =>
          decide (attempt.key.issue = i ∧ c.daemon.runtimeOutbox id = some attempt.key))
  | .connected sid, .executionGrant =>
      decide (sid = id ∧ t.results id = some (.running f.now)) &&
        ((b.daemon.attempts id).any fun attempt =>
          decide (attempt.key.issue = i ∧
            c.daemon.attempts id = some { attempt with phase := .running }))
  | .base (.admission (.reply rid)), .admissionGrant generation =>
      decide (rid = id ∧ f.fleet.grantReplies id = none) &&
        (match t.fleet.grantReplies id with | some (.committed _) => true | _ => false) &&
        ((f.fleet.grants id).any fun r => decide (r.key.issue = i)) &&
        ((b.dispatch.issues i).any fun x => decide (x.modeEpoch = generation))
  | .base (.work (.answer rid)), .reportAcceptance =>
      (match f.fleet.workRequests rid with | some (.deliver report) => decide (report = id) | _ => false) &&
        decide (b.dispatch.recordedReports id = none) &&
        ((c.dispatch.recordedReports id).any fun r => decide (r.key.issue = i))
  | .base (.work (.answer rid)), .workDecision =>
      match f.fleet.workRequests rid with
      | some (.commit obligation d) =>
        decide (obligation = id ∧ d.key.issue = i ∧ b.agents.decisions id = some d ∧
          b.dispatch.decided id = none ∧ c.dispatch.decided id = some d.work)
      | _ => false
  | .base (.terminal (.answer rid)), .terminalRequest =>
      decide (rid = id ∧ f.fleet.finalReplies id = none ∧ t.fleet.finalReplies id = some .committed) &&
        ((f.fleet.finalRequests id).any fun r => decide (r.key.issue = i))
  | .base (.engine (.engine (.commitAsk rid))), .personAsk =>
      decide (rid = id ∧ b.dispatch.personAsks id = none) &&
        ((c.dispatch.personAsks id).any fun r => decide (r.key.issue = i))
  | .base (.engine (.engine (.waitAccepted wi))), .wait dl =>
      decide (wi = i ∧ b.daemon.acceptedWaits i ≠ c.daemon.acceptedWaits i) &&
        ((c.daemon.acceptedWaits i).any fun w => decide (w.id = id ∧ w.key.issue = i ∧ w.deadline = dl))
  | _, _ => false

/-- Bind this check to the runner's evidence for the underlying fleet step.
Authorization reads the pre-state; a same-edge queue write is not commit evidence. -/
structure FleetCapture (s : State) (f : TimedFleet.State) (e : TimedFleet.Event)
    (t : TimedFleet.State) : Prop where
  queue : ∀ i a effect, captureQueue s f t e i a = some effect →
    address effect = a ∧ (s.rows i).effects a = none ∧
      ∃ x, (world f).dispatch.issues i = some x ∧ (s.ledger f i).activeAt x effect
  commit : ∀ i a, captureCommit f t e i a = true →
    ∃ effect x, (s.rows i).effects a = some effect ∧ address effect = a ∧
      (world f).dispatch.issues i = some x ∧ (s.ledger f i).activeAt x effect ∧
      (s.rows i).receipts a = none ∧ (s.rows i).dispositions a = none ∧
      (match e with | .send _ | .connected _ => x.stepless = true | _ => True)
  modes : ∀ i x, (world f).dispatch.issues i = some x →
    ∃ y, (world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless

private def captureIssuedAt (s : State) (f t : TimedFleet.State) (e : TimedFleet.Event)
    (issue : IssueId) (a : Addr) : Option Nat :=
  if (captureQueue s f t e issue a).isSome then
    match a.1 with
    | .start | .wait _ => some f.now
    | .executionGrant => (s.rows issue).issuedAt (.start, a.2)
    | _ => none
  else none

private def State.captureWorkerCommit (s : State) (f t : TimedFleet.State)
    (event : TimedFleet.Event) : Option CommittedWorker :=
  match event with
  | .base (.work (.answer transport)) =>
    match f.fleet.workRequests transport with
    | some (.commit owed d) =>
      let i := d.key.issue
      let address : Addr := (.workDecision, owed)
      if captureCommit f t event i address &&
          decide ((s.rows i).effects address = some ⟨owed, .workDecision, .a2, d.modeEpoch⟩) then
        ((world f).dispatch.obligations owed).map fun clock => ⟨owed, d, clock⟩
      else none
    | _ => none
  | _ => none

def State.afterFleet (s : State) (f : TimedFleet.State) (e : TimedFleet.Event)
    (t : TimedFleet.State) : State :=
  { s with
    committedWorkers := match s.captureWorkerCommit f t e with
      | some worker => worker :: s.committedWorkers
      | none => s.committedWorkers
    rows := fun i =>
      let r := s.rows i
      { r with
        effects := fun a => (captureQueue s f t e i a).orElse fun _ => r.effects a
        receipts := fun a =>
          if captureCommit f t e i a then (r.effects a).map Effect.epoch else r.receipts a
        issuedAt := fun a => (r.issuedAt a).orElse fun _ => captureIssuedAt s f t e i a } }

/-- The unchecked-epoch control uses one actual send of an older stamped
start. The same stored stamp supplies the execution grant's typed address. -/
def StaleStartSend (s : State) (f t : TimedFleet.State) (e : TimedFleet.Event)
    (i : IssueId) (intent : Effect) : Prop :=
  e = .send intent.id ∧
  (s.rows i).effects (.start, intent.id) = some intent ∧
  intent.kind = .start ∧
  captureCommit f t e i (.start, intent.id) = true ∧
  (s.ledger f i).process ≠ .crashed ∧ intent.epoch < (s.ledger f i).epoch

/-- On a composed edge, the concrete fleet record determines the addressed
effect. An old fixture may start midway through a fleet trace, without its
authoring edge; the configured boot has no such seeded fleet records. -/
def State.permitsFleet (s : State) (f : TimedFleet.State) (e : TimedFleet.Event)
    (t : TimedFleet.State) (variant : OpaqueModeDrain.Variant) : Prop :=
  (∀ i x, (world f).dispatch.issues i = some x →
    ∃ y, (world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) ∧
  (∀ i a effect, captureQueue s f t e i a = some effect →
    address effect = a ∧ (s.rows i).effects a = none ∧
      ∃ x, (world f).dispatch.issues i = some x ∧
        (if variant = .uncheckedEpoch then (s.ledger f i).activeAt x effect ∨
          ∃ intent, a = (.executionGrant, intent.id) ∧ effect = { intent with kind := .executionGrant } ∧
            StaleStartSend s f t e i intent
        else (s.ledger f i).activeAt x effect)) ∧
  (∀ i a, captureCommit f t e i a = true →
    (∀ effect, (s.rows i).effects a = some effect →
      ∃ x, (world f).dispatch.issues i = some x ∧
        ((s.ledger f i).activeAt x effect ∨
          variant = .uncheckedEpoch ∧ a = (.start, effect.id) ∧ StaleStartSend s f t e i effect) ∧
        (s.rows i).receipts a = none ∧ (s.rows i).dispositions a = none ∧
        match e with | .send _ | .connected _ => x.stepless = true | _ => True) ∧
    ((s.rows i).effects a = none → s.control i = none))

theorem State.permitsUntracked {s : State} {f t : TimedFleet.State} {event : TimedFleet.Event}
    {variant : OpaqueModeDrain.Variant}
    (noControl : ∀ i, s.control i = none)
    (noRows : ∀ i a, (s.rows i).effects a = none)
    (noQueue : ∀ i a, captureQueue s f t event i a = none)
    (same : ∀ i x, (world f).dispatch.issues i = some x →
      ∃ y, (world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    s.permitsFleet f event t variant := by
  refine ⟨same, ?_, ?_⟩
  · intro i a effect captured
    rw [noQueue i a] at captured
    cases captured
  · intro i a _
    refine ⟨?_, fun _ => noControl i⟩
    intro effect found
    rw [noRows i a] at found
    cases found

/-- A first intent on an empty drain adds a fresh start row under the
current Dispatch mode. No address already represents a receipt. -/
theorem permitsBlankIntent {f t : TimedFleet.State} {k : EscalationKey} {id : SessionId}
    {v : OpaqueModeDrain.Variant}
    (modes : ∀ i x, (world f).dispatch.issues i = some x →
      ∃ y, (world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    ({} : State).permitsFleet f (.start k id) t v := by
  refine ⟨modes, ?_, ?_⟩
  · rintro i ⟨kind, addr⟩ effect captured
    cases kind <;> try cases captured
    change (if authors f t (.start k id) i (.start, addr) then
        ((world f).dispatch.issues i).map (fun x => ⟨addr, .start, issueMode x, x.modeEpoch⟩)
      else none) = some effect at captured
    by_cases wrote : authors f t (.start k id) i (.start, addr) = true
    · rw [ite_eq_left wrote] at captured
      cases found : (world f).dispatch.issues i with
      | none => rw [found] at captured; cases captured
      | some x =>
        rw [found] at captured
        have same := Option.some.inj captured
        subst effect
        refine ⟨rfl, rfl, x, by first | exact found | rfl, ?_⟩
        have active : (({} : State).ledger f i).activeAt x
            ⟨addr, .start, issueMode x, x.modeEpoch⟩ := by simp [Ledger.activeAt, State.ledger, found]
        split
        · exact Or.inl active
        · exact active
    · rw [ite_eq_right wrote] at captured
      cases captured
  · rintro i ⟨kind, addr⟩ committed
    cases kind <;> cases committed

inductive NoAuthoring : TimedFleet.Event → Prop where
  | tick : NoAuthoring .tick
  | send (id : SessionId) : NoAuthoring (.send id)
  | connected (id : SessionId) : NoAuthoring (.connected id)
  | terminalAnswer (id : Nat) : NoAuthoring (.base (.terminal (.answer id)))
  | timeout (id : SessionId) : NoAuthoring (.timeout id)
  | retire (id : SessionId) : NoAuthoring (.retire id)
  | exitedWithoutAct (id : SessionId) : NoAuthoring (.exitedWithoutAct id)
  | processExit (id : SessionId) (cause : TimedFleet.ExitCause) : NoAuthoring (.processExit id cause)
  | processLost (id : SessionId) : NoAuthoring (.processLost id)
  | waitFact (issue : IssueId) (kind : Nat) : NoAuthoring (.waitFact issue kind)

theorem blankCaptureQueue {f t : TimedFleet.State} {e : TimedFleet.Event} (quiet : NoAuthoring e)
    (i : IssueId) (addr : Addr) : captureQueue {} f t e i addr = none := by
  obtain ⟨kind, id⟩ := addr
  cases quiet <;> cases kind <;> simp [captureQueue, authors]
  all_goals split <;> simp_all

theorem permitsBlank {f t : TimedFleet.State} {e : TimedFleet.Event} {v : OpaqueModeDrain.Variant}
    (quiet : NoAuthoring e)
    (modes : ∀ i x, (world f).dispatch.issues i = some x →
      ∃ y, (world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    ({} : State).permitsFleet f e t v :=
  State.permitsUntracked (fun _ => rfl) (fun _ _ => rfl) (blankCaptureQueue quiet) modes

theorem captureBlank {f t : TimedFleet.State} {e : TimedFleet.Event} (quiet : NoAuthoring e) :
    ({} : State).afterFleet f e t = {} := by
  have noWorker : ({} : State).captureWorkerCommit f t e = none := by
    cases e <;> try rfl
    case base action =>
      cases action <;> try rfl
      case work action =>
        cases action <;> try rfl
        case answer id =>
          cases sent : f.fleet.workRequests id with
          | none => simp [State.captureWorkerCommit, sent]
          | some duty => cases duty <;> simp [State.captureWorkerCommit, sent]
  unfold State.afterFleet
  rw [noWorker]
  apply congrArg (fun rows => ({ rows := rows } : State))
  funext i
  have effects : (fun addr => (captureQueue {} f t e i addr).orElse fun _ => none) = fun _ => none := by
    funext addr
    rw [blankCaptureQueue quiet]
    rfl
  have receipts : (fun addr => if captureCommit f t e i addr then
      ((({} : State).rows i).effects addr).map Effect.epoch else none) = fun _ => none := by
    funext addr
    change (if captureCommit f t e i addr then (none : Option Effect).map Effect.epoch else none) = none
    simp
  have time : (fun a => captureIssuedAt {} f t e i a) = fun _ => none := by
    funext a
    simp [captureIssuedAt, blankCaptureQueue quiet]
  change ({ effects := _, receipts := _, issuedAt := fun a => captureIssuedAt {} f t e i a } : Rows) = {}
  rw [effects, receipts, time]

/-- Release and daemon reboot events queue no drain effect and commit no
worker decision. -/
inductive Unqueued : TimedFleet.Event → Prop where
  | beginRelease (episode : Nat) : Unqueued (.beginRelease episode)
  | finishRelease (episode : Nat) : Unqueued (.finishRelease episode)
  | reboot : Unqueued (.base (.engine (.engine .reboot)))

theorem blankCaptureQueueUnqueued {f t : TimedFleet.State} {e : TimedFleet.Event} (quiet : Unqueued e)
    (i : IssueId) (addr : Addr) : captureQueue {} f t e i addr = none := by
  obtain ⟨kind, id⟩ := addr
  cases quiet <;> cases kind <;> simp [captureQueue, authors]

theorem permitsBlankUnqueued {f t : TimedFleet.State} {e : TimedFleet.Event} {v : OpaqueModeDrain.Variant}
    (quiet : Unqueued e)
    (modes : ∀ i x, (world f).dispatch.issues i = some x →
      ∃ y, (world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    ({} : State).permitsFleet f e t v :=
  State.permitsUntracked (fun _ => rfl) (fun _ _ => rfl) (blankCaptureQueueUnqueued quiet) modes

theorem captureBlankUnqueued {f t : TimedFleet.State} {e : TimedFleet.Event} (quiet : Unqueued e) :
    ({} : State).afterFleet f e t = {} := by
  have noWorker : ({} : State).captureWorkerCommit f t e = none := by
    cases quiet <;> rfl
  unfold State.afterFleet
  rw [noWorker]
  apply congrArg (fun rows => ({ rows := rows } : State))
  funext i
  have effects : (fun addr => (captureQueue {} f t e i addr).orElse fun _ => none) = fun _ => none := by
    funext addr
    rw [blankCaptureQueueUnqueued quiet]
    rfl
  have receipts : (fun addr => if captureCommit f t e i addr then
      ((({} : State).rows i).effects addr).map Effect.epoch else none) = fun _ => none := by
    funext addr
    change (if captureCommit f t e i addr then (none : Option Effect).map Effect.epoch else none) = none
    simp
  have time : (fun a => captureIssuedAt {} f t e i a) = fun _ => none := by
    funext a
    simp [captureIssuedAt, blankCaptureQueueUnqueued quiet]
  change ({ effects := _, receipts := _, issuedAt := fun a => captureIssuedAt {} f t e i a } : Rows) = {}
  rw [effects, receipts, time]

#print axioms captureBlankUnqueued

/-- The reservation remains in the working set even before Dispatch changes
the issue's status from todo to working. A fence changes neither identity. -/
def HeldPendingGrant (f : TimedFleet.State) (i id : Nat) : Prop :=
  ∃ res ∈ f.fleet.occupied, res.id = id ∧ res.key.issue = i ∧ res.route = .needsGrant ∧
    f.fleet.grants id = some res ∧ f.fleet.grantReplies id = none ∧
    ∃ x, (world f).dispatch.issues i = some x ∧ x.key i = res.key ∧
      (x.row.status = .todo ∨ x.active)

def State.oldGrantAddr (s : State) (f : TimedFleet.State) (i id : Nat) : Addr :=
  (.admissionGrant ((s.ledger f i).epoch - 1), id)

def State.canHandoverGrant (s : State) (f : TimedFleet.State) (i generation id : Nat) : Prop :=
  HeldPendingGrant f i id ∧
    (s.rows i).effects (s.oldGrantAddr f i id) ≠ none ∧
    (s.rows i).receipts (s.oldGrantAddr f i id) = none ∧
    (s.rows i).dispositions (s.oldGrantAddr f i id) = none ∧
    (s.rows i).effects (.admissionGrant generation, id) = none

def State.freezeWorkers (s : State) (f : TimedFleet.State) (issue fence : Nat) : State :=
  let workers := s.committedWorkers.filter fun w =>
    let d := w.decision
    decide (d.key.issue = issue ∧ d.modeEpoch + 1 = fence) &&
      ((world f).dispatch.issues issue).any (fun row => decide (row.key issue = d.key)) &&
      (f.starts d.work.worker).isNone &&
      ((world f).daemon.attempts d.work.worker).isNone &&
      (s.workerCancellations d.work.worker).isNone
  { s with workerCuts := if workers.isEmpty then s.workerCuts else put s.workerCuts (issue, fence) (some workers) }

theorem State.freezeWorkersWhenEmpty (s : State) (f : TimedFleet.State) (issue fence : Nat)
    (empty : s.committedWorkers = []) : s.freezeWorkers f issue fence = s := by
  simp [State.freezeWorkers, empty]
  exact congrArg (fun committedWorkers => { s with committedWorkers }) empty.symm

def State.workerCovered (s : State) (f : TimedFleet.State) (issue : Nat) : Prop :=
  let fence := (s.ledger f issue).epoch
  ∀ w ∈ (s.workerCuts (issue, fence)).getD [],
    ∃ successor, s.workerCancellations w.decision.work.worker = some ⟨w, fence, successor⟩

/-- Every ordinary effect has a prior disposition. A held, unanswered grant
instead transfers its own generation inside the same phase compare-and-set. -/
def State.coveredAtSwitch (s : State) (f : TimedFleet.State) (i generation : Nat) : Prop :=
  (∀ id, HeldPendingGrant f i id → s.canHandoverGrant f i generation id) ∧
  (∀ a e, (s.rows i).effects a = some e →
    (∃ d, (s.rows i).dispositions a = some d) ∨
    ∃ id, a = s.oldGrantAddr f i id ∧ s.canHandoverGrant f i generation id) ∧
  s.workerCovered f i

theorem State.coveredAtSwitchOfNoneHeld (s : State) (f : TimedFleet.State) (i generation : Nat)
    (covered : (s.ledger f i).covered) (noneHeld : ∀ id, ¬ HeldPendingGrant f i id)
    (workers : s.workerCovered f i := by intro _ impossible; cases impossible) :
    s.coveredAtSwitch f i generation :=
  ⟨fun id held => (noneHeld id held).elim, fun a e saved => Or.inl (covered a e saved), workers⟩

noncomputable def State.handoverGrants (s : State) (f : TimedFleet.State) (i : IssueId)
    (target : Mode) (generation : Nat) : State := by
  classical
  let row := s.rows i
  exact s.setRows i { row with
    effects := fun a =>
      if a.1 = .admissionGrant generation ∧ s.canHandoverGrant f i generation a.2 then
        some ⟨a.2, .admissionGrant generation, target, generation⟩
      else row.effects a
    dispositions := fun a =>
      if a = s.oldGrantAddr f i a.2 ∧ s.canHandoverGrant f i generation a.2 then
        some (.grantHandedOver generation)
      else row.dispositions a }

theorem State.handoverGrantsKeepsControl (s : State) (f : TimedFleet.State) (i : IssueId)
    (target : Mode) (generation : Nat) :
    (s.handoverGrants f i target generation).control = s.control := rfl

theorem State.handoverGrantsNoneHeld (s : State) (f : TimedFleet.State) (i : IssueId)
    (target : Mode) (generation : Nat) (noneHeld : ∀ id, ¬ HeldPendingGrant f i id) :
    s.handoverGrants f i target generation = s := by
  have impossible : ∀ id, ¬ s.canHandoverGrant f i generation id := fun id eligible => noneHeld id eligible.1
  unfold State.handoverGrants
  simp [impossible]
  cases s
  simp only [State.setRows]
  congr
  funext j
  split
  · subst j
    rfl
  · rfl

theorem State.handoverGrantExactly {s : State} {f : TimedFleet.State} {i generation id : Nat}
    (target : Mode) (eligible : s.canHandoverGrant f i generation id) :
    let next := s.handoverGrants f i target generation
    (next.rows i).effects (.admissionGrant generation, id) =
      some ⟨id, .admissionGrant generation, target, generation⟩ ∧
    (next.rows i).dispositions (s.oldGrantAddr f i id) = some (.grantHandedOver generation) ∧
    (next.rows i).effects (s.oldGrantAddr f i id) = (s.rows i).effects (s.oldGrantAddr f i id) := by
  have distinct : (s.ledger f i).epoch - 1 ≠ generation := by
    intro same
    have addr : s.oldGrantAddr f i id = (.admissionGrant generation, id) := by
      simp only [State.oldGrantAddr, same]
    exact eligible.2.1 (addr.symm ▸ eligible.2.2.2.2)
  simp [State.handoverGrants, State.setRows, State.oldGrantAddr, eligible, distinct]

theorem State.handoverGrantKeepsReceipts (s : State) (f : TimedFleet.State) (i j : IssueId)
    (target : Mode) (generation : Nat) :
    ((s.handoverGrants f i target generation).rows j).receipts = (s.rows j).receipts := by
  by_cases same : j = i
  · subst j
    simp [State.handoverGrants, State.setRows]
  · simp [State.handoverGrants, State.setRows, same]

/-- The older attached mode event is still used by row 26 controls. It must
check the same native drain before switching the tracked issue. -/
def State.permitsAttached (s : State) (f : TimedFleet.State) (i : IssueId)
    (variant : OpaqueModeDrain.Variant) : OpaqueModeDrain.Event → Prop
  | .fence _ => ∃ m, (s.ledger f i).phase = .active m
  | .finishSwitch epoch _ => s.coveredAtSwitch f i epoch ∨
      (variant = .uncheckedRecoveryDrain ∧ (s.ledger f i).process = .recovered)
  | .abortSwitch epoch => s.coveredAtSwitch f i (epoch + 1)
  | .commit effect => effect.kind = .mergeAuthorization ∨
      (s.ledger f i).phase = .active effect.mode ∧ (s.ledger f i).epoch = effect.epoch ∨
      variant = .uncheckedEpoch
  | _ => True

def mirrorsControl : OpaqueModeDrain.Event → Bool
  | .fence _ | .finishSwitch .. | .abortSwitch _ | .crash | .boot => true
  | _ => false

def State.followAttached (s : State) (i : IssueId) (next : OpaqueModeDrain.State)
    (event : OpaqueModeDrain.Event) : State :=
  if mirrorsControl event then s.setControl i ⟨next.phase, next.epoch, next.process⟩ else s

noncomputable def State.switchAttachedGrants (s : State) (f : TimedFleet.State) (i : IssueId)
    (next : OpaqueModeDrain.State) : OpaqueModeDrain.Event → State
  | .fence _ => s.freezeWorkers f i next.epoch
  | .finishSwitch _ target => s.handoverGrants f i target next.epoch
  | .abortSwitch _ =>
    match next.phase with
    | .active old => s.handoverGrants f i old next.epoch
    | .draining .. => s
  | _ => s

theorem State.switchAttachedGrantsKeepsControl (s : State) (f : TimedFleet.State) (i : IssueId)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    (s.switchAttachedGrants f i next event).control = s.control := by
  cases event <;> try rfl
  case abortSwitch =>
    unfold State.switchAttachedGrants
    cases next.phase <;> rfl

/-- Reflection changes only Dispatch's issue-mode fields. During drain the
old mode remains recorded but the new epoch and native phase fence its effects. -/
def reflect (f : TimedFleet.State) (i : IssueId) (x : Issue) (m : Mode) (epoch : Nat) : TimedFleet.State :=
  let w := world f
  let dispatch := { w.dispatch with
    issues := put w.dispatch.issues i (some { x with stepless := decide (m = .a2), modeEpoch := epoch }) }
  { f with fleet := { f.fleet with engine := { f.fleet.engine with world := { w with dispatch } } } }

def retireStart (f : TimedFleet.State) (id : SessionId) (ticket : TimedFleet.StartClock) : TimedFleet.State :=
  let w := world f
  let daemon := { w.daemon with
    attempts := put w.daemon.attempts id (some ⟨ticket.key, ticket.role, .ended⟩) }
  { f with
    results := put f.results id (some (.obsolete f.now))
    fleet := { f.fleet with engine := { f.fleet.engine with world := { w with daemon } } } }

def writeObligation (f : TimedFleet.State) (id : Nat) (owed : OwedRecord) : TimedFleet.State :=
  let w := world f
  { f with fleet := { f.fleet with engine := { f.fleet.engine with world := { w with dispatch := {
    w.dispatch with obligations := put w.dispatch.obligations id (some owed) } } } } }

/-- The owed time a transferred obligation keeps, and the deadline it keeps
only when it transfers a declared wait. -/
inductive TransferTime where
  | owed (since : Nat) (due : Option Nat) | deadlineOnly (due : Nat) | untimed | unavailable
  deriving DecidableEq, Repr

def TransferTime.clock : TransferTime → Option Nat
  | .owed _ due => due
  | .deadlineOnly due => some due
  | _ => none

def TransferTime.since (time : TransferTime) (now : Nat) : Nat :=
  match time with
  | .owed since _ => since
  | _ => now

def TransferTime.permits (time : TransferTime) (due : Option Nat) : Prop :=
  match time with
  | .owed _ clock => due = clock
  | .deadlineOnly clock => due = some clock
  | .untimed => due = none
  | .unavailable => False

/-- Look up the exact incumbent's owed time. A charged effect without its
source record cannot be transferred. -/
def State.transferTime (s : State) (f : TimedFleet.State) (key : EscalationKey)
    (effect : Effect) : TransferTime :=
  let rows := s.rows key.issue
  let w := world f
  match effect.kind with
  | .workDecision =>
    match w.agents.decisions effect.id, w.dispatch.obligations effect.id with
    | some d, some owed =>
      if d.key = key ∧ owed.key = key ∧ d.modeEpoch = effect.epoch then
        .owed owed.since owed.deadline else .unavailable
    | _, _ => .unavailable
  | .start | .executionGrant =>
    match f.starts effect.id, rows.issuedAt (address effect), w.daemon.attempts effect.id with
    | some ticket, some since, some attempt =>
      if ticket.key = key ∧ attempt.key = key ∧ attempt.role = ticket.role ∧
           ticket.dueAt = since + f.startLimit ∧
           rows.effects (.start, effect.id) = some { effect with kind := .start } then
        .owed since none else .unavailable
    | _, _, _ => .unavailable
  | .wait deadline =>
    match rows.issuedAt (address effect) with
    | some since => .owed since (some deadline)
    | none => .deadlineOnly deadline
  | _ => .untimed

inductive Event where
  | fleet (event : TimedFleet.Event)
  | fence (issue : IssueId) (target : Mode)
  | authorizeStartCancellation (issue : IssueId) (id : SessionId)
  | cancelStart (issue : IssueId) (id : SessionId)
  | cancel (issue : IssueId) (addr : Addr)
  | complete (issue : IssueId) (addr : Addr)
  | transfer (issue : IssueId) (addr : Addr) (obligation : Nat)
  | cancelWorkerReservation (issue : IssueId) (attempt : SessionId) (source : CommittedWorker) (successor : Option Nat)
  | finishSwitch (issue : IssueId) (epoch : Nat) (target : Mode)
  | abortSwitch (issue : IssueId) (epoch : Nat)
  | crash (issue : IssueId) | boot (issue : IssueId)
  deriving DecidableEq, Repr

def Event.cutoverIssue : Event → Option IssueId
  | .fleet _ => none
  | .fence i _ | .authorizeStartCancellation i _ | .cancelStart i _ | .cancel i _
  | .complete i _ | .transfer i _ _ | .finishSwitch i _ _ | .abortSwitch i _
  | .cancelWorkerReservation i _ _ _ => some i
  | .crash i | .boot i => some i

def Event.writesControl : Event → Bool
  | .fence .. | .finishSwitch .. | .abortSwitch .. | .crash _ | .boot _ => true
  | _ => false

def Event.fleetEvent : Event → Option TimedFleet.Event
  | .fleet e => some e
  | _ => none

/-- An open row is the exact historical effect and has no final drain disposition. -/
def Open (s : State) (i : IssueId) (a : Addr) (e : Effect) : Prop :=
  (s.rows i).effects a = some e ∧ address e = a ∧
    (s.rows i).dispositions a = none ∧ e.kind ≠ .mergeAuthorization

def Uncommitted (s : State) (i : IssueId) (a : Addr) (e : Effect) : Prop :=
  Open s i a e ∧ (s.rows i).receipts a = none

/-- A pending start owns both its send intent and its first-turn grant.
Neither address can be cancelled or transferred by a generic handler. -/
abbrev NoLiveStart (f : TimedFleet.State) (i : IssueId) (a : Addr) : Prop :=
  (a.1 = .start ∨ a.1 = .executionGrant) → ∀ ticket, f.pending a.2 ticket → ticket.key.issue ≠ i

/-- A send receipt identifies the stamped start but does not settle it.
The same attempt needs a durable result; a running result must also have
consumed that epoch's execution grant. -/
def State.mayCompleteStart (s : State) (f : TimedFleet.State) (i : IssueId)
    (effect : Effect) (stamp : Nat) : Prop :=
  effect.kind = .start →
    stamp = effect.epoch ∧
    ∃ ticket result phase,
      f.starts effect.id = some ticket ∧ ticket.key.issue = i ∧
      f.results effect.id = some result ∧
      (world f).daemon.attempts effect.id = some ⟨ticket.key, ticket.role, phase⟩ ∧
      phase ≠ .pending ∧
      match result with
      | .running _ => (s.rows i).receipts (.executionGrant, effect.id) = some effect.epoch
      | _ => phase = .ended

def State.workerCancellationEnabled (s : State) (f : TimedFleet.State) (issue attempt : Nat)
    (source : CommittedWorker) (successor : Option Nat) : Prop :=
  let fence := (s.ledger f issue).epoch
  let w := world f
  let d := source.decision
  InDrain s f issue ∧ source ∈ (s.workerCuts (issue, fence)).getD [] ∧
  d.key.issue = issue ∧ d.work.worker = attempt ∧ d.modeEpoch + 1 = fence ∧
  f.starts attempt = none ∧ w.daemon.attempts attempt = none ∧ s.workerCancellations attempt = none ∧
  w.agents.decisions source.obligation = some d ∧ w.dispatch.decided source.obligation = some d.work ∧
  w.dispatch.work issue d.request = some d.work ∧
  (s.rows issue).receipts (.workDecision, source.obligation) = some d.modeEpoch ∧
  source.clock.key = d.key ∧
  w.dispatch.obligations source.obligation = some source.clock ∧
  match successor with
  | some id =>
    f.current d.key ∧ id ≠ source.obligation ∧ w.dispatch.obligations id = none ∧
      w.dispatch.decided id = none
  | none =>
    ∃ row, w.dispatch.issues issue = some row ∧
      (row.key issue ≠ d.key ∨ row.closed = some d.key ∨
        ∃ receipt, row.stopped = some receipt ∧ receipt.stopped = d.key)

def writeWorkerRedecision (f : TimedFleet.State) (source : CommittedWorker)
    (successor : Option Nat) : TimedFleet.State :=
  match successor with
  | none => f
  | some id => writeObligation f id source.clock

/-- These are the owned mode changes and the lift of a real timed fleet edge.
An external train outcome takes neither path and leaves this ledger alone. -/
inductive Step : State → TimedFleet.State → Part → Event → State → TimedFleet.State → Prop where
  | fleet (s : State) {f t p e} (move : TimedFleet.Step f p e t)
      (capture : FleetCapture s f e t) :
      Step s f p (.fleet e) (s.afterFleet f e t) t
  | fence (s : State) (f : TimedFleet.State) (i : IssueId) (x : Issue) (old target : Mode)
      (found : (world f).dispatch.issues i = some x) (live : (s.ledger f i).process ≠ .crashed)
      (active : (s.ledger f i).phase = .active old) (mode : issueMode x = old)
      (epoch : (s.ledger f i).epoch = x.modeEpoch) (different : target ≠ old) :
      Step s f .dispatch (.fence i target)
        ((s.freezeWorkers f i (x.modeEpoch + 1)).setControl i
          { phase := .draining old target, epoch := x.modeEpoch + 1 })
        (reflect f i x old (x.modeEpoch + 1))
  | authorizeStartCancellation (s : State) (f : TimedFleet.State) (i : IssueId) (id : SessionId)
      (effect : Effect) (ticket : TimedFleet.StartClock)
      (draining : InDrain s f i) (openRow : Uncommitted s i (.start, id) effect)
      (pending : f.pending id ticket) (sameIssue : ticket.key.issue = i) (unsent : f.sent id = none)
      (fresh : (s.rows i).startCancellation id = none) :
      Step s f .dispatch (.authorizeStartCancellation i id)
        (s.setRows i { s.rows i with
          startCancellation := put (s.rows i).startCancellation id (some (s.ledger f i).epoch) }) f
  | cancelStart (s : State) (f : TimedFleet.State) (i : IssueId) (id : SessionId)
      (effect : Effect) (ticket : TimedFleet.StartClock)
      (draining : InDrain s f i) (openRow : Uncommitted s i (.start, id) effect)
      (authorized : (s.rows i).startCancellation id = some (s.ledger f i).epoch)
      (pending : f.pending id ticket) (sameIssue : ticket.key.issue = i) (unsent : f.sent id = none) :
      Step s f .daemon (.cancelStart i id)
        (s.setRows i ((s.rows i).dispose (.start, id) .cancelled)) (retireStart f id ticket)
  | cancel (s : State) (f : TimedFleet.State) (i : IssueId) (a : Addr) (effect : Effect)
      (draining : InDrain s f i) (openRow : Uncommitted s i a effect)
      (noLiveStart : NoLiveStart f i a)
      (noHeldGrant : ∀ generation, a.1 = .admissionGrant generation → ¬ HeldPendingGrant f i a.2) :
      Step s f .dispatch (.cancel i a) (s.setRows i ((s.rows i).dispose a .cancelled)) f
  | complete (s : State) (f : TimedFleet.State) (i : IssueId) (a : Addr) (effect : Effect) (stamp : Nat)
      (draining : InDrain s f i) (openRow : Open s i a effect)
      (receipt : (s.rows i).receipts a = some stamp) (beforeFence : stamp < (s.ledger f i).epoch)
      (settled : s.mayCompleteStart f i effect stamp := by intro notStart; cases notStart) :
      Step s f .dispatch (.complete i a) (s.setRows i ((s.rows i).dispose a .completed)) f
  | transfer (s : State) (f : TimedFleet.State) (i : IssueId) (a : Addr) (effect : Effect)
      (id : Nat) (x : Issue) (due : Option Nat)
      (draining : InDrain s f i) (openRow : Uncommitted s i a effect)
      (found : (world f).dispatch.issues i = some x)
      (distinct : id ≠ effect.id) (fresh : (world f).dispatch.obligations id = none)
      (undecided : (world f).dispatch.decided id = none)
      (deadline : ∀ d, effect.kind.deadline = some d → due = some d)
      (noLiveStart : NoLiveStart f i a)
      (noHeldGrant : ∀ generation, a.1 = .admissionGrant generation → ¬ HeldPendingGrant f i a.2)
      (clock : (s.transferTime f (x.key i) effect).permits due := by first | trivial | rfl) :
      Step s f .dispatch (.transfer i a id)
        (s.setRows i { (s.rows i).dispose a (.transferred (s.transferTime f (x.key i) effect).clock) with
          transfers := put (s.rows i).transfers a (some id) })
        (writeObligation f id ⟨x.key i, (s.transferTime f (x.key i) effect).since f.now, due⟩)
  | cancelWorkerReservation (s : State) (f : TimedFleet.State) (i attempt : Nat)
      (source : CommittedWorker) (successor : Option Nat)
      (allowed : s.workerCancellationEnabled f i attempt source successor) :
      Step s f .dispatch (.cancelWorkerReservation i attempt source successor)
        ({ s with workerCancellations := put s.workerCancellations attempt (some ⟨source, (s.ledger f i).epoch, successor⟩) })
        (writeWorkerRedecision f source successor)
  | finishSwitch (s : State) (f : TimedFleet.State) (i : IssueId) (x : Issue) (old target : Mode) (epoch : Nat)
      (found : (world f).dispatch.issues i = some x) (live : (s.ledger f i).process ≠ .crashed)
      (draining : (s.ledger f i).phase = .draining old target)
      (current : (s.ledger f i).epoch = epoch) (sameEpoch : x.modeEpoch = epoch)
      (covered : s.coveredAtSwitch f i epoch) :
      Step s f .dispatch (.finishSwitch i epoch target)
        ((s.handoverGrants f i target epoch).setControl i { phase := .active target, epoch := epoch })
        (reflect f i x target epoch)
  | abortSwitch (s : State) (f : TimedFleet.State) (i : IssueId) (x : Issue) (old target : Mode) (epoch : Nat)
      (found : (world f).dispatch.issues i = some x) (live : (s.ledger f i).process ≠ .crashed)
      (draining : (s.ledger f i).phase = .draining old target)
      (current : (s.ledger f i).epoch = epoch) (sameEpoch : x.modeEpoch = epoch)
      (covered : s.coveredAtSwitch f i (epoch + 1)) :
      Step s f .dispatch (.abortSwitch i epoch)
        ((s.handoverGrants f i old (epoch + 1)).setControl i { phase := .active old, epoch := epoch + 1 })
        (reflect f i x old (epoch + 1))
  | crash (s : State) (f : TimedFleet.State) (i : IssueId)
      (live : (s.ledger f i).process ≠ .crashed) :
      Step s f .dispatch (.crash i)
        (s.setControl i { (s.ledger f i).toControl with process := .crashed }) f
  | boot (s : State) (f : TimedFleet.State) (i : IssueId)
      (down : (s.ledger f i).process = .crashed) :
      Step s f .dispatch (.boot i)
        (s.setControl i { (s.ledger f i).toControl with process := .recovered }) f

theorem FleetCapture.queueWritten {s f e t i a effect} (capture : FleetCapture s f e t)
    (edge : captureQueue s f t e i a = some effect) :
    (s.rows i).effects a = none ∧ ((s.afterFleet f e t).rows i).effects a = some effect :=
  ⟨(capture.queue i a effect edge).2.1, by simp [State.afterFleet, edge]⟩

theorem FleetCapture.commitWritten {s f e t i a} (capture : FleetCapture s f e t)
    (edge : captureCommit f t e i a = true) :
    ∃ effect x, (s.rows i).effects a = some effect ∧ address effect = a ∧
      (world f).dispatch.issues i = some x ∧ (s.ledger f i).activeAt x effect ∧
      ((s.afterFleet f e t).rows i).receipts a = some effect.epoch := by
  obtain ⟨eff, x, old, addr, found, active, _⟩ := capture.commit i a edge
  exact ⟨eff, x, old, addr, found, active, by simp [State.afterFleet, edge, old]⟩

theorem FleetCapture.noCommitDuringDrain {s f e t i a}
    (capture : FleetCapture s f e t) (draining : InDrain s f i) :
    captureCommit f t e i a = false := by
  cases h : captureCommit f t e i a
  · rfl
  · obtain ⟨eff, x, _, _, _, active, _⟩ := capture.commit i a h
    obtain ⟨_, old, target, phase⟩ := draining
    have impossible := phase.symm.trans active.2.1
    cases impossible

theorem afterFleetCommittedWorkersUnchanged {s : State} {f t : TimedFleet.State} {e}
    (quiet : ∀ i a, captureCommit f t e i a = false) :
    (s.afterFleet f e t).committedWorkers = s.committedWorkers := by
  cases e <;> try rfl
  case base action =>
    cases action <;> try rfl
    case work action =>
      cases action <;> try rfl
      case answer id =>
        cases sent : f.fleet.workRequests id with
        | none => simp [State.afterFleet, State.captureWorkerCommit, sent]
        | some duty =>
          cases duty with
          | deliver => simp [State.afterFleet, State.captureWorkerCommit, sent]
          | commit obligation d =>
            simp [State.afterFleet, State.captureWorkerCommit, sent, quiet d.key.issue (.workDecision, obligation)]

theorem afterFleet_other {s : State} {f t : TimedFleet.State} {e i}
    (quiet : ∀ a, captureQueue s f t e i a = none ∧ captureCommit f t e i a = false) :
    (s.afterFleet f e t).rows i = s.rows i := by
  have q : (fun a => (captureQueue s f t e i a).orElse fun _ => (s.rows i).effects a) =
      (s.rows i).effects := by
    funext a
    simp [(quiet a).1]
  have c : (fun a => if captureCommit f t e i a then ((s.rows i).effects a).map Effect.epoch
      else (s.rows i).receipts a) = (s.rows i).receipts := by
    funext a
    simp [(quiet a).2]
  have time : (fun a => ((s.rows i).issuedAt a).orElse fun _ => captureIssuedAt s f t e i a) =
      (s.rows i).issuedAt := by
    funext a
    simp [captureIssuedAt, (quiet a).1]
  simp only [State.afterFleet, q, c, time] <;> cases s.rows i <;> rfl

theorem afterFleetUnchanged {s : State} {f t : TimedFleet.State} {e}
    (quiet : ∀ i a, captureQueue s f t e i a = none ∧ captureCommit f t e i a = false) :
    s.afterFleet f e t = s := by
  have rows : (s.afterFleet f e t).rows = s.rows := funext fun issue => afterFleet_other (quiet issue)
  have workers := afterFleetCommittedWorkersUnchanged (s := s) (fun i a => (quiet i a).2)
  change { s with rows := (s.afterFleet f e t).rows
                  committedWorkers := (s.afterFleet f e t).committedWorkers } = s
  rw [rows, workers]

theorem Step.fleetCapture {s f t p e next} (step : Step s f p (.fleet e) next t) :
    TimedFleet.Step f p e t ∧ FleetCapture s f e t ∧ next = s.afterFleet f e t := by
  cases step
  exact ⟨by assumption, by assumption, rfl⟩

theorem Step.otherCutoverIssue {s f p e next t i j}
    (step : Step s f p e next t) (cutover : e.cutoverIssue = some i) (different : j ≠ i) :
    next.control j = s.control j ∧ next.rows j = s.rows j ∧
      (world t).dispatch.issues j = (world f).dispatch.issues j := by
  cases step <;> simp [Event.cutoverIssue] at cutover
  all_goals subst i
  all_goals simp [State.setControl, State.setRows, State.handoverGrants, reflect, writeObligation, retireStart,
    world, put, different]
  case fence => exact ⟨rfl, rfl⟩
  case cancelWorkerReservation => cases ‹Option Nat› <;> rfl

theorem Step.finishCovered {s f t next p i epoch target}
    (step : Step s f p (.finishSwitch i epoch target) next t) :
    p = .dispatch ∧ s.coveredAtSwitch f i epoch ∧ next.rows = (s.handoverGrants f i target epoch).rows ∧
      (next.ledger t i).phase = .active target ∧ (next.ledger t i).epoch = epoch := by
  cases step
  exact ⟨rfl, by assumption, rfl, by simp [State.ledger, State.setControl, put],
    by simp [State.ledger, State.setControl, put]⟩

theorem Step.completedExactly {s f p i a next t}
    (step : Step s f p (.complete i a) next t) :
    p = .dispatch ∧ t = f ∧
      (∃ effect stamp, Open s i a effect ∧ (s.rows i).receipts a = some stamp ∧
        stamp < (s.ledger f i).epoch) ∧ (next.rows i).dispositions a = some .completed := by
  cases step
  exact ⟨rfl, rfl, ⟨_, _, by assumption, by assumption, by assumption⟩,
    by simp [State.setRows, Rows.dispose, put]⟩

theorem Step.cancelWithoutPending {s f p i a next t}
    (step : Step s f p (.cancel i a) next t) :
    p = .dispatch ∧ t = f ∧ (∃ e, Uncommitted s i a e) ∧
      (a.1 = .start → ∀ ticket, f.pending a.2 ticket → ticket.key.issue ≠ i) ∧
      (next.rows i).dispositions a = some .cancelled := by
  cases step
  refine ⟨rfl, rfl, ⟨_, by assumption⟩, ?_, by simp [State.setRows, Rows.dispose, put]⟩
  exact fun kind => (show NoLiveStart f i a from by assumption) (Or.inl kind)

/-- The daemon ends the authorized pending attempt; Dispatch's issue,
obligation and other attempt rows are untouched. -/
theorem Step.cancelledStartExactly {s f p i id next t}
    (step : Step s f p (.cancelStart i id) next t) :
    p = .daemon ∧ InDrain s f i ∧ (s.rows i).startCancellation id = some (s.ledger f i).epoch ∧
      (∃ e, Uncommitted s i (.start, id) e) ∧
      (∃ ticket, f.pending id ticket ∧ ticket.key.issue = i ∧ t = retireStart f id ticket ∧
        (world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩) ∧
      t.results id = some (.obsolete f.now) ∧ (next.rows i).dispositions (.start, id) = some .cancelled := by
  cases step
  exact ⟨rfl, by assumption, by assumption, ⟨_, by assumption⟩,
    ⟨_, by assumption, by assumption, rfl, by simp [retireStart, world, put]⟩,
    by simp [retireStart, put], by simp [State.setRows, Rows.dispose, put]⟩

theorem Step.cancelledStartUnsent {s f p i id next t}
    (step : Step s f p (.cancelStart i id) next t) : f.sent id = none := by
  cases step
  assumption

theorem Step.authorizedStartCancellationStamp {s f p i id next t}
    (step : Step s f p (.authorizeStartCancellation i id) next t) :
    p = .dispatch ∧ t = f ∧ f.sent id = none ∧
      (next.rows i).startCancellation id = some (s.ledger f i).epoch := by
  cases step
  exact ⟨rfl, rfl, by assumption, by simp [State.setRows, put]⟩

theorem retireStart_other {f : TimedFleet.State} {i j : SessionId} (different : j ≠ i)
    (ticket : TimedFleet.StartClock) :
    (world (retireStart f i ticket)).daemon.attempts j = (world f).daemon.attempts j ∧
      (retireStart f i ticket).results j = f.results j ∧
      (world (retireStart f i ticket)).dispatch = (world f).dispatch := by
  simp [retireStart, world, put, different]

theorem Step.transferredExactly {s f p i a id next t}
    (step : Step s f p (.transfer i a id) next t) :
    p = .dispatch ∧ (world f).dispatch.obligations id = none ∧
      (next.rows i).transfers a = some id ∧ (world t).daemon = (world f).daemon ∧
      ∃ effect owed, Uncommitted s i a effect ∧ id ≠ effect.id ∧
        (next.rows i).dispositions a = some (.transferred (s.transferTime f owed.key effect).clock) ∧
        (world t).dispatch.obligations id = some owed ∧ owed.key.issue = i ∧
        ∀ d, effect.kind.deadline = some d → owed.deadline = some d := by
  cases step
  expose_names
  exact ⟨rfl, by assumption, by simp [State.setRows, put], rfl, effect,
    ⟨x.key i, (s.transferTime f (x.key i) effect).since f.now, due⟩,
    by assumption, by assumption, by simp [State.setRows, Rows.dispose, put],
    by simp [writeObligation, world, put], rfl, by assumption⟩

theorem Step.transferRejectsPendingStart {s : State} {f : TimedFleet.State}
    {p i id owed next t} {ticket : TimedFleet.StartClock}
    (pending : f.pending id ticket) (sameIssue : ticket.key.issue = i) :
    ¬ Step s f p (.transfer i (.start, id) owed) next t := by
  intro step
  cases step
  exact (show NoLiveStart f i (.start, id) from by assumption) (Or.inl rfl) ticket pending sameIssue

private def fixtureIssue : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def fixtureFleet : TimedFleet.State := { fleet := { engine := { world := { dispatch := {
  issues := fun i => if i = 0 ∨ i = 1 then some fixtureIssue else none } } } } }
private def waitAddr : Addr := (.wait 42, 7)
private def waitEffect : Effect := ⟨7, .wait 42, .a2, 0⟩
private def fixture : State := { rows := fun i => {
  effects := fun a => if (i = 0 ∨ i = 1) ∧ a = waitAddr then some waitEffect else none } }
private def fenced0 := fixture.setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
private def fleet0 := reflect fixtureFleet 0 fixtureIssue .a2 1
private def fenced1 := fenced0.setControl 1 { phase := .draining .a2 .a1, epoch := 1 }
private def fleet1 := reflect fleet0 1 fixtureIssue .a2 1
private def moved1 := fenced1.setRows 1 {
  (fenced1.rows 1).dispose waitAddr (.transferred (some 42)) with
  transfers := put (fenced1.rows 1).transfers waitAddr (some 8) }
private def fleetMoved1 := writeObligation fleet1 8 ⟨fixtureIssue.key 1, 0, some 42⟩
private noncomputable def switched1 :=
  (moved1.handoverGrants fleetMoved1 1 .a1 1).setControl 1 { phase := .active .a1, epoch := 1 }
private def fleetSwitched1 :=
  reflect fleetMoved1 1 { fixtureIssue with modeEpoch := 1 } .a1 1

/-- Two issues use the same wait address. Transferring it and switching the
second issue leaves the first issue draining with its wait still uncovered. -/
theorem twoIssueInterleave :
    Step fixture fixtureFleet .dispatch (.fence 0 .a1) fenced0 fleet0 ∧
    Step fenced0 fleet0 .dispatch (.fence 1 .a1) fenced1 fleet1 ∧
    Step fenced1 fleet1 .dispatch (.transfer 1 waitAddr 8) moved1 fleetMoved1 ∧
    Step moved1 fleetMoved1 .dispatch (.finishSwitch 1 1 .a1) switched1 fleetSwitched1 ∧
    (switched1.ledger fleetSwitched1 0).phase = .draining .a2 .a1 ∧
    (switched1.rows 0).effects waitAddr = some waitEffect ∧
    (switched1.rows 0).dispositions waitAddr = none ∧
    (switched1.rows 1).dispositions waitAddr = some (.transferred (some 42)) ∧
    (world fleetSwitched1).dispatch.obligations 8 = some ⟨fixtureIssue.key 1, 0, some 42⟩ := by
  have open1 : Uncommitted fenced1 1 waitAddr waitEffect :=
    ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩
  have live1 : InDrain fenced1 fleet1 1 := ⟨by decide, .a2, .a1, rfl⟩
  have preserveDue : ∀ d, waitEffect.kind.deadline = some d → some 42 = some d :=
    fun _ same => same
  have covered1 : (moved1.ledger fleetMoved1 1).covered := by
    intro a effect found
    by_cases same : a = waitAddr
    · subst a
      exact ⟨.transferred (some 42), rfl⟩
    · simp [State.ledger, moved1, fenced1, fenced0, State.setRows, State.setControl,
        Rows.dispose, fixture, same] at found
  have noneHeld : ∀ id, ¬ HeldPendingGrant fleetMoved1 1 id := by
    rintro _ ⟨_, impossible, _⟩
    cases impossible
  have handed := moved1.handoverGrantsNoneHeld fleetMoved1 1 .a1 1 noneHeld
  refine ⟨.fence _ _ 0 fixtureIssue .a2 .a1 rfl (by decide) rfl rfl rfl (by decide),
    .fence _ _ 1 fixtureIssue .a2 .a1 rfl (by decide) rfl rfl rfl (by decide),
    .transfer _ _ 1 waitAddr waitEffect 8 { fixtureIssue with modeEpoch := 1 } (some 42)
      live1 open1 rfl (by decide) rfl rfl preserveDue
      (by intro wrong; rcases wrong with wrong | wrong <;> cases wrong) (by intro _ wrong; cases wrong),
    .finishSwitch _ _ 1 { fixtureIssue with modeEpoch := 1 } .a2 .a1 1
      rfl (by decide) rfl rfl rfl (moved1.coveredAtSwitchOfNoneHeld _ _ _ covered1 noneHeld),
    ?_, ?_, ?_, ?_, rfl⟩ <;> simp [switched1, handed] <;> rfl

private def startKey : EscalationKey := ⟨0, 0⟩
private def startTicket : TimedFleet.StartClock := ⟨startKey, .architect, 13⟩
private def startEffect : Effect := ⟨7, .start, .a2, 0⟩
private def startFleet : TimedFleet.State := { fixtureFleet with
  now := 10
  starts := put fixtureFleet.starts 7 (some startTicket)
  fleet := { fixtureFleet.fleet with engine := { fixtureFleet.fleet.engine with world := {
    (world fixtureFleet) with daemon := { attempts := fun
      | 7 => some ⟨startKey, .architect, .pending⟩
      | 8 => some ⟨⟨1, 0⟩, .architect, .running⟩
      | _ => none } } } } }
private def startLedger : State := { rows := fun i => {
  effects := fun a => if i = 0 ∧ a = (.start, 7) then some startEffect else none } }
private def fencedStart := startLedger.setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
private def fencedStartFleet := reflect startFleet 0 fixtureIssue .a2 1
private def authorizedStart := fencedStart.setRows 0 {
  fencedStart.rows 0 with startCancellation := put (fencedStart.rows 0).startCancellation 7 (some 1) }
private def cancelledStart := authorizedStart.setRows 0 ((authorizedStart.rows 0).dispose (.start, 7) .cancelled)
private def cancelledStartFleet := retireStart fencedStartFleet 7 startTicket

/-- Cancellation ends attempt 7 with an obsolete result, without ending the
other issue's running attempt 8 or removing the cancelled attempt's ticket. -/
theorem pendingStartCancellationWitness :
    Step startLedger startFleet .dispatch (.fence 0 .a1) fencedStart fencedStartFleet ∧
    Step fencedStart fencedStartFleet .dispatch (.authorizeStartCancellation 0 7)
      authorizedStart fencedStartFleet ∧
    Step authorizedStart fencedStartFleet .daemon (.cancelStart 0 7) cancelledStart cancelledStartFleet ∧
    (world cancelledStartFleet).daemon.attempts 7 = some ⟨startKey, .architect, .ended⟩ ∧
    cancelledStartFleet.results 7 = some (.obsolete 10) ∧
    cancelledStartFleet.starts 7 = some startTicket ∧
    (world cancelledStartFleet).daemon.attempts 8 = some ⟨⟨1, 0⟩, .architect, .running⟩ := by
  have openRow : Uncommitted fencedStart 0 (.start, 7) startEffect :=
    ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩
  have stillOpen : Uncommitted authorizedStart 0 (.start, 7) startEffect :=
    ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩
  have pending : fencedStartFleet.pending 7 startTicket := ⟨rfl, rfl, rfl⟩
  exact ⟨.fence _ _ 0 fixtureIssue .a2 .a1 rfl (by decide) rfl rfl rfl (by decide),
    .authorizeStartCancellation _ _ 0 7 startEffect startTicket
      ⟨by decide, .a2, .a1, rfl⟩ openRow pending rfl rfl rfl,
    .cancelStart _ _ 0 7 startEffect startTicket
      ⟨by decide, .a2, .a1, rfl⟩ stillOpen rfl pending rfl rfl,
    rfl, rfl, rfl, rfl⟩

private def decisionAddress : Addr := (.workDecision, 4)
private def decisionEffect : Effect := ⟨4, .workDecision, .a2, 0⟩
private def decisionOwed : OwedRecord := ⟨startKey, 2, none⟩
private def decisionCut : TimedFleet.State :=
  let f := reflect fixtureFleet 0 fixtureIssue .a2 1
  let w := world f
  let d : AuthoredDecision := ⟨0, 5, startKey, 0, ⟨0, 3⟩, ⟨3, 8⟩⟩
  { f with now := 9, fleet := { f.fleet with engine := { f.fleet.engine with world := {
    w with dispatch := { w.dispatch with obligations := put w.dispatch.obligations 4 (some decisionOwed) }
           agents := { w.agents with decisions := put w.agents.decisions 4 (some d) } } } } }

private def decisionDrain : State :=
  (({} : State).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }).setRows 0
    { effects := put (fun _ => none) decisionAddress (some decisionEffect) }

/-- The actual transfer keeps the owed time. The old writer would have
restarted it at 9; a deadline the decision never had and another issue both fail. -/
theorem workDecisionTransferPreservesOriginalClock :
    ∃ drain after, Step decisionDrain decisionCut .dispatch (.transfer 0 decisionAddress 6) drain after ∧
      (world after).dispatch.obligations 6 = some decisionOwed ∧
      (world (writeObligation decisionCut 6 ⟨startKey, decisionCut.now, none⟩)).dispatch.obligations 6 ≠
        some decisionOwed ∧
      (drain.rows 0).dispositions decisionAddress = some (.transferred none) ∧
      ¬ (decisionDrain.transferTime decisionCut startKey decisionEffect).permits (some 99) ∧
      (decisionDrain.transferTime decisionCut ⟨1, 0⟩ decisionEffect) = .unavailable := by
  exact ⟨_, _, .transfer _ _ 0 decisionAddress decisionEffect 6 { fixtureIssue with modeEpoch := 1 } none
      ⟨by decide, .a2, .a1, rfl⟩ ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩
      rfl (by decide) rfl rfl (by intro _ h; cases h) (by intro h; rcases h with h | h <;> cases h)
      (by intro _ h; cases h) rfl, rfl, by decide, rfl,
      (show ¬ (some 99 : Option Nat) = none by decide), rfl⟩

/-- The send observation copies the actual start's time, not the later send
clock. A seeded ticket missing that stamp and a wrong due both fail closed. -/
theorem delayedGrantCaptureKeepsIssuedAt :
    let queued := { startFleet with now := 7, startLimit := 6 }
    let empty := { queued with starts := fun _ => none }
    let start := ({} : State).afterFleet empty (.start startKey 7) queued
    let before := { queued with now := 10 }
    let sent := { before with sent := put before.sent 7 (some ()) }
    let grant := start.afterFleet before (.send 7) sent
    let effect : Effect := ⟨7, .executionGrant, .a2, 0⟩
    (grant.rows 0).issuedAt (.executionGrant, 7) = some 7 ∧
    grant.transferTime sent startKey effect = .owed 7 none ∧
    ({} : State).transferTime sent startKey effect = .unavailable ∧
    grant.transferTime { sent with startLimit := 5 } startKey effect = .unavailable := by
  exact ⟨rfl, rfl, rfl, rfl⟩

#print axioms workDecisionTransferPreservesOriginalClock
#print axioms delayedGrantCaptureKeepsIssuedAt

namespace EqualRequestIds

private def key : EscalationKey := ⟨0, 0⟩
private def check : CheckSubject := ⟨0, 0⟩
private def approved : ApprovedVerification := ⟨0, [], .noRepository check⟩
private def issue : Issue := {
  row := ⟨.in_progress, true, ⟨0, 0⟩⟩
  closeBasis := { verification := some approved, results := put (fun _ => none) check (some .holds) } }
private def question : PersonAsk := ⟨key, 0, .workDecision 1⟩
private def close : TerminalRequest := .close key 0 0 8
private def askStamp : Effect := ⟨2, .personAsk, .a2, 0⟩
private def closeStamp : Effect := ⟨2, .terminalRequest, .a2, 0⟩
private def on : TimedFleet.State := { fleet := { engine := { world := {
  dispatch := { issues := put (fun _ => none) 0 (some issue) }
  daemon := { slots := [0]
              architectAuthority := put (fun _ => none) key (some 8)
              attempts := put (fun _ => none) 8 (some ⟨key, .architect, .running⟩) } } } } }
private def authored : TimedFleet.State := { on with fleet := { on.fleet with engine := {
  on.fleet.engine with world := { world on with
    agents := { personAskIntents := put (fun _ => none) 2 (some question) } } } } }
private def asked : TimedFleet.State := { authored with fleet := { authored.fleet with engine := {
  authored.fleet.engine with world := { world authored with dispatch := { (world authored).dispatch with
    personAsks := put (fun _ => none) 2 (some question) } } } } }
private def answered : TimedFleet.State := { asked with fleet := { asked.fleet with engine := {
  asked.fleet.engine with world := { world asked with dispatch := { (world asked).dispatch with
    personAnswers := put (fun _ => none) 2 (some ())
    obligations := put (fun _ => none) 4 (some ⟨key, 0, none⟩) } } } } }
private def submitted : TimedFleet.State := { answered with fleet := { answered.fleet with
  finalRequests := put (fun _ => none) 2 (some close) } }
private def ended : TimedFleet.State := { submitted with fleet := { submitted.fleet with
  finalReplies := put (fun _ => none) 2 (some .committed)
  engine := { submitted.fleet.engine with world := { world submitted with dispatch := { (world submitted).dispatch with
    issues := put (world submitted).dispatch.issues 0 (some { issue with row := issue.row.edit .done true, closed := some key }) } } } } }

private abbrev authorEvent : TimedFleet.Event := .base (.engine (.engine (.authorAsk 2 8)))
private abbrev askEvent : TimedFleet.Event := .base (.engine (.engine (.commitAsk 2)))
private abbrev answerEvent : TimedFleet.Event := .base (.engine (.engine (.answerAsk 2)))
private abbrev closeEvent : TimedFleet.Event := .base (.terminal (.submit 2))
private abbrev finishEvent : TimedFleet.Event := .base (.terminal (.answer 2))

private def queuedAsk : State := ({} : State).afterFleet on authorEvent authored
private def acknowledgedAsk : State := queuedAsk.afterFleet authored askEvent asked
private def queuedClose : State := acknowledgedAsk.afterFleet answered closeEvent submitted
private def acknowledgedClose : State := queuedClose.afterFleet submitted finishEvent ended

private theorem stable (s t : TimedFleet.State)
    (unchanged : (world s).dispatch.issues = (world t).dispatch.issues) :
    ∀ i x, (world s).dispatch.issues i = some x →
      ∃ y, (world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless :=
  fun i x found => ⟨x, (congrFun unchanged i).symm.trans found, rfl, rfl⟩

private theorem authorCapture : FleetCapture {} on authorEvent authored := by
  refine ⟨?_, ?_, stable _ _ rfl⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    by_cases a : i = 0 <;> by_cases b : id = 2
    · subst i
      subst id
      have eq : askStamp = effect := Option.some.inj captured
      subst effect
      exact ⟨rfl, rfl, issue, rfl, by decide, rfl, rfl, rfl, rfl⟩
    all_goals
      simp [captureQueue, authors, on, authored, world, put, key, question, a, b, Ne.symm] at captured
  · rintro i ⟨kind, id⟩ impossible
    cases kind <;> cases impossible

private theorem askCapture : FleetCapture queuedAsk authored askEvent asked := by
  refine ⟨?_, ?_, stable _ _ rfl⟩
  · rintro i ⟨kind, id⟩ effect impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ captured
    cases kind <;> try cases captured
    by_cases a : i = 0 <;> by_cases b : id = 2
    · subst i
      subst id
      exact ⟨askStamp, issue, rfl, rfl, rfl, ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    all_goals
      simp [captureCommit, on, authored, asked, world, put, key, question, a, b, Ne.symm] at captured

private theorem closeCapture : FleetCapture acknowledgedAsk answered closeEvent submitted := by
  refine ⟨?_, ?_, stable _ _ rfl⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    by_cases a : i = 0 <;> by_cases b : id = 2
    · subst i
      subst id
      have eq : closeStamp = effect := Option.some.inj captured
      subst effect
      exact ⟨rfl, rfl, issue, rfl, by decide, rfl, rfl, rfl, rfl⟩
    all_goals
      simp [captureQueue, authors, on, authored, asked, answered, submitted, world, put,
        TerminalRequest.key, key, close, a, b, Ne.symm] at captured
  · rintro i ⟨kind, id⟩ impossible
    cases kind <;> cases impossible

private theorem finishCapture : FleetCapture queuedClose submitted finishEvent ended := by
  refine ⟨?_, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ captured
    cases kind <;> try cases captured
    by_cases a : i = 0 <;> by_cases b : id = 2
    · subst i
      subst id
      exact ⟨closeStamp, issue, rfl, rfl, rfl, ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    all_goals
      simp [captureCommit, on, authored, asked, answered, submitted, ended, world, put,
        TerminalRequest.key, key, close, a, b, Ne.symm] at captured
  · intro i x known
    by_cases same : i = 0
    · subst i
      have equal : issue = x := Option.some.inj known
      subst x
      exact ⟨_, rfl, rfl, rfl⟩
    · simp [submitted, answered, asked, authored, on, world, put, same] at known

private theorem authorMove : TimedFleet.Step on .agent authorEvent authored :=
  .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
    (.authorAsk _ 2 0 8 question issue rfl rfl rfl rfl ⟨rfl, rfl⟩ (by decide)) rfl)
    trivial trivial) trivial trivial

private theorem askMove : TimedFleet.Step authored .dispatch askEvent asked :=
  .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.commitAsk _ 2 question issue rfl rfl rfl rfl) rfl)
    trivial trivial) trivial trivial

private theorem answerMove : Move (world asked) .dispatch (.answerAsk 2) (world answered) :=
  .answerAsk _ 2 4 0 question rfl rfl rfl

private theorem closeMove : TimedFleet.Step answered .agent closeEvent submitted :=
  .base _ _ _ _ (.terminal _ _ _ _
    (.submit _ 2 close rfl ⟨issue, rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩) trivial) trivial trivial

private theorem finishMove : TimedFleet.Step submitted .dispatch finishEvent ended := by
  have basis : issue.closeBasis.holds issue.row.basis.revision := by
    refine ⟨rfl, approved, rfl, ?_, rfl, rfl, rfl⟩
    intro _ nope
    cases nope
  have commit : TerminalCommit close (world submitted) (world ended) :=
    .close (world submitted) key 0 0 8 issue rfl rfl (Or.inl rfl) rfl basis rfl rfl ⟨rfl, rfl⟩
  exact .base submitted .dispatch (.terminal (.answer 2)) ended.fleet
    (.terminal submitted.fleet .dispatch (.answer 2) _
      (.accept submitted.fleet.terminal 2 close (world ended) rfl rfl commit) trivial)
    trivial trivial

/-- The same issue and epoch record both an answered ask and an authorized
terminal request with numeric ID 2. The close does not alter the ask receipt. -/
theorem sameNumericAskAndTerminal :
    Step {} on .agent (.fleet authorEvent) queuedAsk authored ∧
      Step queuedAsk authored .dispatch (.fleet askEvent) acknowledgedAsk asked ∧
      Move (world asked) .dispatch (.answerAsk 2) (world answered) ∧
      Step acknowledgedAsk answered .agent (.fleet closeEvent) queuedClose submitted ∧
      Step queuedClose submitted .dispatch (.fleet finishEvent) acknowledgedClose ended ∧
      (acknowledgedAsk.rows 0).receipts (.personAsk, 2) = some 0 ∧
      (acknowledgedClose.rows 0).receipts (.personAsk, 2) = some 0 ∧
      (acknowledgedClose.rows 0).receipts (.terminalRequest, 2) = some 0 ∧
      ended.fleet.finalReplies 2 = some .committed ∧ close.completed (world ended) := by
  exact ⟨.fleet _ authorMove authorCapture, .fleet _ askMove askCapture, answerMove,
    .fleet _ closeMove closeCapture, .fleet _ finishMove finishCapture,
    rfl, rfl, rfl, rfl, ⟨_, rfl, Or.inl rfl⟩⟩

private theorem typedCaptureKeepsStamp {s : State} {f t : TimedFleet.State} {e : TimedFleet.Event}
    {i : IssueId} {a : Addr} {effect : Effect}
    (allowed : s.permitsFleet f e t .original) (capture : captureCommit f t e i a = true)
    (queued : (s.rows i).effects a = some effect) : (s.ledger f i).epoch = effect.epoch := by
  obtain ⟨_, _, live, _, _, _⟩ := (allowed.2.2 i a capture).1 effect queued
  rcases live with active | impossible
  · exact active.2.2.1
  · cases impossible.1

/-- A fence does not reauthor an ask. The durable ask write would still
select its typed address, but the runner rejects the stale queue stamp. -/
theorem staleTypedAskDoesNotCommit :
    ∃ drain fenced : State, ∃ before next : TimedFleet.State,
      Step drain authored .dispatch (.fence 0 .a1) fenced before ∧
      (fenced.rows 0).effects (.personAsk, 2) = some askStamp ∧
      (fenced.ledger before 0).epoch = 1 ∧
      captureCommit before next askEvent 0 (.personAsk, 2) = true ∧
      ¬ fenced.permitsFleet before askEvent next .original := by
  let fenced := queuedAsk.setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
  let before := reflect authored 0 issue .a2 1
  let next := reflect asked 0 issue .a2 1
  have effect : (fenced.rows 0).effects (.personAsk, 2) = some askStamp := rfl
  refine ⟨queuedAsk, fenced, before, next,
    .fence _ _ 0 issue .a2 .a1 rfl (by decide) rfl rfl rfl (by decide), effect, rfl, rfl, ?_⟩
  intro permits
  have stale : (1 : Nat) = 0 := typedCaptureKeepsStamp permits rfl effect
  exact (by decide : (1 : Nat) ≠ 0) stale

#print axioms staleTypedAskDoesNotCommit

#print axioms sameNumericAskAndTerminal

end EqualRequestIds

end Engine.V7.NativeDrain
