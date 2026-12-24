import Engine.Proofs.R9A.StableWorker
import Engine.Proofs.R9A.AdmittedSlotFrame
import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.R9A.NativeLeaseFrame
import Engine.Proofs.R9A.NativeStampFrame
import Engine.Proofs.R9A.WorkerClaimFrame
import Engine.Proofs.R9ARecovery.ActionHistory

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem nativeArchitectHasUnclaimedId {s t : RuleRunner.State} {p e key id limits}
    (configured : s.native.limits = some limits) (move : RuleRunner.Step Original s p e t)
    (label : timedEvent e = some (.start key id)) : (world s).workerIdUnclaimed id := by
  have unclaimed {next} (permits : Original.permitsNativeFleet s (.start key id) next) :
      (world s).workerIdUnclaimed id := by
    have gates : Original.allowsNormal s.native ∧ Original.permitsCompetingStart s ∧ Original.permitsEpoch s.fleet key ∧
        (RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∨ Original.authorsForeignStart = true) ∧
        (world s).workerIdUnclaimed id := by
      simpa only [RuleRunner.Rules.permitsNativeFleet, configured] using permits
    exact gates.2.2.2.2
  rcases architectStartRoute label with rfl | rfl
  · cases move <;> first | exact unclaimed (by assumption) | cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  · cases move
    case gap =>
      obtain ⟨next, gate⟩ : ∃ next, Original.permitsNativeGap s (.fleet (.start key id)) next := ⟨_, by assumption⟩
      exact unclaimed (by simpa only [RuleRunner.Rules.permitsNativeGap, configured] using gate)

private theorem architectLabelHasUnclaimedId (r : Runner Original) (n : Nat) {key : EscalationKey} {id : SessionId}
    {limits : Limits} (cfg : (r.state n).native.limits = some limits) (label : Seen r n (.start key id)) :
    (world (r.state n)).workerIdUnclaimed id := by
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro action no
    change timedEvent (r.event n) = _ at label
    rw [no] at label
    cases label)
  have plain : r.policy n = Original := by simp [Runner.policy]
  rw [plain] at step
  exact nativeArchitectHasUnclaimedId cfg step label

private theorem occupiedClaimHasWorkerStart (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) {n m id : Nat} {key : EscalationKey}
    {request : V3.RequestKey} {work : V3.WorkRequest}
    (claimed : (world (r.state n)).dispatch.work key.issue request = some work)
    (scope : request.runEpoch = key.epoch) (exactId : work.worker = id)
    (vacant : (world (r.state n)).daemon.attempts id = none)
    (occupied : ∃ attempt, (world (r.state m)).daemon.attempts id = some attempt) :
    ∃ j ≥ n, ∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r (project r input) j id ticket := by
  obtain ⟨a, known⟩ := occupied
  obtain ⟨ticket, stored, _, _⟩ := attemptTicketMatches r boot m id a known
  obtain ⟨j, _, written⟩ := startTicketOrigin r boot m id ticket stored
  have after : n ≤ j := by
    apply Classical.byContradiction
    intro before
    have prior : j + 1 ≤ n := by omega
    have still := startTicketPersists r (j + 1) id ticket written.2.1 n prior
    obtain ⟨old, there, _⟩ := storedStartHasExactAttempt r boot n id ticket still
    cases vacant.symm.trans there
  have binding := committedWorkerClaimPersists r n key.issue request work claimed j after
  rcases startWrittenHasLabel r j id ticket written with architect | worker
  · have noClaim := architectLabelHasUnclaimedId r j ((r.configurationIsImmutable j).trans cfg) architect
    exact (noClaim key.issue request work binding exactId).elim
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
    exact ⟨j, after, ticket, same, role, submitted⟩

/-- Same worker and same durable committed request, not merely some work
on the issue. The exact worker ID remains available until it is either
used by that worker, or the clause's authorized clearance occurs. -/
theorem workerOwedProgressOrPause (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits) :
    ∀ n key id, WorkerOwed (r.state n) key id →
      JointLaunchAvailability r (project r input) (.worker key id) → ∃ m ≥ n,
      (∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r (project r input) m id ticket) ∨
      IssueReplaced r m key ∨ (project r input).cancelledStart m id ∨ PausedFrom r m (WorkerOwed · key id) ∨
      (∃ x y, (world (r.state n)).dispatch.issues key.issue = some x ∧
        (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch) := by
  intro n key id owed joint
  apply Classical.byContradiction
  intro no
  obtain ⟨current, admitted, vacant, authority, stamped⟩ := owed
  obtain ⟨request, work, claimed, scope, exactId, initialRow, decisionId, d, initialRead, signed,
    dKey, dEpoch, dReq, dWork, decided, effect, receipt⟩ := stamped
  have notReplaced (m : Nat) (later : n ≤ m) : ¬ IssueReplaced r m key :=
    fun replaced => no ⟨m, later, Or.inr (Or.inl replaced)⟩
  have sameMode (m : Nat) (later : n ≤ m) (row : Issue) (found : (world (r.state m)).dispatch.issues key.issue = some row) :
      row.modeEpoch = initialRow.modeEpoch := by
    apply Classical.byContradiction
    intro changed
    exact no ⟨m, later, Or.inr (Or.inr (Or.inr (Or.inr ⟨initialRow, row, initialRead, found, Ne.symm changed⟩)))⟩
  have currentAt := noReplacementKeepsCurrent r n key current notReplaced
  have authorityAt := stableModeEpochKeepsNativeOwnership r cfg n key initialRow authority currentAt sameMode
  have slots (m : Nat) (later : n ≤ m) : (fleet (r.state m)).hasAdmittedSlot key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction d with
    | zero => exact admitted
    | succ d old => exact currentAdmittedSlotPersists r boot (n + d) key (currentAt _ (by omega)) old
  have vacancy (m : Nat) (later : n ≤ m) : (world (r.state m)).daemon.attempts id = none := by
    cases actual : (world (r.state m)).daemon.attempts id with
    | none => rfl
    | some attempt =>
      obtain ⟨j, after, submission⟩ := occupiedClaimHasWorkerStart r input boot cfg claimed scope exactId vacant ⟨attempt, actual⟩
      exact (no ⟨j, after, Or.inl submission⟩).elim
  have durable := Proofs.R9ARecovery.authoredDecidedPersists r decisionId n d signed (dWork.symm ▸ decided)
  obtain ⟨m, later, submitted⟩ := stableWorkerSubmits r input boot service cfg n id key joint (by
    intro m later
    obtain ⟨row, read, _, _⟩ := currentAt m later
    have mode := sameMode m later row read
    have rows := nativeAddressPersists r n m key.issue (.workDecision, decisionId) later (by intro _ wrong; cases wrong)
    obtain ⟨authored, settled⟩ := durable m later
    have stillWork := committedWorkerClaimPersists r n key.issue request work claimed m later
    have stamped : RuleRunner.currentWorkerAuthorization (r.state m).native.drain (timed (r.state m)) key id := by
      refine ⟨request, work, stillWork, scope, exactId, row, decisionId, d, read, authored, dKey, dEpoch.trans mode.symm,
        dReq, dWork, dWork ▸ settled, ?_, ?_⟩
      · simpa only [mode] using rows.1 _ effect
      · simpa only [mode] using rows.2.1 _ _ effect receipt
    exact ⟨currentAt m later, slots m later, vacancy m later, authorityAt m later, stamped⟩)
  exact no ⟨m, later, Or.inl submitted⟩

theorem workerStartProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits) :
    ∀ n key id, WorkerOwed (r.state n) key id → (fleet (r.state n)).startsOpen →
      JointLaunchAvailability r (project r input) (.worker key id) → ∃ m ≥ n,
      (∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r (project r input) m id ticket) ∨
      IssueReplaced r m key ∨ (project r input).cancelledStart m id ∨ PausedFrom r m (WorkerOwed · key id) ∨
      (∃ x y, (world (r.state n)).dispatch.issues key.issue = some x ∧
        (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch) :=
  fun n key id owed _ joint => workerOwedProgressOrPause r input boot service cfg n key id owed joint

#print axioms workerOwedProgressOrPause
#print axioms workerStartProgress

end Engine.V7.Contracts.Proofs.R9A
