import Engine.FleetAuthority

/-!
R12 controls for decision 1 (requests and answers), decision 4a (the life of
an owed act) and decision 8 (the work record).

Every control starts from a state that the native `TimedFleet.Step` reaches,
and runs the native relation and one mutant over the same TimedFleet `State`
and `Event`. Each mutant constructor replaces exactly one native rule at the
event where that rule acts.

Representation boundary. TimedFleet has no volatile fact: every record is
durable and the native crash `.base (.engine (.engine .reboot))` is the
identity. A decision-4a crash mutant is therefore a crash step that loses the
one record that its variant does not keep durably. The model has no
requester-side receipt of an answer distinct from Dispatch's reply row, so a
requester that sees no reply cannot tell a lost request from a lost answer;
the decision-1 lost-answer control is stated for that silence.
-/

namespace Engine.V7.TimedFleet.DurableControls

open Engine.V6
open Fleet.AdmissionFixture

def withWorld (s : State) (world : World) : State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world } } }

def withDispatch (s : State) (dispatch : Dispatch) : State :=
  withWorld s { s.fleet.engine.world with dispatch }

inductive Variant where
  | original | replaysRefusal | dropsSilentGrant | splitsAnswerCommit | dropsOpenObligation
  | dropsSessionRequest | dropsStartClock | obligationNeedsArchitect | reappliesDecision
  | creditsLateReport
  deriving DecidableEq, Repr

inductive MoveWith (variant : Variant) : State → Part → Event → State → Prop where
  | native {s t p e} : Step s p e t → MoveWith variant s p e t
  /-- Decision 1: Dispatch answers a new request with the stored refusal of an
      earlier request with the same payload, whatever the current state. -/
  | replaysRefusal (s : State) (old id : Nat) (req : TerminalRequest)
      (mutant : variant = .replaysRefusal)
      (earlier : s.fleet.finalRequests old = some req) (refused : s.fleet.finalReplies old = some .refused)
      (later : old ≠ id)
      (sent : s.fleet.finalRequests id = some req) (pending : s.fleet.finalReplies id = none) :
      MoveWith variant s .dispatch (.base (.terminal (.answer id))) (s.afterBase (.terminal (.answer id))
        { s.fleet with
          finalReplies := put s.fleet.finalReplies id (some .refused)
          refusalActs := put s.fleet.refusalActs id (some req.key.issue) })
  /-- Decision 1: after a restart the daemon drops a grant request that has no
      reply instead of retrying it under the same request id. -/
  | dropsSilentGrant (s : State) (id : Nat) (r : Admission.Reservation)
      (mutant : variant = .dropsSilentGrant)
      (sent : s.fleet.grants id = some r) (silent : s.fleet.grantReplies id = none) :
      MoveWith variant s .daemon (.base (.admission .reboot))
        { s with fleet := { s.fleet with grants := put s.fleet.grants id none } }
  /-- Decision 4a, records 1 and 2: the person's answer and its obligation are
      two writes, and a Dispatch crash lands between them. -/
  | splitsAnswerCommit (s : State) (id : Nat) (ask : PersonAsk)
      (mutant : variant = .splitsAnswerCommit)
      (openAsk : s.fleet.engine.world.dispatch.personAsks id = some ask)
      (unanswered : s.fleet.engine.world.dispatch.personAnswers id = none) :
      MoveWith variant s .dispatch (.base (.engine (.engine (.answerAsk id))))
        (withDispatch s { s.fleet.engine.world.dispatch with
          personAnswers := put s.fleet.engine.world.dispatch.personAnswers id (some ()) })
  /-- Decision 4a, records 2 and 3: an open, undecided obligation is not
      durable, and a Dispatch crash loses it. -/
  | dropsOpenObligation (s : State) (ob : Nat) (owed : OwedRecord)
      (mutant : variant = .dropsOpenObligation)
      (recorded : s.fleet.engine.world.dispatch.obligations ob = some owed)
      (undecided : s.fleet.engine.world.dispatch.decided ob = none)
      (unauthored : s.fleet.engine.world.agents.decisions ob = none) :
      MoveWith variant s .dispatch (.base (.engine (.engine .reboot)))
        (withDispatch s { s.fleet.engine.world.dispatch with
          obligations := put s.fleet.engine.world.dispatch.obligations ob none })
  /-- Decision 4a, records 3 and 4: the daemon holds a committed session
      request that has no attempt yet only in memory. The model's daemon has no
      own copy of session requests; this crash removes the request from the
      work record the daemon reads, as a stand-in for that copy. -/
  | dropsSessionRequest (s : State) (i : IssueId) (key : V3.RequestKey) (work : V3.WorkRequest)
      (mutant : variant = .dropsSessionRequest)
      (committed : s.fleet.engine.world.dispatch.work i key = some work)
      (unstarted : s.fleet.engine.world.daemon.attempts work.worker = none) :
      MoveWith variant s .daemon (.base (.engine (.engine .reboot)))
        (withDispatch s { s.fleet.engine.world.dispatch with
          work := fun j => if j = i then put (s.fleet.engine.world.dispatch.work i) key none
            else s.fleet.engine.world.dispatch.work j })
  /-- Decision 4a, intent and receipt: the start clock of a pending intent is
      not durable, and a daemon crash loses it. -/
  | dropsStartClock (s : State) (id : SessionId) (ticket : StartClock)
      (mutant : variant = .dropsStartClock) (pending : s.pending id ticket) :
      MoveWith variant s .daemon (.base (.engine (.engine .reboot))) { s with starts := put s.starts id none }
  /-- Decision 4a: Dispatch records a report but opens its obligation only
      toward a live architect. -/
  | obligationNeedsArchitect (s : State) (id report : Nat) (r : AuthoredReport) (x : Issue)
      (mutant : variant = .obligationNeedsArchitect)
      (sent : s.fleet.workRequests id = some (.deliver report)) (pending : s.fleet.workReplies id = none)
      (authored : s.fleet.engine.world.agents.reports report = some r)
      (found : s.fleet.engine.world.dispatch.issues r.key.issue = some x)
      (epoch : r.key = x.key r.key.issue)
      (fresh : s.fleet.engine.world.dispatch.recordedReports report = none)
      (allowed : s.fleet.engine.world.reportMayCommit report r x)
      (noArchitect : ∀ a, ¬ s.fleet.engine.world.currentArchitect r.key a) :
      MoveWith variant s .dispatch (.base (.work (.answer id)))
        { s with fleet := { s.fleet with
          engine := { s.fleet.engine with world := { s.fleet.engine.world with dispatch :=
            { s.fleet.engine.world.dispatch with
              recordedReports := put s.fleet.engine.world.dispatch.recordedReports report (some r) } } }
          workReplies := put s.fleet.workReplies id (some .committed) } }
  /-- Decision 8: a duplicate commit request for a decision that is already
      written is applied again, to the next open obligation of the same key. -/
  | reappliesDecision (s : State) (id ob next : Nat) (i : IssueId) (key : V3.RequestKey)
      (d : AuthoredDecision) (owed : OwedRecord)
      (mutant : variant = .reappliesDecision)
      (sent : s.fleet.workRequests id = some (.commit i key)) (pending : s.fleet.workReplies id = none)
      (decision : s.fleet.engine.world.agents.decisions ob = some d) (request : d.request = key)
      (written : s.fleet.engine.world.dispatch.decided ob = some d.work)
      (opened : s.fleet.engine.world.dispatch.obligations next = some owed)
      (sameKey : owed.key = d.key) (undecided : s.fleet.engine.world.dispatch.decided next = none) :
      MoveWith variant s .dispatch (.base (.work (.answer id)))
        { s with fleet := { s.fleet with
          engine := { s.fleet.engine with world := { s.fleet.engine.world with dispatch :=
            { s.fleet.engine.world.dispatch with
              decided := put s.fleet.engine.world.dispatch.decided next (some d.work) } } }
          workReplies := put s.fleet.workReplies id (some .committed) } }
  /-- Decision 8: Dispatch credits a report whose attempt has ended, with no
      late-report approval in the record. -/
  | creditsLateReport (s : State) (id report now deadline : Nat) (r : AuthoredReport) (x : Issue)
      (mutant : variant = .creditsLateReport)
      (sent : s.fleet.workRequests id = some (.deliver report)) (pending : s.fleet.workReplies id = none)
      (authored : s.fleet.engine.world.agents.reports report = some r)
      (found : s.fleet.engine.world.dispatch.issues r.key.issue = some x)
      (epoch : r.key = x.key r.key.issue)
      (fresh : s.fleet.engine.world.dispatch.recordedReports report = none)
      (newOwed : s.fleet.engine.world.dispatch.obligations r.obligation = none)
      (stepless : x.stepless = true) (mode : r.modeEpoch = x.modeEpoch)
      (runEpoch : r.request.runEpoch = r.key.epoch)
      (named : (s.fleet.engine.world.dispatch.work r.key.issue r.request |>.map (·.worker)) = some r.attempt) :
      MoveWith variant s .dispatch (.base (.work (.answer id)))
        { s with fleet := { s.fleet with
          engine := { s.fleet.engine with world := { s.fleet.engine.world with dispatch :=
            { s.fleet.engine.world.dispatch with
              recordedReports := put s.fleet.engine.world.dispatch.recordedReports report (some r)
              obligations := put s.fleet.engine.world.dispatch.obligations r.obligation
                (some ⟨r.key, now, deadline⟩) } } }
          workReplies := put s.fleet.workReplies id (some .committed) } }

theorem originalStep {s t : State} {p : Part} {e : Event} (move : MoveWith .original s p e t) : Step s p e t := by
  cases move <;> first | assumption | contradiction

structure Run (variant : Variant) where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Event
  valid : ∀ n, MoveWith variant (state n) (owner n) (event n) (state (n + 1))

/-- Weak fairness for the handlers that `handles` selects, owned by `owner`. -/
def Run.fairFor {variant : Variant} (run : Run variant) (owner : Part) (handles : Event → Prop) : Prop :=
  ∀ e n, handles e → (∀ m ≥ n, ∃ t, MoveWith variant (run.state m) owner e t) → ∃ m ≥ n, run.event m = e

theorem fairWhenDisabled {variant : Variant} (run : Run variant) (owner : Part) (handles : Event → Prop)
    (k : Nat) (disabled : ∀ e m t, handles e → k ≤ m → ¬ MoveWith variant (run.state m) owner e t) :
    run.fairFor owner handles := by
  intro e n selected always
  obtain ⟨t, move⟩ := always (n + k) (Nat.le_add_right n k)
  exact (disabled e (n + k) t selected (Nat.le_add_left k n) move).elim

def oneThenTicks {variant : Variant} (a b : State) (p : Part) (e : Event)
    (first : MoveWith variant a p e b) : Run variant where
  state | 0 => a | n + 1 => { b with now := b.now + n }
  owner | 0 => p | _ + 1 => .daemon
  event | 0 => e | _ + 1 => .tick
  valid n := by
    cases n with
    | zero => exact first
    | succ k => exact .native (.tick { b with now := b.now + k })

def twoThenTicks {variant : Variant} (a b c : State) (p q : Part) (e f : Event)
    (first : MoveWith variant a p e b) (second : MoveWith variant b q f c) : Run variant where
  state | 0 => a | 1 => b | n + 2 => { c with now := c.now + n }
  owner | 0 => p | 1 => q | _ + 2 => .daemon
  event | 0 => e | 1 => f | _ + 2 => .tick
  valid n := by
    match n with
    | 0 => exact first
    | 1 => exact second
    | k + 2 => exact .native (.tick { c with now := c.now + k })

def threeThenTicks {variant : Variant} (a b c d : State) (p q r : Part) (e f g : Event)
    (first : MoveWith variant a p e b) (second : MoveWith variant b q f c)
    (third : MoveWith variant c r g d) : Run variant where
  state | 0 => a | 1 => b | 2 => c | n + 3 => { d with now := d.now + n }
  owner | 0 => p | 1 => q | 2 => r | _ + 3 => .daemon
  event | 0 => e | 1 => f | 2 => g | _ + 3 => .tick
  valid n := by
    match n with
    | 0 => exact first
    | 1 => exact second
    | 2 => exact third
    | k + 3 => exact .native (.tick { d with now := d.now + k })

private theorem fairAfterOne {v : Variant} (a b : State) (p : Part) (e : Event)
    (first : MoveWith v a p e b) (owner : Part) (handles : Event → Prop)
    (quiet : ∀ n e' t, handles e' → ¬ MoveWith v { b with now := b.now + n } owner e' t) :
    (oneThenTicks a b p e first).fairFor owner handles := by
  apply fairWhenDisabled _ _ _ 1
  intro e' m t selected later
  obtain ⟨j, rfl⟩ : ∃ j, m = j + 1 := ⟨m - 1, by omega⟩
  exact quiet j e' t selected

private theorem fairAfterTwo {v : Variant} (a b c : State) (p q : Part) (e f : Event)
    (first : MoveWith v a p e b) (second : MoveWith v b q f c) (owner : Part) (handles : Event → Prop)
    (quiet : ∀ n e' t, handles e' → ¬ MoveWith v { c with now := c.now + n } owner e' t) :
    (twoThenTicks a b c p q e f first second).fairFor owner handles := by
  apply fairWhenDisabled _ _ _ 2
  intro e' m t selected later
  obtain ⟨j, rfl⟩ : ∃ j, m = j + 2 := ⟨m - 2, by omega⟩
  exact quiet j e' t selected

private theorem fairAfterThree {v : Variant} (a b c d : State) (p q r : Part) (e f g : Event)
    (first : MoveWith v a p e b) (second : MoveWith v b q f c) (third : MoveWith v c r g d)
    (owner : Part) (handles : Event → Prop)
    (quiet : ∀ n e' t, handles e' → ¬ MoveWith v { d with now := d.now + n } owner e' t) :
    (threeThenTicks a b c d p q r e f g first second third).fairFor owner handles := by
  apply fairWhenDisabled _ _ _ 3
  intro e' m t selected later
  obtain ⟨j, rfl⟩ : ∃ j, m = j + 3 := ⟨m - 3, by omega⟩
  exact quiet j e' t selected

private theorem ne_none_of_eq_some {α : Type} {x : Option α} {a : α} (h : x = some a) : x ≠ none := by
  intro empty
  rw [h] at empty
  cases empty

/-! Inversions: which records each handler needs. -/

private theorem fleetCoreMove {s t : Fleet.State} {p : Part} {e : V6.Event}
    (step : Fleet.Step s p (.engine (.engine e)) t) : ∃ w, Move s.engine.world p e w := by
  cases step
  exact ⟨_, projectsWorldStep ‹V7.Step _ _ _ _›⟩

private theorem baseCoreMove {s t : State} {p : Part} {e : V6.Event}
    (step : Step s p (.base (.engine (.engine e))) t) : ∃ w, Move s.fleet.engine.world p e w :=
  fleetCoreMove (projectsFleet step)

private theorem terminalPremise {a b : TerminalState} {p : Part} {id : Nat}
    (h : TerminalStep a p (.answer id) b) : (∃ req, a.outbox id = some req) ∧ a.replies id = none := by
  cases h <;> exact ⟨⟨_, by assumption⟩, by assumption⟩

private theorem terminalAnswerNeeds {v : Variant} {s t : State} {p : Part} {id : Nat}
    (move : MoveWith v s p (.base (.terminal (.answer id))) t) :
    (∃ req, s.fleet.finalRequests id = some req) ∧ s.fleet.finalReplies id = none := by
  cases move
  case native actual => exact terminalPremise (Fleet.stepProjectsTerminal (projectsFleet actual))
  case replaysRefusal => exact ⟨⟨_, by assumption⟩, by assumption⟩

private theorem grantPremise {a b : Admission.State} {p : Part} {id : Nat}
    (m : Admission.Step a p (.reply id) b) : (∃ r, a.requests id = some r) ∧ a.replies id = none := by
  cases m
  exact ⟨⟨_, by assumption⟩, by assumption⟩

private theorem grantAnswerNeeds {v : Variant} {s t : State} {p : Part} {id : Nat}
    (move : MoveWith v s p (.base (.admission (.reply id))) t) :
    (∃ r, s.fleet.grants id = some r) ∧ s.fleet.grantReplies id = none := by
  cases move
  case native actual => exact grantPremise (Fleet.stepProjectsAdmission (projectsFleet actual))

private theorem answerAskPremise {w w' : World} {p : Part} {id : Nat} (move : Move w p (.answerAsk id) w') :
    (∃ ask, w.dispatch.personAsks id = some ask) ∧ w.dispatch.personAnswers id = none := by
  cases move
  exact ⟨⟨_, by assumption⟩, by assumption⟩

private theorem answerAskNeeds {v : Variant} {s t : State} {p : Part} {id : Nat}
    (move : MoveWith v s p (.base (.engine (.engine (.answerAsk id)))) t) :
    (∃ ask, s.fleet.engine.world.dispatch.personAsks id = some ask) ∧
      s.fleet.engine.world.dispatch.personAnswers id = none := by
  cases move
  case native actual =>
    obtain ⟨_, core⟩ := baseCoreMove actual
    exact answerAskPremise core
  case splitsAnswerCommit => exact ⟨⟨_, by assumption⟩, by assumption⟩

private theorem decidePremise {w w' : World} {p : Part} {id : Nat} (move : Move w p (.workDecided id) w') :
    (∃ owed, w.dispatch.obligations id = some owed) ∧ w.agents.decisions id = none := by
  cases move
  exact ⟨⟨_, by assumption⟩, by assumption⟩

private theorem decideNeeds {v : Variant} {s t : State} {p : Part} {id : Nat}
    (move : MoveWith v s p (.base (.engine (.engine (.workDecided id)))) t) :
    (∃ owed, s.fleet.engine.world.dispatch.obligations id = some owed) ∧
      s.fleet.engine.world.agents.decisions id = none := by
  cases move
  case native actual =>
    obtain ⟨_, core⟩ := baseCoreMove actual
    exact decidePremise core

private theorem workerIntentPremise {s t : V7.State} {p : Part} {key : EscalationKey} {id : SessionId}
    (step : V7.Step s p (.workerIntent key id) t) :
    ∃ request work, s.world.dispatch.work key.issue request = some work ∧ work.worker = id := by
  cases step
  exact ⟨_, _, by assumption, by assumption⟩

private theorem fleetWorkerPremise {s t : Fleet.State} {p : Part} {key : EscalationKey} {id : SessionId}
    (step : Fleet.Step s p (.engine (.workerIntent key id)) t) :
    ∃ request work, s.engine.world.dispatch.work key.issue request = some work ∧ work.worker = id := by
  cases step
  exact workerIntentPremise ‹V7.Step _ _ _ _›

private theorem workerNeeds {v : Variant} {s t : State} {p : Part} {key : EscalationKey} {id : SessionId}
    (move : MoveWith v s p (.worker key id) t) :
    s.starts id = none ∧ ∃ request work, s.fleet.engine.world.dispatch.work key.issue request = some work ∧
      work.worker = id := by
  cases move
  case native actual =>
    cases actual
    exact ⟨‹s.starts id = none›, fleetWorkerPremise ‹Fleet.Step _ _ _ _›⟩

def attemptHandler (id : SessionId) (e : Event) : Prop :=
  e = .send id ∨ e = .connected id ∨ e = .timeout id ∨ e = .runtimeRefused id ∨ e = .retire id

private theorem handlerNeedsPending {v : Variant} {s t : State} {p : Part} {e : Event} {id : SessionId}
    (selected : attemptHandler id e) (move : MoveWith v s p e t) : ∃ ticket, s.pending id ticket := by
  rcases selected with rfl | rfl | rfl | rfl | rfl
  all_goals
    cases move
    rename_i actual
    cases actual
    exact ⟨_, by assumption⟩

private theorem workPremise {a b : WorkState} {p : Part} {id : Nat} (h : WorkStep a p (.answer id) b) :
    (∃ duty, a.requests id = some duty) ∧ a.replies id = none := by
  cases h <;> exact ⟨⟨_, by assumption⟩, by assumption⟩

private theorem workAnswerNeeds {v : Variant} {s t : State} {p : Part} {id : Nat}
    (move : MoveWith v s p (.base (.work (.answer id))) t) :
    (∃ duty, s.fleet.workRequests id = some duty) ∧ s.fleet.workReplies id = none := by
  cases move
  case native actual => exact workPremise (Fleet.stepProjectsWork (projectsFleet actual))
  case obligationNeedsArchitect => exact ⟨⟨_, by assumption⟩, by assumption⟩
  case reappliesDecision => exact ⟨⟨_, by assumption⟩, by assumption⟩
  case creditsLateReport => exact ⟨⟨_, by assumption⟩, by assumption⟩

private theorem recordMoveReady {w w' : World} {p : Part} {id : Nat}
    (move : Move w p (.reportRecorded id) w') : (EngineDuty.deliverReport id).ready w := by
  cases move
  exact ⟨_, _, by assumption, by assumption, by assumption, by assumption, by assumption, by assumption⟩

/-- A deliver request whose report the request contract refuses can only be
    answered with a refusal. -/
private theorem deliverRefusedWhenUnready {s t : WorkState} {p : Part} {id report : Nat}
    (move : WorkStep s p (.answer id) t) (sent : s.requests id = some (.deliver report))
    (notReady : ¬ (EngineDuty.deliverReport report).ready s.engine.world)
    (notDone : ¬ (EngineDuty.deliverReport report).completed s.engine.world) :
    t.replies id = some .preconditionFailed := by
  cases move
  case execute other after commit known _ =>
    have same : DispatchDuty.deliver report = other := Option.some.inj (sent.symm.trans known)
    subst other
    exact (notReady (recordMoveReady commit)).elim
  case replay other done known _ =>
    have same : DispatchDuty.deliver report = other := Option.some.inj (sent.symm.trans known)
    subst other
    exact (notDone done).elim
  case refuse => simp [put]

/-! Quiet tails: after the first steps no selected handler is enabled. -/

def terminalAnswer (e : Event) : Prop := ∃ id, e = .base (.terminal (.answer id))
def grantReply (e : Event) : Prop := ∃ id, e = .base (.admission (.reply id))
def answerHandler (e : Event) : Prop := ∃ id, e = .base (.engine (.engine (.answerAsk id)))

private theorem terminalQuiet {v : Variant} (s : State)
    (answered : ∀ id, s.fleet.finalRequests id = none ∨ s.fleet.finalReplies id ≠ none) :
    ∀ n e t, terminalAnswer e → ¬ MoveWith v { s with now := s.now + n } .dispatch e t := by
  intro n e t selected move
  obtain ⟨id, rfl⟩ := selected
  obtain ⟨⟨req, sent⟩, pending⟩ := terminalAnswerNeeds move
  rcases answered id with empty | replied
  · have known : s.fleet.finalRequests id = some req := sent
    cases empty.symm.trans known
  · exact replied pending

private theorem grantQuiet {v : Variant} (s : State)
    (quiet : ∀ id, s.fleet.grants id = none ∨ s.fleet.grantReplies id ≠ none) :
    ∀ n e t, grantReply e → ¬ MoveWith v { s with now := s.now + n } .dispatch e t := by
  intro n e t selected move
  obtain ⟨id, rfl⟩ := selected
  obtain ⟨⟨r, sent⟩, pending⟩ := grantAnswerNeeds move
  rcases quiet id with empty | replied
  · have known : s.fleet.grants id = some r := sent
    cases empty.symm.trans known
  · exact replied pending

private theorem answerAskQuiet {v : Variant} (s : State)
    (asks : ∀ id, id ≠ 3 → s.fleet.engine.world.dispatch.personAsks id = none)
    (done : s.fleet.engine.world.dispatch.personAnswers 3 = some ()) :
    ∀ n e t, answerHandler e → ¬ MoveWith v { s with now := s.now + n } .dispatch e t := by
  intro n e t selected move
  obtain ⟨id, rfl⟩ := selected
  obtain ⟨⟨ask, found⟩, pending⟩ := answerAskNeeds move
  by_cases same : id = 3
  · subst id
    have unanswered : s.fleet.engine.world.dispatch.personAnswers 3 = none := pending
    cases done.symm.trans unanswered
  · have known : s.fleet.engine.world.dispatch.personAsks id = some ask := found
    cases (asks id same).symm.trans known

private theorem decideQuiet {v : Variant} (s : State) (ob : Nat)
    (blocked : s.fleet.engine.world.dispatch.obligations ob = none ∨
      s.fleet.engine.world.agents.decisions ob ≠ none) :
    ∀ n e t, e = .base (.engine (.engine (.workDecided ob))) →
      ¬ MoveWith v { s with now := s.now + n } .agent e t := by
  intro n e t selected move
  subst selected
  obtain ⟨⟨owed, found⟩, fresh⟩ := decideNeeds move
  rcases blocked with empty | decided
  · have known : s.fleet.engine.world.dispatch.obligations ob = some owed := found
    cases empty.symm.trans known
  · exact decided fresh

private theorem workerQuiet {v : Variant} (s : State) (key : EscalationKey) (id : SessionId)
    (blocked : s.starts id ≠ none ∨ ∀ request, s.fleet.engine.world.dispatch.work key.issue request = none) :
    ∀ n e t, e = .worker key id → ¬ MoveWith v { s with now := s.now + n } .daemon e t := by
  intro n e t selected move
  subst selected
  obtain ⟨fresh, request, work, committed, _⟩ := workerNeeds move
  rcases blocked with started | empty
  · exact started fresh
  · have known : s.fleet.engine.world.dispatch.work key.issue request = some work := committed
    cases (empty request).symm.trans known

private theorem attemptQuiet {v : Variant} (s : State) (id : SessionId)
    (settled : ∀ ticket, ¬ s.pending id ticket) :
    ∀ n e t, attemptHandler id e → ¬ MoveWith v { s with now := s.now + n } .daemon e t := by
  intro n e t selected move
  obtain ⟨ticket, pending⟩ := handlerNeedsPending selected move
  exact settled ticket pending

private theorem workQuiet {v : Variant} (s : State) (id : Nat) (replied : s.fleet.workReplies id ≠ none) :
    ∀ n e t, e = .base (.work (.answer id)) → ¬ MoveWith v { s with now := s.now + n } .dispatch e t := by
  intro n e t selected move
  subst selected
  exact replied (workAnswerNeeds move).2

/-! The shared native prefix: a running architect on issue 0 (as in
    `FleetRuleControls`, rebuilt here because those fixtures are private). -/

private def start (fleet : Fleet.State) : State := { fleet }
private def root : EscalationKey := ⟨0, 0⟩
private def active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

private theorem liftWorld {s : State} {p : Part} {e : V6.Event} {w : World}
    (move : Move s.fleet.engine.world p e w) (current : V7.Event.currentV7 e = true)
    (allowed : Fleet.allowCore (V7.Action.engine e))
    (gate : s.fleet.engineGate (V7.Action.engine e)) (ordinary : regular (.engine (.engine e)))
    (guard : s.baseGuard (.engine (.engine e))) :
    Step s p (.base (.engine (.engine e))) (withWorld s w) := by
  cases e <;>
    exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) ordinary guard

/-- The native daemon crash: every record is durable, so it changes nothing. -/
private theorem daemonReboot (s : State) : Step s .daemon (.base (.engine (.engine .reboot))) s :=
  liftWorld (w := s.fleet.engine.world) (.reboot _) rfl trivial trivial trivial trivial

private theorem reachedReserved : Reachable (start reserved) :=
  .next (.next (.next (.initial 1)
    (Step.base (start empty) .dispatch _ created createStep trivial trivial))
    (Step.base (start created) .dispatch _ eligible eligibilityStep trivial trivial))
    (Step.base (start eligible) .daemon _ reserved reserveStep trivial trivial)

private theorem grantAnswerStep : Step (start reserved) .dispatch (.base (.admission (.reply 3))) (start granted) :=
  Step.base (start reserved) .dispatch _ granted grantStep trivial trivial

private theorem reachedGranted : Reachable (start granted) := .next reachedReserved grantAnswerStep

private def pendingFleet : Fleet.State := { granted with engine := { granted.engine with world := {
  granted.engine.world with daemon := { granted.engine.world.daemon with
    attempts := put granted.engine.world.daemon.attempts 8 (some ⟨root, .architect, .pending⟩) } } } }
private def archClock : StartClock := ⟨root, .architect, 1⟩
private def pendingArch : State := { start pendingFleet with starts := put (fun _ => none) 8 (some archClock) }
private def sentFleet : Fleet.State := { pendingFleet with engine := { pendingFleet.engine with world := {
  pendingFleet.engine.world with daemon := { pendingFleet.engine.world.daemon with
    runtimeOutbox := put pendingFleet.engine.world.daemon.runtimeOutbox 8 (some root) } } } }
private def sentArch : State := { pendingArch with fleet := sentFleet, sent := put pendingArch.sent 8 (some ()) }
private def runningFleet : Fleet.State := { sentFleet with engine := { sentFleet.engine with world := {
  sentFleet.engine.world with daemon := { sentFleet.engine.world.daemon with
    attempts := put sentFleet.engine.world.daemon.attempts 8 (some ⟨root, .architect, .running⟩)
    architectAuthority := put sentFleet.engine.world.daemon.architectAuthority root (some 8) } } } }
private def running : State := { sentArch with
  fleet := runningFleet
  results := put sentArch.results 8 (some (.running 0))
  deliveries := fun (key, reader) =>
    if reader = 8 ∧ archClock.role = .architect ∧ key.parent = archClock.key ∧
        (sentArch.fleet.engine.owed key).isSome then some () else sentArch.deliveries (key, reader) }

private theorem reachedRunning : Reachable running := by
  have noLive : ¬ LiveOrReplacing granted.engine.world root := by
    rintro ⟨_, _, h, _⟩
    cases h
  obtain ⟨_, reservation, held, same, _, _, _, noWait, grant⟩ := grantWanted
  have openSlot : granted.hasAdmittedSlot root := ⟨reservation, held, same, grant⟩
  have intent : Step (start granted) .daemon (.start root 8) pendingArch :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ root 8 active 0 rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, openSlot⟩)
      (Nat.le_refl 0) noLive rfl rfl
  have send : Step pendingArch .daemon (.send 8) sentArch :=
    .send _ _ archClock _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 8 ⟨root, .architect, .pending⟩ active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have connected : Step sentArch .daemon (.connected 8) running := by
    exact Step.connected sentArch 8 archClock runningFleet ⟨rfl, rfl, rfl⟩ rfl
      (.engine _ _ _ _ (.engine _ _ _ _ (.receiveRunning _ 8 ⟨root, .architect, .pending⟩ active
        rfl rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  exact .next (.next (.next reachedGranted intent) send) connected

/-! Decision 1, a refusal replayed. The first close is refused because its
    delivery result is missing; Dispatch records the result; the architect
    rereads, decides again and sends a new request with the same payload. -/

private def doneCheck : CheckSubject := ⟨1, 1⟩
private def doneBasis : CloseBasis := {
  issueRevision := 2
  verification := some ⟨0, [], .noRepository doneCheck⟩
  results := put (fun _ => none) doneCheck (some .holds) }
private def workDone : Issue := { active with closeBasis := doneBasis }
private def closeReq : TerminalRequest := .close root 0 0 8

private def submittedOnce : State := { running with fleet := { running.fleet with
  finalRequests := put running.fleet.finalRequests 1 (some closeReq) } }

private theorem submitOnceStep : Step running .agent (.base (.terminal (.submit 1))) submittedOnce :=
  .base _ _ _ _ (.terminal _ _ _ _ (.submit _ 1 closeReq rfl) trivial) trivial trivial

private theorem notReadyBeforeBasis : ¬ closeReq.ready submittedOnce.fleet.engine.world := by
  rintro ⟨x, found, _, _, _, basis, _⟩
  have same : active = x := Option.some.inj found
  subst x
  obtain ⟨_, v, verified, _⟩ := basis
  cases verified

private def refusedOnce : State := submittedOnce.afterBase (.terminal (.answer 1))
  (submittedOnce.fleet.applyTerminal { submittedOnce.fleet.terminal with
    replies := put submittedOnce.fleet.terminal.replies 1 (some .refused)
    architectNext := put submittedOnce.fleet.terminal.architectNext 1 (some closeReq.key.issue) })

private theorem refuseOnceStep : Step submittedOnce .dispatch (.base (.terminal (.answer 1))) refusedOnce :=
  .base _ _ _ _ (.terminal _ _ _ _ (.refuse _ 1 closeReq rfl rfl notReadyBeforeBasis) trivial) trivial trivial

private def basisWorld : World := { refusedOnce.fleet.engine.world with
  dispatch := { refusedOnce.fleet.engine.world.dispatch with
    issues := put refusedOnce.fleet.engine.world.dispatch.issues 0 (some workDone) } }
private def verifiedOnce : State := withWorld refusedOnce basisWorld

private theorem basisStep : Step refusedOnce .dispatch (.base (.engine (.engine (.basisRecorded 0)))) verifiedOnce :=
  liftWorld (.recordBasis _ 0 active doneBasis rfl rfl) rfl trivial trivial trivial trivial

private def decidedOnce : State := { verifiedOnce with
  refusalDecisions := put verifiedOnce.refusalDecisions 1 (some .retryWithNewRequest) }

private theorem redecideStep : Step verifiedOnce .agent (.refusalDecided 1) decidedOnce :=
  .refusalDecided _ 1 0 8 ⟨root, 1⟩ workDone .retryWithNewRequest rfl rfl rfl rfl rfl rfl

private def resubmitted : State := { decidedOnce with fleet := { decidedOnce.fleet with
  finalRequests := put decidedOnce.fleet.finalRequests 2 (some closeReq) } }

private theorem resubmitStep : Step decidedOnce .agent (.base (.terminal (.submit 2))) resubmitted :=
  .base _ _ _ _ (.terminal _ _ _ _ (.submit _ 2 closeReq rfl) trivial) trivial trivial

private theorem reachedResubmitted : Reachable resubmitted :=
  .next (.next (.next (.next (.next reachedRunning submitOnceStep) refuseOnceStep) basisStep) redecideStep)
    resubmitStep

private theorem readyAgain : closeReq.ready resubmitted.fleet.engine.world := by
  refine ⟨workDone, rfl, rfl, Or.inl rfl, rfl, ⟨rfl, _, rfl, ?_, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩
  intro _ h
  cases h

private theorem bothAnswered (s : State)
    (requests : s.fleet.finalRequests = put (put (fun _ => none) 1 (some closeReq)) 2 (some closeReq))
    (one : s.fleet.finalReplies 1 ≠ none) (two : s.fleet.finalReplies 2 ≠ none) :
    ∀ id, s.fleet.finalRequests id = none ∨ s.fleet.finalReplies id ≠ none := by
  intro id
  by_cases first : id = 1
  · subst id
    exact Or.inr one
  · by_cases second : id = 2
    · subst id
      exact Or.inr two
    · left
      rw [requests]
      simp [put, first, second]

/-- Both runs answer the same resubmitted close, which the close rule allows
    and the current architect authorizes, under the same terminal-handler
    fairness. The original commits it; the mutant answers with the earlier
    refusal and the issue never reaches `done`, breaking (C), and the request
    gets a refusal that its contract does not allow, breaking (A). -/
theorem refusalReplayControl :
    ∃ original : Run .original, ∃ mutant : Run .replaysRefusal,
      Reachable resubmitted ∧ original.state 0 = resubmitted ∧ mutant.state 0 = resubmitted ∧
      resubmitted.fleet.finalRequests 1 = some closeReq ∧
      resubmitted.fleet.finalReplies 1 = some .refused ∧
      resubmitted.refusalDecisions 1 = some .retryWithNewRequest ∧
      resubmitted.fleet.finalRequests 2 = some closeReq ∧ resubmitted.fleet.finalReplies 2 = none ∧
      closeReq.ready resubmitted.fleet.engine.world ∧
      original.event 0 = .base (.terminal (.answer 2)) ∧ mutant.event 0 = .base (.terminal (.answer 2)) ∧
      original.fairFor .dispatch terminalAnswer ∧ mutant.fairFor .dispatch terminalAnswer ∧
      closeReq.completed (original.state 1).fleet.engine.world ∧
      (mutant.state 1).fleet.finalReplies 2 = some .refused ∧
      ∀ n, ¬ closeReq.completed (mutant.state n).fleet.engine.world := by
  obtain ⟨world, commit⟩ := readyTerminalCommit closeReq resubmitted.fleet.engine.world readyAgain
  let positive : TerminalState := { resubmitted.fleet.terminal with
    engine := { resubmitted.fleet.engine with world }
    replies := put resubmitted.fleet.finalReplies 2 (some .committed) }
  let okay := resubmitted.afterBase (.terminal (.answer 2)) (resubmitted.fleet.applyTerminal positive)
  have accept : MoveWith .original resubmitted .dispatch (.base (.terminal (.answer 2))) okay :=
    .native (.base _ _ _ _ (.terminal _ _ _ positive (.accept _ 2 closeReq world rfl rfl commit) trivial)
      trivial trivial)
  let bad := resubmitted.afterBase (.terminal (.answer 2)) { resubmitted.fleet with
    finalReplies := put resubmitted.fleet.finalReplies 2 (some .refused)
    refusalActs := put resubmitted.fleet.refusalActs 2 (some closeReq.key.issue) }
  have replay : MoveWith .replaysRefusal resubmitted .dispatch (.base (.terminal (.answer 2))) bad :=
    .replaysRefusal _ 1 2 closeReq rfl rfl rfl (by decide) rfl rfl
  have okayAnswered := bothAnswered okay rfl
    (ne_none_of_eq_some (show okay.fleet.finalReplies 1 = some .refused from rfl))
    (ne_none_of_eq_some (show okay.fleet.finalReplies 2 = some .committed from rfl))
  have badAnswered := bothAnswered bad rfl
    (ne_none_of_eq_some (show bad.fleet.finalReplies 1 = some .refused from rfl))
    (ne_none_of_eq_some (show bad.fleet.finalReplies 2 = some .refused from rfl))
  have unfinished : ¬ closeReq.completed resubmitted.fleet.engine.world := by
    rintro ⟨x, found, closed | stopped⟩
    · have same : workDone = x := Option.some.inj found
      subst x
      cases closed
    · obtain ⟨_, receipt, _⟩ := stopped
      have same : workDone = x := Option.some.inj found
      subst x
      cases receipt
  refine ⟨oneThenTicks resubmitted okay .dispatch _ accept, oneThenTicks resubmitted bad .dispatch _ replay,
    reachedResubmitted, rfl, rfl, rfl, rfl, rfl, rfl, rfl, readyAgain, rfl, rfl,
    fairAfterOne _ _ _ _ accept .dispatch terminalAnswer (terminalQuiet okay okayAnswered),
    fairAfterOne _ _ _ _ replay .dispatch terminalAnswer (terminalQuiet bad badAnswered),
    commit.completed, rfl, ?_⟩
  intro n
  cases n <;> exact unfinished

/-! Decision 1, an answer not retried under the same request id. The daemon
    has sent grant request 3 and sees no reply. -/

private def firstGrant : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩
private def forgotten : State := { start reserved with fleet := { (start reserved).fleet with
  grants := put (start reserved).fleet.grants 3 none } }

private theorem admissionRebootReserved :
    Step (start reserved) .daemon (.base (.admission .reboot)) (start reserved) :=
  .base _ _ _ _ (.admission _ _ _ _ (.reboot _) trivial trivial) trivial trivial

private theorem unansweredNotAdmitted (s : Fleet.State)
    (held : s.occupied = [firstGrant]) (silent : s.grantReplies 3 = none) : ¬ s.hasAdmittedSlot root := by
  rintro ⟨r, member, _, route⟩
  rw [held, List.mem_singleton] at member
  subst r
  rcases route with route | ⟨_, committed⟩
  · cases route
  · have reply : s.grantReplies 3 = some (.committed _) := committed
    rw [silent] at reply
    cases reply

/-- The original keeps the request across the restart and Dispatch answers it;
    the issue is admitted. The mutant drops it at the restart; under the same
    grant-reply fairness the request is never answered and the issue is never
    admitted, breaking (A)'s "a durable request already submitted commits or
    gets the refusal its request contract allows". -/
theorem silentGrantRetryControl :
    ∃ original : Run .original, ∃ mutant : Run .dropsSilentGrant,
      Reachable (start reserved) ∧ original.state 0 = start reserved ∧ mutant.state 0 = start reserved ∧
      (start reserved).fleet.grants 3 = some firstGrant ∧ (start reserved).fleet.grantReplies 3 = none ∧
      original.event 0 = .base (.admission .reboot) ∧ mutant.event 0 = .base (.admission .reboot) ∧
      original.fairFor .dispatch grantReply ∧ mutant.fairFor .dispatch grantReply ∧
      (original.state 2).fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
      (original.state 2).fleet.hasAdmittedSlot root ∧
      ∀ n, (mutant.state n).fleet.grantReplies 3 = none ∧ ¬ (mutant.state n).fleet.hasAdmittedSlot root := by
  have drop : MoveWith .dropsSilentGrant (start reserved) .daemon (.base (.admission .reboot)) forgotten :=
    .dropsSilentGrant _ 3 firstGrant rfl rfl rfl
  have grantedQuiet : ∀ id, (start granted).fleet.grants id = none ∨ (start granted).fleet.grantReplies id ≠ none := by
    intro id
    by_cases three : id = 3
    · subst id
      exact Or.inr (ne_none_of_eq_some
        (show (start granted).fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) from rfl))
    · left
      show put (fun _ => none) 3 (some firstGrant) id = none
      simp [put, three]
  have forgottenQuiet : ∀ id, forgotten.fleet.grants id = none ∨ forgotten.fleet.grantReplies id ≠ none := by
    intro id
    left
    by_cases three : id = 3
    · subst id
      rfl
    · show put (put (fun _ => none) 3 (some firstGrant)) 3 none id = none
      simp [put, three]
  refine ⟨twoThenTicks (start reserved) (start reserved) (start granted) .daemon .dispatch _ _
      (.native admissionRebootReserved) (.native grantAnswerStep),
    oneThenTicks (start reserved) forgotten .daemon _ drop,
    reachedReserved, rfl, rfl, rfl, rfl, rfl, rfl,
    fairAfterTwo _ _ _ _ _ _ _ _ _ .dispatch grantReply (grantQuiet _ grantedQuiet),
    fairAfterOne _ _ _ _ drop .dispatch grantReply (grantQuiet _ forgottenQuiet),
    rfl, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, ?_⟩
  intro n
  cases n with
  | zero => exact ⟨rfl, unansweredNotAdmitted _ rfl rfl⟩
  | succ k => exact ⟨rfl, unansweredNotAdmitted _ rfl rfl⟩

/-! Decision 4a. The native life of an owed act on issue 0: a person's answer
    (source fact) opens obligation 7; the architect decides it; Dispatch
    commits the decision as a session request for worker attempt 2; the daemon
    writes the intent, sends it and receives the worker's first connection. -/

private def personAsk : PersonAsk := ⟨root, 4, .workDecision 7⟩

private def askIntent : State := withWorld running { running.fleet.engine.world with
  agents := { running.fleet.engine.world.agents with
    personAskIntents := put running.fleet.engine.world.agents.personAskIntents 3 (some personAsk) } }
private def asked : State := withWorld askIntent { askIntent.fleet.engine.world with
  dispatch := { askIntent.fleet.engine.world.dispatch with
    personAsks := put askIntent.fleet.engine.world.dispatch.personAsks 3 (some personAsk) } }
private def answered : State := withWorld asked { asked.fleet.engine.world with
  dispatch := { asked.fleet.engine.world.dispatch with
    personAnswers := put asked.fleet.engine.world.dispatch.personAnswers 3 (some ())
    obligations := put asked.fleet.engine.world.dispatch.obligations 7 (some ⟨root, 0, 1⟩) } }

private theorem authorStep : Step running .agent (.base (.engine (.engine (.authorAsk 3)))) askIntent :=
  liftWorld (.authorAsk _ 3 0 personAsk active rfl rfl rfl rfl) rfl trivial trivial trivial trivial
private theorem commitAskStep : Step askIntent .dispatch (.base (.engine (.engine (.commitAsk 3)))) asked :=
  liftWorld (.commitAsk _ 3 personAsk active rfl rfl rfl rfl) rfl trivial trivial trivial trivial
private theorem answerStep : Step asked .dispatch (.base (.engine (.engine (.answerAsk 3)))) answered :=
  liftWorld (.answerAsk _ 3 7 0 1 personAsk rfl rfl rfl) rfl trivial trivial trivial trivial

private theorem reachedAsked : Reachable asked := .next (.next reachedRunning authorStep) commitAskStep
private theorem reachedAnswered : Reachable answered := .next reachedAsked answerStep

private def decision : AuthoredDecision := ⟨0, 8, root, 0, ⟨0, 1⟩, ⟨1, 2⟩⟩
private def decidedWork : State := withWorld answered { answered.fleet.engine.world with
  agents := { answered.fleet.engine.world.agents with
    decisions := put answered.fleet.engine.world.agents.decisions 7 (some decision) } }

private theorem decideStep : Step answered .agent (.base (.engine (.engine (.workDecided 7)))) decidedWork :=
  liftWorld (.decideWork _ 7 ⟨root, 0, 1⟩ active decision rfl rfl rfl ⟨rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩ rfl)
    rfl trivial trivial trivial trivial

private theorem reachedDecided : Reachable decidedWork := .next reachedAnswered decideStep

private def firstRecord : V3.WorkRecord := put (fun _ => none) ⟨0, 1⟩ (some ⟨1, 2⟩)
private def commitDuty : DispatchDuty := .commit 0 ⟨0, 1⟩

private theorem commitReady : commitDuty.effect.ready decidedWork.fleet.engine.world :=
  ⟨7, ⟨root, 0, 1⟩, active, decision, firstRecord, rfl, rfl, rfl, rfl, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩, rfl, rfl⟩

private def requested : State := { decidedWork with fleet := { decidedWork.fleet with
  workRequests := put decidedWork.fleet.workRequests 5 (some commitDuty) } }
/-- A second, native commit request for the same decision, sent before the
    first is answered; decision 8's control answers it after the write. -/
private def doubled : State := { requested with fleet := { requested.fleet with
  workRequests := put requested.fleet.workRequests 11 (some commitDuty) } }

private theorem enqueueFirstStep : Step decidedWork .daemon (.base (.work (.enqueue 5))) requested :=
  .base decidedWork _ _ _ (.work decidedWork.fleet _ _ _
    (.enqueue decidedWork.fleet.work 5 commitDuty commitReady rfl) trivial) trivial trivial
private theorem enqueueDuplicateStep : Step requested .daemon (.base (.work (.enqueue 11))) doubled :=
  .base requested _ _ _ (.work requested.fleet _ _ _
    (.enqueue requested.fleet.work 11 commitDuty commitReady rfl) trivial) trivial trivial

private def workWorld : World := { doubled.fleet.engine.world with
  dispatch := { doubled.fleet.engine.world.dispatch with
    work := fun i => if i = 0 then firstRecord else doubled.fleet.engine.world.dispatch.work i
    decided := put doubled.fleet.engine.world.dispatch.decided 7 (some decision.work) } }
private def committedState : State := { doubled with fleet := { doubled.fleet with
  engine := { doubled.fleet.engine with world := workWorld }
  workReplies := put doubled.fleet.workReplies 5 (some .committed) } }

private theorem executeStep : Step doubled .dispatch (.base (.work (.answer 5))) committedState :=
  .base doubled _ _ _ (.work doubled.fleet _ _ _ (.execute doubled.fleet.work 5 commitDuty workWorld rfl rfl
    (.commitWork doubled.fleet.work.engine.world 7 decision ⟨root, 0, 1⟩ active firstRecord rfl rfl rfl rfl
      ⟨rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩ rfl rfl)) trivial) trivial trivial

private theorem reachedCommitted : Reachable committedState :=
  .next (.next (.next reachedDecided enqueueFirstStep) enqueueDuplicateStep) executeStep

private def workerClock : StartClock := ⟨root, .worker, 1⟩
private def intentState : State := { withWorld committedState { committedState.fleet.engine.world with
    daemon := { committedState.fleet.engine.world.daemon with
      attempts := put committedState.fleet.engine.world.daemon.attempts 2 (some ⟨root, .worker, .pending⟩) } } with
  starts := put committedState.starts 2 (some workerClock) }

private theorem intentStep : Step committedState .daemon (.worker root 2) intentState :=
  .worker _ root 2 _ (.engine _ _ _ _ (.workerIntent _ root 2 active ⟨0, 1⟩ ⟨1, 2⟩ rfl rfl (Or.inl rfl)
    (List.mem_cons_self ..) rfl rfl rfl rfl) trivial
    ⟨⟨0, rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩⟩) rfl rfl

private theorem reachedIntent : Reachable intentState := .next reachedCommitted intentStep

private def workerSent : State := { withWorld intentState { intentState.fleet.engine.world with
    daemon := { intentState.fleet.engine.world.daemon with
      runtimeOutbox := put intentState.fleet.engine.world.daemon.runtimeOutbox 2 (some root) } } with
  sent := put intentState.sent 2 (some ()) }

private theorem workerSendStep : Step intentState .daemon (.send 2) workerSent :=
  .send _ _ workerClock _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
    (.sendStart _ 2 ⟨root, .worker, .pending⟩ active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)

private def workerRunningFleet : Fleet.State := { workerSent.fleet with engine := { workerSent.fleet.engine with
  world := { workerSent.fleet.engine.world with daemon := { workerSent.fleet.engine.world.daemon with
    attempts := put workerSent.fleet.engine.world.daemon.attempts 2 (some ⟨root, .worker, .running⟩) } } } }
private def workerRunning : State := { workerSent with
  fleet := workerRunningFleet
  results := put workerSent.results 2 (some (.running 0))
  deliveries := fun (key, reader) =>
    if reader = 2 ∧ workerClock.role = .architect ∧ key.parent = workerClock.key ∧
        (workerSent.fleet.engine.owed key).isSome then some () else workerSent.deliveries (key, reader) }

private theorem workerConnectStep : Step workerSent .daemon (.connected 2) workerRunning :=
  Step.connected workerSent 2 workerClock workerRunningFleet ⟨rfl, rfl, rfl⟩ rfl
    (.engine _ _ _ _ (.engine _ _ _ _ (.receiveRunning _ 2 ⟨root, .worker, .pending⟩ active
      rfl rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)

/-- The worker's report names obligation 9 and the work record's request. -/
private def workerReport : AuthoredReport := ⟨root, 2, 9, .workReady, 0, ⟨0, 1⟩, 5⟩
private def reportedState : State := withWorld workerRunning { workerRunning.fleet.engine.world with
  agents := { workerRunning.fleet.engine.world.agents with
    reports := put workerRunning.fleet.engine.world.agents.reports 4 (some workerReport) } }

private theorem authorReportStep :
    Step workerRunning .agent (.base (.engine (.engine (.reportAuthored 4)))) reportedState :=
  liftWorld (.authorReport _ 4 workerReport ⟨_, rfl, rfl, rfl⟩ active rfl rfl rfl rfl rfl)
    rfl trivial trivial trivial trivial

private def deliverDuty : DispatchDuty := .deliver 4
private def delivering : State := { reportedState with fleet := { reportedState.fleet with
  workRequests := put reportedState.fleet.workRequests 6 (some deliverDuty) } }

private theorem deliverEnqueueStep : Step reportedState .daemon (.base (.work (.enqueue 6))) delivering :=
  .base _ _ _ _ (.work _ _ _ _ (.enqueue _ 6 deliverDuty
    ⟨workerReport, active, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩⟩ rfl) trivial) trivial trivial

private theorem reachedDelivering : Reachable delivering :=
  .next (.next (.next (.next reachedIntent workerSendStep) workerConnectStep) authorReportStep) deliverEnqueueStep

/-! Decision 4a, a crash between the source fact and its obligation. -/

private def cutAnswer : State := withDispatch asked { asked.fleet.engine.world.dispatch with
  personAnswers := put asked.fleet.engine.world.dispatch.personAnswers 3 (some ()) }

private theorem answeredAsks : ∀ id, id ≠ 3 → answered.fleet.engine.world.dispatch.personAsks id = none := by
  intro id other
  show put (fun _ => none) 3 (some personAsk) id = none
  simp [put, other]

private theorem cutAsks : ∀ id, id ≠ 3 → cutAnswer.fleet.engine.world.dispatch.personAsks id = none := by
  intro id other
  show put (fun _ => none) 3 (some personAsk) id = none
  simp [put, other]

/-- Both runs handle the person's answer to ask 3 and then restart, under the
    same answer-handler fairness. The original opens obligation 7 in the same
    commit, so the restart keeps it. In the mutant the crash lands between the
    two writes: the answer is recorded and no obligation ever exists, breaking
    (A)'s "each obligation that a recorded source fact opens is opened". -/
theorem answerCommitCrashControl :
    ∃ original : Run .original, ∃ mutant : Run .splitsAnswerCommit,
      Reachable asked ∧ original.state 0 = asked ∧ mutant.state 0 = asked ∧
      original.event 0 = .base (.engine (.engine (.answerAsk 3))) ∧
      mutant.event 0 = .base (.engine (.engine (.answerAsk 3))) ∧
      original.event 1 = .base (.engine (.engine .reboot)) ∧ mutant.event 1 = .base (.engine (.engine .reboot)) ∧
      original.fairFor .dispatch answerHandler ∧ mutant.fairFor .dispatch answerHandler ∧
      (∀ n, 1 ≤ n → (original.state n).fleet.engine.world.dispatch.personAnswers 3 = some () ∧
        (original.state n).fleet.engine.world.dispatch.obligations 7 = some ⟨root, 0, 1⟩) ∧
      ∀ n, 1 ≤ n → (mutant.state n).fleet.engine.world.dispatch.personAnswers 3 = some () ∧
        ∀ ob, (mutant.state n).fleet.engine.world.dispatch.obligations ob = none := by
  have cut : MoveWith .splitsAnswerCommit asked .dispatch (.base (.engine (.engine (.answerAsk 3)))) cutAnswer :=
    .splitsAnswerCommit asked 3 personAsk rfl rfl rfl
  refine ⟨twoThenTicks asked answered answered .dispatch .daemon _ _ (.native answerStep)
      (.native (daemonReboot answered)),
    twoThenTicks asked cutAnswer cutAnswer .dispatch .daemon _ _ cut (.native (daemonReboot cutAnswer)),
    reachedAsked, rfl, rfl, rfl, rfl, rfl, rfl,
    fairAfterTwo _ _ _ _ _ _ _ _ _ .dispatch answerHandler (answerAskQuiet answered answeredAsks rfl),
    fairAfterTwo _ _ _ _ _ _ _ _ _ .dispatch answerHandler (answerAskQuiet cutAnswer cutAsks rfl), ?_, ?_⟩
  · intro n later
    obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
    cases j <;> exact ⟨rfl, rfl⟩
  · intro n later
    obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
    cases j <;> exact ⟨rfl, fun _ => rfl⟩

/-! Decision 4a, a crash between the obligation and the decision. -/

private def lostObligation : State := withDispatch answered { answered.fleet.engine.world.dispatch with
  obligations := put answered.fleet.engine.world.dispatch.obligations 7 none }

/-- At `answered` obligation 7 is open and undecided while the architect runs.
    In the original the crash keeps it and the architect decides it. In the
    mutant the crash loses it: the recorded answer is left with no obligation,
    and no decision on it can ever be authored (the handler is disabled), which
    breaks (A) for that obligation. Both runs satisfy the same fairness of the
    architect's decision handler. -/
theorem openObligationCrashControl :
    ∃ original : Run .original, ∃ mutant : Run .dropsOpenObligation,
      Reachable answered ∧ original.state 0 = answered ∧ mutant.state 0 = answered ∧
      answered.fleet.engine.world.dispatch.obligations 7 = some ⟨root, 0, 1⟩ ∧
      answered.fleet.engine.world.dispatch.decided 7 = none ∧
      original.event 0 = .base (.engine (.engine .reboot)) ∧ mutant.event 0 = .base (.engine (.engine .reboot)) ∧
      original.fairFor .agent (· = .base (.engine (.engine (.workDecided 7)))) ∧
      mutant.fairFor .agent (· = .base (.engine (.engine (.workDecided 7)))) ∧
      (original.state 2).fleet.engine.world.agents.decisions 7 = some decision ∧
      ∀ n, 1 ≤ n → (mutant.state n).fleet.engine.world.dispatch.personAnswers 3 = some () ∧
        (mutant.state n).fleet.engine.world.dispatch.obligations 7 = none ∧
        (mutant.state n).fleet.engine.world.agents.decisions 7 = none := by
  have lose : MoveWith .dropsOpenObligation answered .dispatch (.base (.engine (.engine .reboot))) lostObligation :=
    .dropsOpenObligation answered 7 ⟨root, 0, 1⟩ rfl rfl rfl rfl
  refine ⟨twoThenTicks answered answered decidedWork .daemon .agent _ _ (.native (daemonReboot answered))
      (.native decideStep),
    oneThenTicks answered lostObligation .dispatch _ lose,
    reachedAnswered, rfl, rfl, rfl, rfl, rfl, rfl,
    fairAfterTwo _ _ _ _ _ _ _ _ _ .agent _ (decideQuiet decidedWork 7 (Or.inr (ne_none_of_eq_some
      (show decidedWork.fleet.engine.world.agents.decisions 7 = some decision from rfl)))),
    fairAfterOne _ _ _ _ lose .agent _ (decideQuiet lostObligation 7 (Or.inl rfl)), rfl, ?_⟩
  intro n later
  obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
  exact ⟨rfl, rfl, rfl⟩

/-! Decision 4a, a crash between the decision and the action intent. -/

private def droppedRequest : State := withDispatch committedState { committedState.fleet.engine.world.dispatch with
  work := fun j => if j = 0 then put (committedState.fleet.engine.world.dispatch.work 0) ⟨0, 1⟩ none
    else committedState.fleet.engine.world.dispatch.work j }

private theorem droppedEmpty : ∀ request, droppedRequest.fleet.engine.world.dispatch.work 0 request = none := by
  intro request
  show put firstRecord ⟨0, 1⟩ none request = none
  by_cases same : request = ⟨0, 1⟩
  · simp [put, same]
  · simp [put, firstRecord, same]

/-- At `committedState` the decision on obligation 7 is written: the obligation
    is decided and the work record requests worker attempt 2, which has no
    intent yet. In the original the crash keeps the request and the daemon
    writes the intent. In the mutant the crash loses the request: the
    obligation stays decided and attempt 2 is never started, breaking (A)'s
    "each owed start is made". Both runs satisfy the same fairness of the
    daemon's intent handler. -/
theorem sessionRequestCrashControl :
    ∃ original : Run .original, ∃ mutant : Run .dropsSessionRequest,
      Reachable committedState ∧ original.state 0 = committedState ∧ mutant.state 0 = committedState ∧
      committedState.fleet.engine.world.dispatch.work 0 ⟨0, 1⟩ = some ⟨1, 2⟩ ∧
      committedState.fleet.engine.world.dispatch.decided 7 = some ⟨1, 2⟩ ∧
      committedState.fleet.engine.world.daemon.attempts 2 = none ∧
      original.event 0 = .base (.engine (.engine .reboot)) ∧ mutant.event 0 = .base (.engine (.engine .reboot)) ∧
      original.fairFor .daemon (· = .worker root 2) ∧ mutant.fairFor .daemon (· = .worker root 2) ∧
      (original.state 2).fleet.engine.world.daemon.attempts 2 = some ⟨root, .worker, .pending⟩ ∧
      ∀ n, 1 ≤ n → (mutant.state n).fleet.engine.world.dispatch.decided 7 = some ⟨1, 2⟩ ∧
        (mutant.state n).fleet.engine.world.daemon.attempts 2 = none ∧
        ∀ request, (mutant.state n).fleet.engine.world.dispatch.work 0 request = none := by
  have lose : MoveWith .dropsSessionRequest committedState .daemon (.base (.engine (.engine .reboot)))
      droppedRequest :=
    .dropsSessionRequest committedState 0 ⟨0, 1⟩ ⟨1, 2⟩ rfl rfl rfl
  refine ⟨twoThenTicks committedState committedState intentState .daemon .daemon _ _
      (.native (daemonReboot committedState)) (.native intentStep),
    oneThenTicks committedState droppedRequest .daemon _ lose,
    reachedCommitted, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    fairAfterTwo _ _ _ _ _ _ _ _ _ .daemon _ (workerQuiet intentState root 2 (Or.inl (ne_none_of_eq_some
      (show intentState.starts 2 = some workerClock from rfl)))),
    fairAfterOne _ _ _ _ lose .daemon _ (workerQuiet droppedRequest root 2 (Or.inr droppedEmpty)), rfl, ?_⟩
  intro n later
  obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
  exact ⟨rfl, rfl, droppedEmpty⟩

/-! Decision 4a, a crash between the action intent and its receipt. -/

private def lostClock : State := { intentState with starts := put intentState.starts 2 none }

/-- At `intentState` attempt 2 has its durable intent and no result. In the
    original the crash keeps the intent; the daemon sends it and the worker's
    first connection is the receipt. In the mutant the crash loses the start
    clock: under the same fairness of the attempt's send, receipt, timeout,
    refusal and retirement handlers, and with the clock ticking forever,
    attempt 2 never ends started, failed or ended, breaking (A). -/
theorem startIntentCrashControl :
    ∃ original : Run .original, ∃ mutant : Run .dropsStartClock,
      Reachable intentState ∧ original.state 0 = intentState ∧ mutant.state 0 = intentState ∧
      intentState.pending 2 workerClock ∧
      original.event 0 = .base (.engine (.engine .reboot)) ∧ mutant.event 0 = .base (.engine (.engine .reboot)) ∧
      original.fairFor .daemon (attemptHandler 2) ∧ mutant.fairFor .daemon (attemptHandler 2) ∧
      (original.state 3).results 2 = some (.running 0) ∧
      (∀ n, 1 ≤ n → mutant.event n = .tick) ∧
      ∀ n, 1 ≤ n → (mutant.state n).fleet.engine.world.daemon.attempts 2 = some ⟨root, .worker, .pending⟩ ∧
        (mutant.state n).results 2 = none ∧ (mutant.state n).starts 2 = none := by
  have lose : MoveWith .dropsStartClock intentState .daemon (.base (.engine (.engine .reboot))) lostClock :=
    .dropsStartClock intentState 2 workerClock rfl ⟨rfl, rfl, rfl⟩
  have runningSettled : ∀ ticket, ¬ workerRunning.pending 2 ticket := by
    intro ticket pending
    obtain ⟨_, unanswered, _⟩ := pending
    have impossible : (some (StartResult.running 0) : Option StartResult) = none := unanswered
    cases impossible
  have lostSettled : ∀ ticket, ¬ lostClock.pending 2 ticket := by
    intro ticket pending
    obtain ⟨clock, _, _⟩ := pending
    have impossible : (none : Option StartClock) = some ticket := clock
    cases impossible
  refine ⟨threeThenTicks intentState intentState workerSent workerRunning .daemon .daemon .daemon _ _ _
      (.native (daemonReboot intentState)) (.native workerSendStep) (.native workerConnectStep),
    oneThenTicks intentState lostClock .daemon _ lose,
    reachedIntent, rfl, rfl, ⟨rfl, rfl, rfl⟩, rfl, rfl,
    fairAfterThree _ _ _ _ _ _ _ _ _ _ _ _ _ .daemon _ (attemptQuiet workerRunning 2 runningSettled),
    fairAfterOne _ _ _ _ lose .daemon _ (attemptQuiet lostClock 2 lostSettled), rfl, ?_, ?_⟩
  · intro n later
    obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
    rfl
  · intro n later
    obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
    exact ⟨rfl, rfl, rfl⟩

/-! Decision 4a, a report recorded after its architect ended. -/

private def archGone : State := withWorld delivering { delivering.fleet.engine.world with
  daemon := { delivering.fleet.engine.world.daemon with
    attempts := put delivering.fleet.engine.world.daemon.attempts 8 (some ⟨root, .architect, .ended⟩) } }

private theorem endArchitectStep : Step delivering .daemon (.base (.engine (.engine (.attemptEnded 8)))) archGone :=
  liftWorld (.endAttempt _ 8 ⟨root, .architect, .running⟩ rfl (by decide)) rfl trivial trivial trivial ⟨_, rfl, rfl⟩

private theorem reachedArchGone : Reachable archGone := .next reachedDelivering endArchitectStep

private theorem noArchitectAfterEnd : ∀ a, ¬ archGone.fleet.engine.world.currentArchitect root a := by
  intro a current
  obtain ⟨authority, live⟩ := current
  have same : (8 : Nat) = a := Option.some.inj authority
  subst a
  have h := Option.some.inj
    (show some (⟨root, .architect, .ended⟩ : Attempt) = some ⟨root, .architect, .running⟩ from live)
  cases h

private def archGoneRecorded : State := { archGone with fleet := { archGone.fleet with
  engine := { archGone.fleet.engine with world := { archGone.fleet.engine.world with dispatch :=
    { archGone.fleet.engine.world.dispatch with
      recordedReports := put archGone.fleet.engine.world.dispatch.recordedReports 4 (some workerReport)
      obligations := put archGone.fleet.engine.world.dispatch.obligations 9 (some ⟨root, 0, 1⟩) } } }
  workReplies := put archGone.fleet.workReplies 6 (some .committed) } }

private theorem recordAfterArchitectStep : Step archGone .dispatch (.base (.work (.answer 6))) archGoneRecorded :=
  .base _ _ _ _ (.work _ _ _ _ (.execute _ 6 deliverDuty _ rfl rfl
    (.recordReport _ 4 0 1 workerReport active rfl rfl rfl rfl rfl ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩)) trivial)
    trivial trivial

private theorem reachedArchGoneRecorded : Reachable archGoneRecorded := .next reachedArchGone recordAfterArchitectStep

/-- The architect attempt has ended and no architect is current when Dispatch
    handles the worker's report. The original records it and opens obligation
    9, which an architect start then owes a decision on. The mutant records the
    report and opens no obligation, breaking (A)'s "each obligation that a
    recorded source fact opens is opened". Both runs satisfy the same
    report-handler fairness. -/
theorem reportAfterArchitectEndedControl :
    ∃ original : Run .original, ∃ mutant : Run .obligationNeedsArchitect,
      Reachable archGone ∧ original.state 0 = archGone ∧ mutant.state 0 = archGone ∧
      archGone.fleet.engine.world.daemon.attempts 8 = some ⟨root, .architect, .ended⟩ ∧
      (∀ a, ¬ archGone.fleet.engine.world.currentArchitect root a) ∧
      archGone.fleet.workRequests 6 = some (.deliver 4) ∧ archGone.fleet.workReplies 6 = none ∧
      original.event 0 = .base (.work (.answer 6)) ∧ mutant.event 0 = .base (.work (.answer 6)) ∧
      original.fairFor .dispatch (· = .base (.work (.answer 6))) ∧
      mutant.fairFor .dispatch (· = .base (.work (.answer 6))) ∧
      (∀ n, 1 ≤ n → (original.state n).fleet.engine.world.dispatch.recordedReports 4 = some workerReport ∧
        (original.state n).fleet.engine.world.dispatch.obligations 9 = some ⟨root, 0, 1⟩) ∧
      ∀ n, 1 ≤ n → (mutant.state n).fleet.engine.world.dispatch.recordedReports 4 = some workerReport ∧
        (mutant.state n).fleet.engine.world.dispatch.obligations 9 = none := by
  let bad : State := { archGone with fleet := { archGone.fleet with
    engine := { archGone.fleet.engine with world := { archGone.fleet.engine.world with dispatch :=
      { archGone.fleet.engine.world.dispatch with
        recordedReports := put archGone.fleet.engine.world.dispatch.recordedReports 4 (some workerReport) } } }
    workReplies := put archGone.fleet.workReplies 6 (some .committed) } }
  have drop : MoveWith .obligationNeedsArchitect archGone .dispatch (.base (.work (.answer 6))) bad :=
    .obligationNeedsArchitect archGone 6 4 workerReport active rfl rfl rfl rfl rfl rfl rfl
      ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩ noArchitectAfterEnd
  refine ⟨oneThenTicks archGone archGoneRecorded .dispatch _ (.native recordAfterArchitectStep),
    oneThenTicks archGone bad .dispatch _ drop,
    reachedArchGone, rfl, rfl, rfl, noArchitectAfterEnd, rfl, rfl, rfl, rfl,
    fairAfterOne _ _ _ _ _ .dispatch _ (workQuiet archGoneRecorded 6 (ne_none_of_eq_some
      (show archGoneRecorded.fleet.workReplies 6 = some .committed from rfl))),
    fairAfterOne _ _ _ _ drop .dispatch _ (workQuiet bad 6 (ne_none_of_eq_some
      (show bad.fleet.workReplies 6 = some .committed from rfl))), ?_, ?_⟩
  · intro n later
    obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
    exact ⟨rfl, rfl⟩
  · intro n later
    obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
    exact ⟨rfl, rfl⟩

/-! Decision 8, a decision applied twice after its write. -/

private def replayedDuplicate : State := { archGoneRecorded with fleet := { archGoneRecorded.fleet with
  workReplies := put archGoneRecorded.fleet.workReplies 11 (some .committed) } }

private theorem replayDuplicateStep :
    Step archGoneRecorded .dispatch (.base (.work (.answer 11))) replayedDuplicate :=
  .base _ _ _ _ (.work _ _ _ _ (.replay _ 11 commitDuty rfl rfl ⟨_, rfl⟩) trivial) trivial trivial

/-- Request 11 is a duplicate commit request for the decision on obligation 7,
    whose write is already committed; worker 2's report has since opened
    obligation 9. The original answers the duplicate from the existing record
    and changes nothing, so obligation 9 stays open for the architect's own
    decision. The mutant applies the old decision again and marks obligation 9
    decided, with no decision authored for it: the act that obligation owes is
    never made and its own decision can never commit, breaking (A). Both runs
    satisfy the same fairness of the duplicate's handler. -/
theorem decisionAppliedTwiceControl :
    ∃ original : Run .original, ∃ mutant : Run .reappliesDecision,
      Reachable archGoneRecorded ∧ original.state 0 = archGoneRecorded ∧ mutant.state 0 = archGoneRecorded ∧
      archGoneRecorded.fleet.engine.world.dispatch.decided 7 = some ⟨1, 2⟩ ∧
      archGoneRecorded.fleet.engine.world.dispatch.obligations 9 = some ⟨root, 0, 1⟩ ∧
      archGoneRecorded.fleet.engine.world.dispatch.decided 9 = none ∧
      archGoneRecorded.fleet.engine.world.agents.decisions 9 = none ∧
      archGoneRecorded.fleet.workRequests 11 = some (.commit 0 ⟨0, 1⟩) ∧
      archGoneRecorded.fleet.workReplies 11 = none ∧
      original.event 0 = .base (.work (.answer 11)) ∧ mutant.event 0 = .base (.work (.answer 11)) ∧
      original.fairFor .dispatch (· = .base (.work (.answer 11))) ∧
      mutant.fairFor .dispatch (· = .base (.work (.answer 11))) ∧
      (∀ n, 1 ≤ n → (original.state n).fleet.engine.world.dispatch.decided 9 = none ∧
        (original.state n).fleet.engine.world.dispatch.obligations 9 = some ⟨root, 0, 1⟩) ∧
      ∀ n, 1 ≤ n → (mutant.state n).fleet.engine.world.dispatch.decided 9 = some ⟨1, 2⟩ ∧
        (mutant.state n).fleet.engine.world.agents.decisions 9 = none := by
  let bad : State := { archGoneRecorded with fleet := { archGoneRecorded.fleet with
    engine := { archGoneRecorded.fleet.engine with world := { archGoneRecorded.fleet.engine.world with dispatch :=
      { archGoneRecorded.fleet.engine.world.dispatch with
        decided := put archGoneRecorded.fleet.engine.world.dispatch.decided 9 (some decision.work) } } }
    workReplies := put archGoneRecorded.fleet.workReplies 11 (some .committed) } }
  have reapply : MoveWith .reappliesDecision archGoneRecorded .dispatch (.base (.work (.answer 11))) bad :=
    .reappliesDecision archGoneRecorded 11 7 9 0 ⟨0, 1⟩ decision ⟨root, 0, 1⟩ rfl rfl rfl rfl rfl rfl rfl rfl rfl
  refine ⟨oneThenTicks archGoneRecorded replayedDuplicate .dispatch _ (.native replayDuplicateStep),
    oneThenTicks archGoneRecorded bad .dispatch _ reapply,
    reachedArchGoneRecorded, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    fairAfterOne _ _ _ _ _ .dispatch _ (workQuiet replayedDuplicate 11 (ne_none_of_eq_some
      (show replayedDuplicate.fleet.workReplies 11 = some .committed from rfl))),
    fairAfterOne _ _ _ _ reapply .dispatch _ (workQuiet bad 11 (ne_none_of_eq_some
      (show bad.fleet.workReplies 11 = some .committed from rfl))), ?_, ?_⟩
  · intro n later
    obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
    exact ⟨rfl, rfl⟩
  · intro n later
    obtain ⟨j, rfl⟩ : ∃ j, n = j + 1 := ⟨n - 1, by omega⟩
    exact ⟨rfl, rfl⟩

/-! Decision 8, a late report from an older attempt credited, and its native
    counterpart, a late report that the current architect approves. -/

private def workerGone : State := withWorld delivering { delivering.fleet.engine.world with
  daemon := { delivering.fleet.engine.world.daemon with
    attempts := put delivering.fleet.engine.world.daemon.attempts 2 (some ⟨root, .worker, .ended⟩) } }

private theorem endWorkerStep : Step delivering .daemon (.base (.engine (.engine (.attemptEnded 2)))) workerGone :=
  liftWorld (.endAttempt _ 2 ⟨root, .worker, .running⟩ rfl (by decide)) rfl trivial trivial trivial ⟨_, rfl, rfl⟩

private theorem reachedWorkerGone : Reachable workerGone := .next reachedDelivering endWorkerStep

private theorem lateNotReady : ¬ (EngineDuty.deliverReport 4).ready workerGone.fleet.engine.world := by
  rintro ⟨r, x, authored, _, _, _, _, _, _, _, _, live | late⟩
  · have same : workerReport = r := Option.some.inj authored
    subst r
    have h := Option.some.inj
      (show some (⟨root, .worker, .ended⟩ : Attempt) = some ⟨root, .worker, .running⟩ from live)
    cases h
  · cases late

private theorem lateNotCompleted : ¬ (EngineDuty.deliverReport 4).completed workerGone.fleet.engine.world := by
  rintro ⟨_, _, recorded, _⟩
  cases recorded

private def lateRefused : State := { workerGone with fleet := { workerGone.fleet with
  workReplies := put workerGone.fleet.workReplies 6 (some .preconditionFailed) } }

private theorem refuseLateStep : Step workerGone .dispatch (.base (.work (.answer 6))) lateRefused :=
  .base workerGone _ _ _ (.work workerGone.fleet _ _ _
    (.refuse workerGone.fleet.work 6 deliverDuty rfl rfl lateNotReady lateNotCompleted) trivial) trivial trivial

private theorem lateOnlyRefused {t : State}
    (move : MoveWith .original workerGone .dispatch (.base (.work (.answer 6))) t) :
    t.fleet.workReplies 6 = some .preconditionFailed :=
  deliverRefusedWhenUnready (report := 4) (Fleet.stepProjectsWork (projectsFleet (originalStep move))) rfl
    lateNotReady lateNotCompleted

private def lateApproved : State := withWorld workerGone { workerGone.fleet.engine.world with
  dispatch := { workerGone.fleet.engine.world.dispatch with
    acceptedLate := put workerGone.fleet.engine.world.dispatch.acceptedLate 4 (some workerReport) } }

private theorem approveStep :
    Step workerGone .dispatch (.base (.engine (.engine (.lateReportApproved 4)))) lateApproved :=
  liftWorld (.approveLateReport _ 4 0 8 workerReport active rfl rfl rfl rfl rfl ⟨rfl, rfl⟩)
    rfl trivial trivial trivial trivial

private def lateCredited : State := { lateApproved with fleet := { lateApproved.fleet with
  engine := { lateApproved.fleet.engine with world := { lateApproved.fleet.engine.world with dispatch :=
    { lateApproved.fleet.engine.world.dispatch with
      recordedReports := put lateApproved.fleet.engine.world.dispatch.recordedReports 4 (some workerReport)
      obligations := put lateApproved.fleet.engine.world.dispatch.obligations 9 (some ⟨root, 0, 1⟩) } } }
  workReplies := put lateApproved.fleet.workReplies 6 (some .committed) } }

private theorem approvedRecordStep : Step lateApproved .dispatch (.base (.work (.answer 6))) lateCredited :=
  .base _ _ _ _ (.work _ _ _ _ (.execute _ 6 deliverDuty _ rfl rfl
    (.recordReport _ 4 0 1 workerReport active rfl rfl rfl rfl rfl ⟨rfl, rfl, rfl, rfl, Or.inr rfl⟩)) trivial)
    trivial trivial

/-- Worker attempt 2 authored report 4 while running and has since ended; the
    record holds no late-report approval. Every original answer to the
    delivery request is a refusal, and the report is credited only after the
    current architect approves it as late. The mutant credits it at once: the
    request commits although its contract refuses it (not ready, not already
    done), breaking (A)'s "commits or gets the refusal its request contract
    allows", and the stale report opens obligation 9 as the current one. -/
theorem lateReportCreditControl :
    Reachable workerGone ∧
      workerGone.fleet.workRequests 6 = some (.deliver 4) ∧ workerGone.fleet.workReplies 6 = none ∧
      workerGone.fleet.engine.world.daemon.attempts 2 = some ⟨root, .worker, .ended⟩ ∧
      workerGone.fleet.engine.world.dispatch.acceptedLate 4 = none ∧
      ¬ (EngineDuty.deliverReport 4).ready workerGone.fleet.engine.world ∧
      ¬ (EngineDuty.deliverReport 4).completed workerGone.fleet.engine.world ∧
      (∀ t, MoveWith .original workerGone .dispatch (.base (.work (.answer 6))) t →
        t.fleet.workReplies 6 = some .preconditionFailed) ∧
      MoveWith .original workerGone .dispatch (.base (.work (.answer 6))) lateRefused ∧
      lateRefused.fleet.engine.world.dispatch.recordedReports 4 = none ∧
      MoveWith .original workerGone .dispatch (.base (.engine (.engine (.lateReportApproved 4)))) lateApproved ∧
      MoveWith .original lateApproved .dispatch (.base (.work (.answer 6))) lateCredited ∧
      lateApproved.fleet.engine.world.dispatch.acceptedLate 4 = some workerReport ∧
      lateCredited.fleet.engine.world.dispatch.recordedReports 4 = some workerReport ∧
      lateCredited.fleet.workReplies 6 = some .committed ∧
      ∃ t, MoveWith .creditsLateReport workerGone .dispatch (.base (.work (.answer 6))) t ∧
        t.fleet.workReplies 6 = some .committed ∧
        t.fleet.engine.world.dispatch.recordedReports 4 = some workerReport ∧
        t.fleet.engine.world.dispatch.obligations 9 = some ⟨root, 0, 1⟩ :=
  ⟨reachedWorkerGone, rfl, rfl, rfl, rfl, lateNotReady, lateNotCompleted, fun _ move => lateOnlyRefused move,
    .native refuseLateStep, rfl, .native approveStep, .native approvedRecordStep, rfl, rfl, rfl,
    _, .creditsLateReport workerGone 6 4 0 1 workerReport active rfl rfl rfl rfl rfl rfl rfl rfl rfl rfl rfl rfl,
    rfl, rfl, rfl⟩

end Engine.V7.TimedFleet.DurableControls
