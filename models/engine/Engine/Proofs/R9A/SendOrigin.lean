import Engine.Proofs.R9A.StartOrigin

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def SentFrame (s t : TimedFleet.State) (label : Option TimedFleet.Event) : Prop :=
  ∀ id, t.sent id = s.sent id ∨
    ∃ ticket, label = some (.send id) ∧ s.starts id = some ticket ∧
      t.sent id = some () ∧ t.fleet.engine.world.daemon.runtimeOutbox id = some ticket.key

private theorem sameSent {s t : TimedFleet.State} {label} (same : t.sent = s.sent) : SentFrame s t label :=
  fun id => Or.inl (congrFun same id)
private theorem sendWritesOutbox {s t : World} {id : SessionId} {ticket : StartClock}
    (step : Move s .daemon (.sendStart id) t)
    (pending : s.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :
    t.daemon.runtimeOutbox id = some ticket.key := by
  cases step
  expose_names
  have exactAttempt := Option.some.inj (intent.symm.trans pending)
  subst_vars
  simp [put]

private theorem fleetSendWritesOutbox {s t : Fleet.State} {id} {ticket : StartClock}
    (step : Fleet.Step s .daemon (.engine (.engine (.sendStart id))) t)
    (pending : s.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :
    t.engine.world.daemon.runtimeOutbox id = some ticket.key := by
  cases step
  cases ‹Engine.V7.Step _ _ (.engine (.sendStart id)) _›
  exact sendWritesOutbox (by assumption) pending

private theorem timedSent {s t : TimedFleet.State} {p event} (step : TimedFleet.Step s p event t) :
    SentFrame s t (some event) := by
  cases step <;> try exact sameSent rfl
  case base =>
    apply sameSent
    unfold TimedFleet.State.afterBase
    split <;> rfl
  case send =>
    expose_names
    intro j
    by_cases equal : j = id
    · subst j
      exact Or.inr ⟨ticket, rfl, pending.1, by simp [put], fleetSendWritesOutbox move pending.2.2⟩
    · exact Or.inl (by simp [put, equal])

private theorem finalizationKeepsSent {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : next.sent = f.sent := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> rfl
  · unfold NativeFinalization.recordFleet
    split <;> rfl

private theorem observationKeepsSent {s t : TimedFleet.State} {event}
    (step : AdmissionControls.DispatchObservation s event t) : t.sent = s.sent := by
  cases step <;> rfl

private theorem nativeSent {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    SentFrame s.fleet t.fleet (timedEvent e) := by
  cases move <;> try exact sameSent rfl
  case fleet => exact timedSent (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedSent (by assumption)
    | exact sameSent (observationKeepsSent (by assumption))
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact sameSent rfl
    | exact timedSent (by assumption)
    | contradiction
    | skip
    case retire =>
      intro id
      rcases timedSent (‹TimedFleet.Step _ _ (.base (.engine (.engine (.attemptEnded _)))) _›) id with same | new
      · exact Or.inl same
      · obtain ⟨_, impossible, _⟩ := new
        cases impossible
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with next | ⟨_, observation⟩
    · exact timedSent next
    · exact sameSent (observationKeepsSent observation)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact sameSent rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact sameSent rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact sameSent rfl
    | contradiction
    | (expose_names; cases successor <;> exact sameSent rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact sameSent rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    apply sameSent
    cases ‹NativeDuties.Duty› <;> rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact sameSent (finalizationKeepsSent accepted)
    · exact sameSent rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact sameSent rfl
    case delivery => contradiction
    case finalized =>
      have frame := finalizationKeepsSent (‹NativeFinalization.Step _ _ _ _ _ _›)
      exact sameSent frame
  case finalization => exact sameSent (finalizationKeepsSent (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedSent (Audit.originalStep (by assumption))
    · exact sameSent rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem sentFrameAt (r : Runner Original) (n : Nat) :
    SentFrame (timed (r.state n)) (timed (r.state (n + 1))) (timedEvent (r.event n)) := by
  have step := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at step
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := step.1
    rw [original] at move
    exact nativeSent move
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    exact sameSent (congrArg (fun s : RuleRunner.State => s.fleet.sent) same)

private theorem sendOrigin (r : Runner Original) (boot : Boots r) (n id : Nat)
    (sent : (timed (r.state n)).sent id = some ()) :
    ∃ send < n, ∃ ticket, (timed (r.state send)).starts id = some ticket ∧ StartSent r send id ticket.key := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.sent id = some () at sent
    rw [empty] at sent
    cases sent
  | succ n earlier =>
    rcases sentFrameAt r n id with same | ⟨ticket, label, start, sent, outbox⟩
    · obtain ⟨send, before, ticket, stored, history⟩ := earlier (same.symm.trans sent)
      exact ⟨send, Nat.lt_succ_of_lt before, ticket, stored, history⟩
    · exact ⟨n, Nat.lt_succ_self n, ticket, start, label, sent, outbox⟩

/-- A recorded sent bit comes from an actual earlier send of the same ticket,
with the matching runtime outbox write, not from an admission grant. -/
theorem startSendOrigin (r : Runner Original) (boot : Boots r) (n id : Nat) (ticket : StartClock)
    (sent : (timed (r.state n)).sent id = some ()) (known : (timed (r.state n)).starts id = some ticket) :
    ∃ send < n, (timed (r.state send)).starts id = some ticket ∧ StartSent r send id ticket.key := by
  obtain ⟨send, before, old, stored, history⟩ := sendOrigin r boot n id sent
  have current := startTicketPersists r send id old stored n (Nat.le_of_lt before)
  have equal := Option.some.inj (current.symm.trans known)
  subst old
  exact ⟨send, before, stored, history⟩

/-- A never-written attempt ID has not been submitted to the runtime. -/
theorem unusedTicketNeverSent (r : Runner Original) (boot : Boots r) (n id : Nat)
    (unused : (timed (r.state n)).starts id = none) : (timed (r.state n)).sent id = none := by
  cases sent : (timed (r.state n)).sent id with
  | none => rfl
  | some emitted =>
    cases emitted
    obtain ⟨m, earlier, ticket, written, _⟩ := sendOrigin r boot n id sent
    have present := startTicketPersists r m id ticket written n (Nat.le_of_lt earlier)
    cases unused.symm.trans present

/-- Once the runtime outbox send is recorded, the same attempt's sent bit
cannot be cleared by failure, release, or replay. -/
theorem sentBitPersists (r : Runner Original) (n id : Nat) (sent : (timed (r.state n)).sent id = some ()) :
    ∀ m ≥ n, (timed (r.state m)).sent id = some () := by
  have preserve (offset : Nat) : (timed (r.state (n + offset))).sent id = some () := by
    induction offset with
    | zero => exact sent
    | succ d prior =>
      rcases sentFrameAt r (n + d) id with same | ⟨_, _, _, actual, _⟩
      · exact same.trans prior
      · exact actual
  intro m after
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le after
  exact preserve offset

private theorem sendEstablishesMode {s t : RuleRunner.State} {p event id}
    (step : RuleRunner.Step Original s p event t) (seen : timedEvent event = some (.send id)) :
    t.keepsMode t.fleet := by
  cases step <;> try contradiction
  case fleet =>
    cases Option.some.inj seen
    exact (by assumption : s.keepsModeAt (.fleet (.send id)) _)
  case admission => assumption
  case parent => assumption
  case gap =>
    cases ‹GapControls.Event› <;> try contradiction
    cases Option.some.inj seen
    exact (by assumption : s.keepsModeAt (.gap (.fleet (.send id))) _)
  case acceptReady => cases seen
  case recoverReady => cases seen
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases seen
  case duties =>
    cases ‹NativeDuties.Event› <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

/-- An actual runtime send establishes attached-mode agreement, and later
composed edges preserve it without relying on another send. -/
theorem sentKeepsMode (r : Runner Original) (boot : Boots r) (n id : Nat)
    (sent : (timed (r.state n)).sent id = some ()) : (r.state n).keepsMode (timed (r.state n)) := by
  obtain ⟨m, earlier, _, _, sentAt⟩ := sendOrigin r boot n id sent
  have seen := sentAt.1
  have edge := r.nativeStepAt m (r.event m) rfl (by
    intro action bad
    change timedEvent (r.event m) = some (.send id) at seen
    rw [bad] at seen
    cases seen)
  have original : r.policy m = Original := by simp [Runner.policy]
  rw [original] at edge
  have established := sendEstablishesMode edge seen
  obtain ⟨offset, eq⟩ := Nat.exists_eq_add_of_le (show m + 1 ≤ n by omega)
  have stays (d : Nat) : (r.state (m + 1 + d)).keepsMode (timed (r.state (m + 1 + d))) := by
    induction d with
    | zero => exact established
    | succ d prior =>
      change (r.state (m + 1 + d + 1)).keepsMode (timed (r.state (m + 1 + d + 1)))
      cases tag : r.senderEvent (m + 1 + d) with
      | some action => rwa [((r.senderMoveAt (m + 1 + d) action).mp tag).2.1]
      | none =>
        have valid := r.valid (m + 1 + d)
        rw [tag] at valid
        exact (RuleRunner.Step.preservesModeAttachment valid.1).2 prior
  exact eq.symm ▸ stays offset

#print axioms sentKeepsMode
#print axioms unusedTicketNeverSent
#print axioms sentBitPersists
#print axioms startSendOrigin

end Engine.V7.Contracts.Proofs.R9A
