import Engine.Proofs.R9ARecovery.ActionHistory
import Engine.Proofs.R9ARecovery.DecisionEffect
import Engine.Proofs.R9.OutboxFrames

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def RetainsEnvelopes (s t : World) : Prop :=
  ∀ id envelope, s.dispatch.workRejections id = some envelope → t.dispatch.workRejections id = some envelope

private def RetainsReplies (s t : TimedFleet.State) : Prop :=
  ∀ id reply, s.fleet.workReplies id = some reply →
    t.fleet.workReplies id = some reply ∧ t.refusalDuties (.work id) = s.refusalDuties (.work id)

private def WorkBirth (s t : TimedFleet.State) : Prop :=
  ∀ id duty, s.fleet.workRequests id = none → t.fleet.workRequests id = some duty →
    s.fleet.workReplies id = none ∧ t.fleet.workReplies id = none ∧ duty.effect.ready (NativeDrain.world s)

private def RejectionBirth (s t : TimedFleet.State) : Prop :=
  ∀ id envelope, (NativeDrain.world s).dispatch.workRejections id = none →
    (NativeDrain.world t).dispatch.workRejections id = some envelope →
    s.fleet.workRequests envelope.transport = some (.commit id envelope.decision) ∨
      ((NativeDrain.world t).agents.decisions id = some envelope.decision ∧
        t.fleet.workReplies envelope.transport = some .preconditionFailed ∧
        ∃ next, t.refusalDuties (.work envelope.transport) = some next ∧ next.key = envelope.decision.key)

private structure RefusalFrame (s t : TimedFleet.State) : Prop where
  envelopes : RetainsEnvelopes (NativeDrain.world s) (NativeDrain.world t)
  replies : RetainsReplies s t
  birth : WorkBirth s t
  rejection : RejectionBirth s t

private theorem unchangedWorkRefusals {s t : TimedFleet.State}
    (envelopes : (NativeDrain.world t).dispatch.workRejections = (NativeDrain.world s).dispatch.workRejections := by rfl)
    (replies : t.fleet.workReplies = s.fleet.workReplies := by rfl)
    (duties : t.refusalDuties = s.refusalDuties := by rfl)
    (requests : t.fleet.workRequests = s.fleet.workRequests := by rfl) : RefusalFrame s t :=
  ⟨fun id _ known => (congrFun envelopes id).trans known,
    (fun id _ known => ⟨(congrFun replies id).trans known, congrFun duties (.work id)⟩),
    (fun id _ absent wrote => by rw [(congrFun requests id).trans absent] at wrote; cases wrote),
    fun id _ absent wrote => by rw [(congrFun envelopes id).trans absent] at wrote; cases wrote⟩

private theorem keepInsert {α : Type} {table : Table Nat α} {i j : Nat} {old new : α}
    (fresh : table i = none) (known : table j = some old) : put table i (some new) j = some old := by
  by_cases same : j = i
  · subst j
    rw [fresh] at known
    cases known
  · simpa only [put, ite_eq_right same] using known

private theorem coreKeepsEnvelopes {s t : World} {p e} (move : Move s p e t) : RetainsEnvelopes s t := by
  cases move <;> exact fun _ _ saved => saved

private theorem engineKeepsEnvelopes {s t : V7.State} {p e} (move : V7.Step s p e t) : RetainsEnvelopes s.world t.world := by
  cases move <;> first | exact (fun _ _ saved => saved) | exact coreKeepsEnvelopes (by assumption)

private theorem workKeepsRejection {s t : WorkState} {p e} (move : WorkStep s p e t)
    (allowed : Fleet.allowWork e) : RetainsEnvelopes s.engine.world t.engine.world := by
  cases move <;> try exact fun _ _ saved => saved
  case engine => exact allowed.elim
  case external => exact allowed.elim
  case execute => exact coreKeepsEnvelopes (by assumption)
  case refuse =>
    expose_names
    intro asked envelope saved
    cases duty with
    | deliver id => exact saved
    | commit id decision =>
      simp only [WorkState.refuse]
      split
      · rename_i guard
        exact keepInsert guard.2 saved
      · exact saved
  case rejectDecision =>
    expose_names
    intro asked envelope saved
    exact keepInsert invalid.2.2.2.1 saved

private theorem fleetKeepsEnvelopes {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    RetainsEnvelopes s.engine.world t.engine.world := by
  cases move <;> try exact fun _ _ saved => saved
  case engine => exact engineKeepsEnvelopes (by assumption)
  case work => exact workKeepsRejection (by assumption) (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact fun _ _ saved => saved
    case accept => exact coreKeepsEnvelopes (TerminalCommit.worldMove (by assumption))
    all_goals exact (show False from by assumption).elim
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact fun _ _ saved => saved
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact fun _ _ saved => saved
      split <;> try exact fun _ _ saved => saved
      split <;> exact fun _ _ saved => saved
    case worldEvent => exact coreKeepsEnvelopes (by assumption)
    all_goals exact (show False from by assumption).elim
private theorem coreEnvelopesEqual {s t : World} {p e} (move : Move s p e t) :
    t.dispatch.workRejections = s.dispatch.workRejections := by
  cases move <;> rfl


private theorem rejectionFromWorkStep {s t : WorkState} {p e} (move : WorkStep s p e t)
    (allowed : Fleet.allowWork e) (query : Nat) (envelope : WorkRejection)
    (absent : s.engine.world.dispatch.workRejections query = none)
    (wrote : t.engine.world.dispatch.workRejections query = some envelope) :
    s.requests envelope.transport = some (.commit query envelope.decision) ∨
      e = .rejectDecision query envelope.transport := by
  cases move <;> try solve | rw [absent] at wrote; cases wrote
  case engine => exact allowed.elim
  case external => exact allowed.elim
  case execute =>
    change _ = _ at wrote
    rw [coreEnvelopesEqual (by assumption), absent] at wrote
    cases wrote
  case refuse =>
    expose_names
    cases duty with
    | deliver report => change s.engine.world.dispatch.workRejections query = _ at wrote; rw [absent] at wrote; cases wrote
    | commit decisionId decision =>
      simp only [WorkState.refuse] at wrote
      split at wrote
      · by_cases same : query = decisionId
        · subst query
          have exactEnvelope : (⟨id, decision⟩ : WorkRejection) = envelope := Option.some.inj (by simpa [put] using wrote)
          subst envelope
          exact Or.inl sent
        · rw [put, ite_eq_right same, absent] at wrote
          cases wrote
      · rw [absent] at wrote
        cases wrote
  case rejectDecision =>
    expose_names
    by_cases same : query = obligation
    · subst query
      have exactEnvelope : (⟨transport, d⟩ : WorkRejection) = envelope := Option.some.inj (by
        simpa [WorkState.rejectDecision, put] using wrote)
      subst envelope
      exact Or.inr rfl
    · simp [WorkState.rejectDecision, put, same, absent] at wrote

private theorem fleetRejectionBirth {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (query : Nat) (envelope : WorkRejection) (absent : s.engine.world.dispatch.workRejections query = none)
    (wrote : t.engine.world.dispatch.workRejections query = some envelope) :
    s.workRequests envelope.transport = some (.commit query envelope.decision) ∨
      e = .work (.rejectDecision query envelope.transport) := by
  have noChange : (t.engine.world.dispatch.workRejections query = s.engine.world.dispatch.workRejections query) → False :=
    fun eq => by rw [eq, absent] at wrote; cases wrote
  cases move <;> try exact (noChange rfl).elim
  case engine =>
    cases ‹V7.Step _ _ _ _› <;> try exact (noChange rfl).elim
    cases ‹Move _ _ _ _› <;> exact (noChange rfl).elim
  case work =>
    rcases rejectionFromWorkStep (by assumption) (by assumption) query envelope absent wrote with sent | direct
    · exact Or.inl sent
    · exact Or.inr (congrArg Fleet.Action.work direct)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact (noChange rfl).elim
    case accept => cases ‹TerminalCommit _ _ _› <;> exact (noChange rfl).elim
    all_goals exact (show False from by assumption).elim
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact (noChange rfl).elim
    case answer =>
      apply False.elim
      apply noChange
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try rfl
      split <;> try rfl
      split <;> rfl
    all_goals exact (show False from by assumption).elim

private theorem timedRejectionBirth {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    RejectionBirth s t := by
  intro id envelope absent wrote
  rcases fleetRejectionBirth (TimedFleet.projectsFleet move) id envelope absent wrote with sent | direct
  · exact Or.inl sent
  · have label : e = .base (.work (.rejectDecision id envelope.transport)) := by
      cases e <;> first | exact congrArg TimedFleet.Event.base direct | cases direct
    subst e
    obtain ⟨d, _, author, exactEnvelope, _, reply, duty⟩ := timedReject move
    have exactDecision : d = envelope.decision := congrArg WorkRejection.decision (Option.some.inj (exactEnvelope.symm.trans wrote))
    subst d
    exact Or.inr ⟨author, reply, _, duty, rfl⟩

private theorem workBirthFromEnqueue {s t : WorkState} {p e} (move : WorkStep s p e t) (query : Nat) (duty : DispatchDuty)
    (absent : s.requests query = none) (wrote : t.requests query = some duty) :
    s.replies query = none ∧ t.replies query = none ∧ duty.effect.ready s.engine.world := by
  cases move <;> try solve | rw [absent] at wrote; cases wrote
  case enqueue =>
    expose_names
    by_cases same : query = id
    · subst query
      have exactDuty : duty_1 = duty := Option.some.inj (by simpa [put] using wrote)
      subst duty_1
      exact ⟨unanswered, unanswered, ready⟩
    · change put _ id (some duty_1) query = some duty at wrote
      rw [put, ite_eq_right same, absent] at wrote
      cases wrote

  case refuse | rejectDecision =>
    change s.requests query = some duty at wrote
    rw [absent] at wrote
    cases wrote

private theorem workReplyOnce {s t : WorkState} {p e} (move : WorkStep s p e t) (id : Nat) (reply : WorkReply)
    (saved : s.replies id = some reply) : t.replies id = some reply := by
  cases move <;> first | exact saved | exact keepInsert (by assumption) saved

private theorem workHandlerRequiresPending {s t : WorkState} {p e} (move : WorkStep s p e t) (id : Nat)
    (label : e = .answer id ∨ ∃ owed, e = .rejectDecision owed id) : s.replies id = none := by
  rcases label with rfl | ⟨owed, rfl⟩ <;> cases move <;> assumption

private theorem mappedRefusalAddress {α : Type} {source : Option α} {address : RefusalAddress} {read : α → EscalationKey}
    {id : Nat} {key : EscalationKey}
    (recorded : source.map (fun value => (address, read value)) = some (.work id, key)) : address = .work id := by
  cases source with
  | none => cases recorded
  | some value => exact congrArg Prod.fst (Option.some.inj recorded)

private theorem workRefusalHasHandler (action : Fleet.Action) (after : Fleet.State) (id : Nat) (key : EscalationKey)
    (picked : newRefusal action after = some (.work id, key)) :
    ∃ e, action = .work e ∧ (e = .answer id ∨ ∃ owed, e = .rejectDecision owed id) := by
  cases action <;> simp only [newRefusal] at picked <;> try contradiction
  case terminal e =>
    cases e <;> simp only [] at picked <;> try contradiction
    split at picked <;> try contradiction
    have impossible := mappedRefusalAddress picked
    cases impossible
  case work e =>
    cases e <;> simp only [] at picked <;> try contradiction
    case answer transport =>
      split at picked <;> try contradiction
      have same : transport = id := RefusalAddress.work.inj (mappedRefusalAddress picked)
      subst transport
      exact ⟨_, rfl, Or.inl rfl⟩
    case rejectDecision owed transport =>
      split at picked <;> try contradiction
      have same : transport = id := RefusalAddress.work.inj (mappedRefusalAddress picked)
      subst transport
      exact ⟨_, rfl, Or.inr ⟨owed, rfl⟩⟩

private theorem refusalClockUnchanged {s : TimedFleet.State} {next : Fleet.State} {p event}
    (move : Fleet.Step s.fleet p event next) (id : Nat) (reply : WorkReply)
    (saved : s.fleet.workReplies id = some reply) :
    (s.afterBase event next).refusalDuties (.work id) = s.refusalDuties (.work id) := by
  rw [TimedFleet.State.afterBase]
  split
  · rename_i address key selected
    by_cases same : address = .work id
    · subst address
      obtain ⟨e, rfl, label⟩ := workRefusalHasHandler event next id key selected
      have pending := workHandlerRequiresPending (Fleet.stepProjectsWork move) id label
      change s.fleet.workReplies id = none at pending
      rw [saved] at pending
      cases pending
    · have other : (.work id : RefusalAddress) ≠ address := Ne.symm same
      simp [put, other]
  · rfl

private theorem timedKeepsRefusals {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    RefusalFrame s t := by
  have work := Fleet.stepProjectsWork (TimedFleet.projectsFleet move)
  refine ⟨fleetKeepsEnvelopes (TimedFleet.projectsFleet move), ?_,
    (fun id duty old wrote => workBirthFromEnqueue work id duty old wrote), timedRejectionBirth move⟩
  intro id reply saved
  refine ⟨workReplyOnce work id reply saved, ?_⟩
  cases move <;> try rfl
  exact refusalClockUnchanged (by assumption) id reply saved

private theorem observationKeepsRefusals {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) : RefusalFrame s t := by
  cases move <;> exact unchangedWorkRefusals

private theorem finalKeepsRefusals {flag s t f g p e} (move : NativeFinalization.StepWith flag s f p e t g) :
    RefusalFrame f g := by
  cases move <;> try exact unchangedWorkRefusals
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact unchangedWorkRefusals
  · unfold NativeFinalization.recordFleet
    split <;> exact unchangedWorkRefusals

private theorem dutyKeepsRefusals {s t f g z z' p e} (move : NativeDuties.Step s f z p e t g z') :
    RefusalFrame f g := by
  cases move <;> try exact unchangedWorkRefusals
  case delivery => cases ‹NativeDuties.Duty› <;> exact unchangedWorkRefusals
  case finalized =>
    have frame := finalKeepsRefusals (‹NativeFinalization.Step _ _ _ _ _ _›)
    exact ⟨frame.envelopes, frame.replies, frame.birth, frame.rejection⟩

private theorem readyKeepsRefusals {s : TimedFleet.State} {t : World} {id ticket}
    (move : Move (NativeDrain.world s) .daemon (.receiveRunning id) t) :
    RefusalFrame s (NativeTiming.acceptReady s id ticket t) := by
  cases move
  unfold NativeTiming.acceptReady
  split <;> exact unchangedWorkRefusals

private theorem runnerKeepsRefusals {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    RefusalFrame s.fleet t.fleet := by
  cases move <;> try exact unchangedWorkRefusals
  case fleet => exact timedKeepsRefusals (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedKeepsRefusals (by assumption)
    | exact observationKeepsRefusals (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact unchangedWorkRefusals | exact timedKeepsRefusals (by assumption) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedKeepsRefusals actual
    · exact observationKeepsRefusals observed
  case acceptReady => exact readyKeepsRefusals (by assumption)
  case recoverReady => exact readyKeepsRefusals (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact unchangedWorkRefusals
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact unchangedWorkRefusals
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact unchangedWorkRefusals
    | exact timedKeepsRefusals (by assumption)
    | (cases ‹Option Nat› <;> exact unchangedWorkRefusals)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first | exact unchangedWorkRefusals | exact dutyKeepsRefusals (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalKeepsRefusals actual
    · rw [same]; exact unchangedWorkRefusals
  case duties => exact dutyKeepsRefusals (by assumption)
  case finalization => exact finalKeepsRefusals (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsRefusals (Audit.originalStep (by assumption))
    · exact unchangedWorkRefusals
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem refusalFrameAt (r : Runner Original) (n : Nat) : RefusalFrame (timed (r.state n)) (timed (r.state (n+1))) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact unchangedWorkRefusals
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact runnerKeepsRefusals (by simpa [Runner.policy] using valid.1)

/-- A saved authored-decision refusal is tied to either the exact sender
request or the exact direct-rejection envelope, and retains its own duty. -/
def AuthoredDecisionRefused (s : RuleRunner.State) (id : Nat) (d : AuthoredDecision) : Prop :=
  (world s).agents.decisions id = some d ∧
  ∃ transport, ((fleet s).workRequests transport = some (.commit id d) ∨
    (world s).dispatch.workRejections id = some ⟨transport, d⟩) ∧
    (fleet s).workReplies transport = some .preconditionFailed ∧
    ∃ next, (timed s).refusalDuties (.work transport) = some next ∧ next.key = d.key

/-- Historical refusal remains a valid outcome when the recovery query
starts later. A later event cannot reuse the reply ID or reset its clock. -/
theorem authoredDecisionRefusalPersists (r : Runner Original) (n m id : Nat) (d : AuthoredDecision)
    (later : n ≤ m) (refused : AuthoredDecisionRefused (r.state n) id d) : AuthoredDecisionRefused (r.state m) id d := by
  obtain ⟨authored, transport, identity, reply, duty, recorded, scope⟩ := refused
  have exactIdentity : (fleet (r.state m)).workRequests transport = some (.commit id d) ∨
      (world (r.state m)).dispatch.workRejections id = some ⟨transport, d⟩ := by
    rcases identity with submitted | envelope
    · exact Or.inl ((R9.canonicalRequestsPersist r n).2 transport (.commit id d) submitted m later)
    · apply Or.inr
      obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
      clear later
      induction k with
      | zero => exact envelope
      | succ k previous => exact (refusalFrameAt r (n+k)).envelopes id ⟨transport, d⟩ previous
  have kept : (fleet (r.state m)).workReplies transport = some .preconditionFailed ∧
      (timed (r.state m)).refusalDuties (.work transport) = some duty := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later exactIdentity
    induction k with
    | zero => exact ⟨reply, recorded⟩
    | succ k previous =>
      obtain ⟨saved, clock⟩ := (refusalFrameAt r (n+k)).replies transport .preconditionFailed previous.1
      exact ⟨saved, clock.trans previous.2⟩
  exact ⟨authoredDecisionPersists r n m id later d authored, transport, exactIdentity, kept.1, duty, kept.2, scope⟩

#print axioms authoredDecisionRefusalPersists

/-- A stored sender request was born with no reply and was ready for its
exact durable payload at that cut. Subsequent refusals do not obscure birth. -/
theorem storedWorkRequestHasPendingBirth (r : Runner Original) (boot : Boots r) (n id : Nat)
    (duty : DispatchDuty) (request : (fleet (r.state n)).workRequests id = some duty) :
    ∃ birth < n, (fleet (r.state birth)).workRequests id = none ∧
      (fleet (r.state (birth+1))).workRequests id = some duty ∧
      (fleet (r.state (birth+1))).workReplies id = none ∧ duty.effect.ready (world (r.state birth)) := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, empty⟩ := boot.1
    change (r.state 0).fleet.fleet.workRequests id = some duty at request
    rw [empty] at request
    cases request
  | succ n previous =>
    cases before : (fleet (r.state n)).workRequests id with
    | none =>
      obtain ⟨_, pending, ready⟩ := (refusalFrameAt r n).birth id duty before request
      exact ⟨n, Nat.lt_succ_self n, before, request, pending, ready⟩
    | some other =>
      have kept := (R9.canonicalRequestsPersist r n).2 id other before (n+1) (by omega)
      have same := Option.some.inj (kept.symm.trans request)
      subst other
      obtain ⟨birth, earlier, absent, wrote, waiting, ready⟩ := previous before
      exact ⟨birth, Nat.lt_trans earlier (Nat.lt_succ_self n), absent, wrote, waiting, ready⟩

#print axioms storedWorkRequestHasPendingBirth

/-- A saved rejection envelope either has its own still-retained sender
request, or the exact direct handler already wrote its reply and duty. -/
theorem storedRejectionHasExactOutcome (r : Runner Original) (boot : Boots r) (n id : Nat) (d : AuthoredDecision)
    (transport : Nat)
    (stored : (world (r.state n)).dispatch.workRejections id = some ⟨transport, d⟩) :
    (fleet (r.state n)).workRequests transport = some (.commit id d) ∨ AuthoredDecisionRefused (r.state n) id d := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, empty⟩ := boot.1
    change (r.state 0).fleet.fleet.engine.world.dispatch.workRejections id = _ at stored
    rw [empty] at stored
    cases stored
  | succ n previous =>
    cases before : (world (r.state n)).dispatch.workRejections id with
    | none =>
      rcases (refusalFrameAt r n).rejection id ⟨transport, d⟩ before stored with sent | ⟨authored, reply, next, recorded, key⟩
      · exact Or.inl ((R9.canonicalRequestsPersist r n).2 transport (.commit id d) sent (n+1) (by omega))
      · exact Or.inr ⟨authored, transport, Or.inr stored, reply, next, recorded, key⟩
    | some other =>
      have kept := (refusalFrameAt r n).envelopes id other before
      have same := Option.some.inj (kept.symm.trans stored)
      subst other
      rcases previous before with sent | refused
      · exact Or.inl ((R9.canonicalRequestsPersist r n).2 transport (.commit id d) sent (n+1) (by omega))
      · exact Or.inr (authoredDecisionRefusalPersists r n (n+1) id d (by omega) refused)

#print axioms storedRejectionHasExactOutcome

end Engine.V7.Contracts.Proofs.R9ARecovery
