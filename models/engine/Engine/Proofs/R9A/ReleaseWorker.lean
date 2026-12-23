import Engine.Proofs.R9A.DelayedReleaseSample
import Engine.Proofs.R9A.ReleaseOrdering
import Engine.Proofs.R9A.StartProgressWorker

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def WorkerCleared (r : Runner Original) (b : Boundary) (begin : Nat) (key : EscalationKey)
    (id m : Nat) : Prop :=
  (IssueReplaced r m key ∨ ∃ x y, (world (r.state begin)).dispatch.issues key.issue = some x ∧
    (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch) ∨ b.cancelledStart m id

private def WorkerAuthored (r : Runner Original) (b : Boundary) (key : EscalationKey) (id m : Nat) : Prop :=
  ∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r b m id ticket

private theorem nativeArchitectUsesUnclaimedId {s t : RuleRunner.State} {p e key id limits}
    (cfg : s.native.limits = some limits) (move : RuleRunner.Step Original s p e t)
    (seen : timedEvent e = some (.start key id)) : (world s).workerIdUnclaimed id := by
  have unclaimed {next} (permits : Original.permitsNativeFleet s (.start key id) next) :
      (world s).workerIdUnclaimed id := by
    have allowed : Original.allowsNormal s.native ∧ Original.permitsCompetingStart s ∧
        Original.permitsEpoch s.fleet key ∧
        (RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∨
          Original.authorsForeignStart = true) ∧ (world s).workerIdUnclaimed id := by
      simpa only [RuleRunner.Rules.permitsNativeFleet, cfg] using permits
    exact allowed.2.2.2.2
  rcases architectStartRoute seen with rfl | rfl
  · cases move <;> first | exact unclaimed (by assumption) | cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  · cases move
    case gap =>
      obtain ⟨next, gate⟩ : ∃ next, Original.permitsNativeGap s (.fleet (.start key id)) next := ⟨_, by assumption⟩
      exact unclaimed (by simpa only [RuleRunner.Rules.permitsNativeGap, cfg] using gate)

private theorem workerClaimHasNoArchitectSource (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (key : EscalationKey)
    (seen : Seen r n (.start key id)) : (world (r.state n)).workerIdUnclaimed id := by
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro action wrong
    change timedEvent (r.event n) = _ at seen
    rw [wrong] at seen
    cases seen)
  exact nativeArchitectUsesUnclaimedId ((r.configurationIsImmutable n).trans cfg)
    (by simpa only [Runner.policy, ite_self] using step) seen

private theorem claimedWorkerAuthoredInInterval (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) {begin m id : Nat} {key : EscalationKey}
    {request : V3.RequestKey} {work : V3.WorkRequest}
    (claim : (world (r.state begin)).dispatch.work key.issue request = some work)
    (scope : request.runEpoch = key.epoch) (exactId : work.worker = id)
    (vacant : (world (r.state begin)).daemon.attempts id = none)
    (occupied : ∃ a, (world (r.state m)).daemon.attempts id = some a) :
    ∃ j, begin ≤ j ∧ j < m ∧ WorkerAuthored r (project r input) key id j := by
  obtain ⟨a, found⟩ := occupied
  obtain ⟨ticket, stored, _, _⟩ := attemptTicketMatches r boot m id a found
  obtain ⟨j, earlier, written⟩ := startTicketOrigin r boot m id ticket stored
  have later : begin ≤ j := by
    apply Nat.le_of_not_gt
    intro old
    obtain ⟨_, known, _⟩ := storedStartHasExactAttempt r boot begin id ticket
      (startTicketPersists r (j+1) id ticket written.2.1 begin old)
    cases vacant.symm.trans known
  have binding := committedWorkerClaimPersists r begin key.issue request work claim j later
  rcases startWrittenHasLabel r j id ticket written with architect | worker
  · exact (workerClaimHasNoArchitectSource r cfg j id ticket.key architect key.issue request work binding exactId).elim
  · have real := workerLabelWritesExactTicket r j id ticket.key worker
    have role := congrArg StartClock.role (startWrittenUnique r j j id ticket _ written real).2
    have submitted := writtenStartWasSubmitted r (project r input) limits cfg j id ticket written
    have authorized := submitted.2.resolve_left (by intro wrong; cases wrong.1.symm.trans role)
    obtain ⟨other, item, recorded, within, chosen, _⟩ := authorized.2.2.2
    obtain ⟨issue, sameRequest⟩ := acceptedWorkerClaimUnique r boot j ticket.key.issue other item key.issue request work
      recorded binding (chosen.trans exactId.symm)
    have epoch : ticket.key.epoch = key.epoch := within.symm.trans (by rw [sameRequest]; exact scope)
    have same : ticket.key = key := by
      calc
        ticket.key = ⟨ticket.key.issue, ticket.key.epoch⟩ := rfl
        _ = ⟨key.issue, key.epoch⟩ := by rw [issue, epoch]
        _ = key := rfl
    exact ⟨j, later, earlier, ticket, same, role, submitted⟩

private theorem workerOwedUntilFirstExit (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (begin finish : Nat) (key : EscalationKey)
    (id : Nat) (owed : WorkerOwed (r.state begin) key id)
    (unresolved : ∀ k, begin ≤ k → k < finish →
      ¬ (WorkerCleared r (project r input) begin key id k ∨ WorkerAuthored r (project r input) key id k)) :
    ∀ k, begin ≤ k → k < finish → WorkerOwed (r.state k) key id := by
  obtain ⟨initialCurrent, admitted, vacant, authority, stamped⟩ := owed
  obtain ⟨request, work, claimed, scope, exactId, initialRow, decisionId, decision, initialRead, signed,
    dKey, dEpoch, dReq, dWork, decided, effect, receipt⟩ := stamped
  have current (k : Nat) (first : begin ≤ k) (before : k < finish) : (timed (r.state k)).current key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le first
    clear first
    induction d with
    | zero => exact initialCurrent
    | succ d prior =>
      exact (currentOrIssueReplacement r (begin+d) key (prior (by omega))).resolve_right
        (fun replaced => unresolved (begin+d+1) (by omega) before (Or.inl (Or.inl (Or.inl replaced))))
  have slots (k : Nat) (first : begin ≤ k) (before : k < finish) : (fleet (r.state k)).hasAdmittedSlot key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le first
    clear first
    induction d with
    | zero => exact admitted
    | succ d prior =>
      exact currentAdmittedSlotPersists r boot (begin+d) key
        (current _ (by omega) (by omega)) (prior (by omega))
  have sameMode (k : Nat) (first : begin ≤ k) (before : k < finish) (row : Issue)
      (read : (world (r.state k)).dispatch.issues key.issue = some row) : row.modeEpoch = initialRow.modeEpoch := by
    apply Classical.byContradiction
    intro changed
    exact unresolved k first before (Or.inl (Or.inl (Or.inr ⟨initialRow, row, initialRead, read, Ne.symm changed⟩)))
  have vacancy (k : Nat) (first : begin ≤ k) (before : k < finish) : (world (r.state k)).daemon.attempts id = none := by
    cases found : (world (r.state k)).daemon.attempts id with
    | none => rfl
    | some a =>
      obtain ⟨j, later, earlier, authored⟩ := claimedWorkerAuthoredInInterval r input boot cfg claimed scope exactId vacant ⟨a, found⟩
      exact (unresolved j later (Nat.lt_trans earlier before) (Or.inr authored)).elim
  intro k first before
  have owns := boundedModeEpochKeepsNativeOwnership r cfg begin k key initialRow.modeEpoch authority
    (fun j lower upper => current j lower (Nat.lt_of_le_of_lt upper before))
    (fun j lower upper row read => sameMode j lower (Nat.lt_of_le_of_lt upper before) row read) k first (Nat.le_refl _)
  obtain ⟨row, read, _, _⟩ := current k first before
  have mode := sameMode k first before row read
  have rows := nativeAddressPersists r begin k key.issue (.workDecision, decisionId) first (by intro _ wrong; cases wrong)
  obtain ⟨authored, settled⟩ := Proofs.R9ARecovery.authoredDecidedPersists r decisionId begin decision signed
    (dWork.symm ▸ decided) k first
  have binding := committedWorkerClaimPersists r begin key.issue request work claimed k first
  refine ⟨current k first before, slots k first before, vacancy k first before, owns,
    request, work, binding, scope, exactId, row, decisionId, decision, read, authored, dKey,
    dEpoch.trans mode.symm, dReq, dWork, dWork ▸ settled, ?_, ?_⟩
  · simpa only [mode] using rows.1 _ effect
  · simpa only [mode] using rows.2.1 _ _ effect receipt

/-- The same reserved worker is actually authored, or cleared, while its
original ready interval still holds. -/
theorem workerClearsOrAuthorsInReleaseGap (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (begin episode : Nat) (key : EscalationKey) (id : Nat) (positive : 0 < episode)
    (ready : (fleet (r.state begin)).release = .ready episode) (owed : WorkerOwed (r.state begin) key id)
    (joint : JointLaunchAvailability r (project r input) (.worker key id)) :
    ∃ m ≥ begin, (∀ k, begin ≤ k → k ≤ m → (fleet (r.state k)).release = .ready episode) ∧
      (WorkerCleared r (project r input) begin key id m ∨ WorkerAuthored r (project r input) key id m) := by
  obtain ⟨bound, later, selected⟩ := workerStartProgress r input boot service cfg begin key id owed ⟨episode, ready⟩ joint
  have actual : WorkerCleared r (project r input) begin key id bound ∨ WorkerAuthored r (project r input) key id bound := by
    rcases selected with authored | replaced | cancelled | paused | changed
    · exact Or.inr authored
    · exact Or.inl (Or.inl (Or.inl replaced))
    · exact Or.inl (Or.inr cancelled)
    · exact (serviceExcludesPermanentPause r boot service cfg bound (WorkerOwed · key id) paused).elim
    · exact Or.inl (Or.inl (Or.inr changed))
  obtain ⟨m, since, exits, earlier⟩ := firstAtOrAfter
    (p := fun k => WorkerCleared r (project r input) begin key id k ∨ WorkerAuthored r (project r input) key id k)
    begin bound ⟨bound, later, Nat.le_refl _, actual⟩
  refine ⟨m, since, ?_, exits⟩
  have still := workerOwedUntilFirstExit r input boot cfg begin m key id owed earlier
  exact owedStartHoldsReleaseInterval r begin m episode positive ready
    (fun k lo hi => ⟨bootKeepsReleaseDrainPolicy r boot k, workerOwesReleaseStart (still k lo hi)⟩)

#print axioms workerClearsOrAuthorsInReleaseGap

end Engine.V7.Contracts.Proofs.R9A
