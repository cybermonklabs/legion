import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9A.WorkerClaimFrame
import Engine.Proofs.R9ARecovery.WorkerOutcome

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem architectLabelRoute {e : RuleRunner.Event} {key : EscalationKey} {id : Nat}
    (seen : timedEvent e = some (.start key id)) :
    e = .fleet (.start key id) ∨ e = .gap (.fleet (.start key id)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun e => RuleRunner.Event.gap (.fleet e)) (Option.some.inj seen))
  case acceptReady => cases seen
  case recoverReady => cases seen
  case dutyInput duty _ => cases duty <;> cases seen
  case duties e =>
    cases e <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem architectLabelOwner {s t : RuleRunner.State} {p key id}
    (move : RuleRunner.Step Original s p (.fleet (.start key id)) t ∨
      RuleRunner.Step Original s p (.gap (.fleet (.start key id))) t) : p = .daemon := by
  have fromTimed {before after : TimedFleet.State} (step : TimedFleet.Step before p (.start key id) after) : p = .daemon := by
    cases step
    rfl
  rcases move with native | tracked
  · cases native with
    | fleet => exact fromTimed (Audit.originalStep (by assumption))
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact fromTimed actual
      | observed actual => cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
      · exact fromTimed actual
      · cases observed
  · cases tracked
    cases ‹GapControls.Step _ _ _ _ _›
    exact fromTimed (by assumption)

private theorem architectEventCannotUseClaim (r : Runner Original) (n id : Nat) (key : EscalationKey)
    {limits : Limits} (configured : (r.state n).native.limits = some limits)
    (seen : Seen r n (.start key id)) : (world (r.state n)).workerIdUnclaimed id := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  rcases architectLabelRoute seen with native | tracked
  · have move := r.nativeStepAt n _ native (by intro _ impossible; cases impossible)
    rw [policy] at move
    rw [architectLabelOwner (Or.inl move)] at move
    exact RuleRunner.Step.architectStartHasUnclaimedId configured (Or.inl move)
  · have move := r.nativeStepAt n _ tracked (by intro _ impossible; cases impossible)
    rw [policy] at move
    rw [architectLabelOwner (Or.inr move)] at move
    exact RuleRunner.Step.architectStartHasUnclaimedId configured (Or.inr move)

/-- After a claim with no ticket, only allocation for that exact request
can create its ticket. An architect or another request cannot use the ID. -/
theorem claimedWorkerTicketHasExactAllocation (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits) (origin m issue : Nat)
    (request : V3.RequestKey) (work : V3.WorkRequest) (ticket : StartClock)
    (claimed : (world (r.state origin)).dispatch.work issue request = some work)
    (fresh : (timed (r.state origin)).starts work.worker = none)
    (stored : (timed (r.state m)).starts work.worker = some ticket) :
    ∃ launch, origin ≤ launch ∧ launch < m ∧ ticket.key = ⟨issue, request.runEpoch⟩ ∧ ticket.role = .worker ∧
      Seen r launch (.worker ticket.key work.worker) ∧ SubmittedStart r (project r input) launch work.worker ticket ∧
      ∃ row, (world (r.state (launch+1))).daemon.workerTickets work.worker =
        some ⟨ticket.key, request, work, work.worker, row.modeEpoch⟩ ∧
        (world (r.state launch)).dispatch.issues issue = some row := by
  obtain ⟨launch, earlier, written⟩ := R9A.startTicketOrigin r boot m work.worker ticket stored
  have later : origin ≤ launch := Classical.byContradiction fun tooEarly => by
    have impossible := R9A.startTicketPersists r (launch+1) work.worker ticket written.2.1 origin (by omega)
    rw [fresh] at impossible
    cases impossible
  have still := R9A.committedWorkerClaimPersists r origin issue request work claimed launch later
  rcases R9A.startWrittenHasLabel r launch work.worker ticket written with architect | selected
  · have safe := architectEventCannotUseClaim r launch work.worker ticket.key
      ((r.configurationIsImmutable launch).trans configured) architect
    exact (safe issue request work still rfl).elim
  · obtain ⟨row, other, actual, known, registered, sameEpoch, sameId, captured⟩ :=
      workerAllocationWritesExactTurn r launch work.worker ticket.key selected
    obtain ⟨sameIssue, exactRequest⟩ := R9A.acceptedWorkerClaimUnique r boot launch issue request work
      ticket.key.issue other actual still registered sameId.symm
    subst other
    rw [← sameIssue] at registered known
    have sameWork := Option.some.inj (still.symm.trans registered)
    subst actual
    have key : ticket.key = ⟨issue, request.runEpoch⟩ := by
      cases ticket with
      | mk actual role due =>
        cases actual with
        | mk object run =>
          change issue = object at sameIssue
          change request.runEpoch = run at sameEpoch
          cases sameIssue
          cases sameEpoch
          rfl
    have actualTicket := R9A.workerLabelWritesExactTicket r launch work.worker ticket.key selected
    have role : ticket.role = .worker := congrArg StartClock.role (Option.some.inj (written.2.1.symm.trans actualTicket.2.1))
    exact ⟨launch, later, earlier, key, role, selected, R9A.writtenStartWasSubmitted r (project r input) limits
      configured launch work.worker ticket written, row, captured, known⟩

/-- The actual frozen reservation cannot acquire a ticket or an attempt
while this issue is still in the same drain. -/
theorem undischargedWorkerClaimStaysUnallocatedInDrain (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits) (origin m issue : Nat)
    (request : V3.RequestKey) (work : V3.WorkRequest)
    (claimed : (world (r.state origin)).dispatch.work issue request = some work)
    (fresh : (timed (r.state origin)).starts work.worker = none)
    (draining : ∀ j, origin ≤ j → j < m → ∃ old target, IssueDrainPhase (r.state j) issue old target) :
    (timed (r.state m)).starts work.worker = none ∧ (world (r.state m)).daemon.attempts work.worker = none := by
  have vacant : (timed (r.state m)).starts work.worker = none := by
    cases found : (timed (r.state m)).starts work.worker with
    | none => rfl
    | some ticket =>
      obtain ⟨launch, later, before, scope, role, _, submitted, _⟩ :=
        claimedWorkerTicketHasExactAllocation r input boot limits configured origin m issue request work ticket claimed fresh found
      rcases submitted.2 with architect | ⟨_, _, owns, _⟩
      · have impossible := architect.1.symm.trans role
        cases impossible
      · obtain ⟨_, _, _, _, active, _⟩ := owns
        obtain ⟨old, target, phase⟩ := draining launch later before
        rw [scope] at active
        change ((r.state launch).native.drain.ledger (timed (r.state launch)) issue).phase = .active .a2 at active
        rw [phase] at active
        cases active
  refine ⟨vacant, ?_⟩
  cases found : (world (r.state m)).daemon.attempts work.worker with
  | none => rfl
  | some actual =>
    obtain ⟨ticket, stored, _⟩ := R9A.attemptTicketMatches r boot m work.worker actual found
    rw [vacant] at stored
    cases stored

#print axioms claimedWorkerTicketHasExactAllocation
#print axioms undischargedWorkerClaimStaysUnallocatedInDrain

end Engine.V7.Contracts.Proofs.R9ARecovery
