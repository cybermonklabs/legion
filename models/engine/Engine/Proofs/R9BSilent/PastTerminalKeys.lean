import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def AgedRow (row : Issue) : Prop :=
  (∀ key, row.closed = some key → key.epoch < row.row.basis.epoch) ∧
  (∀ receipt, row.stopped = some receipt → receipt.stopped.epoch < row.row.basis.epoch)

private def AgedRows (rows : Table IssueId Issue) : Prop :=
  ∀ i row, rows i = some row → AgedRow row

private theorem putAgedRow {rows : Table IssueId Issue} {addr : IssueId} {new : Issue}
    (prior : AgedRows rows) (valid : AgedRow new) : AgedRows (put rows addr (some new)) := by
  intro i row found
  by_cases same : i = addr
  · subst i
    have matchesRow : new = row := Option.some.inj (by simpa [put] using found)
    subst row
    exact valid
  · exact prior i row (by simpa [put, same] using found)

private theorem preserveAgedRow {rows : Table IssueId Issue} {addr : IssueId} {old new : Issue}
    (prior : AgedRows rows) (stored : rows addr = some old)
    (closed : new.closed = old.closed) (stopped : new.stopped = old.stopped)
    (epoch : old.row.basis.epoch ≤ new.row.basis.epoch) : AgedRows (put rows addr (some new)) := by
  have aged := prior addr old stored
  exact putAgedRow prior ⟨fun key found => Nat.lt_of_lt_of_le (aged.1 key (closed.symm.trans found)) epoch,
    fun receipt found => Nat.lt_of_lt_of_le (aged.2 receipt (stopped.symm.trans found)) epoch⟩

private theorem agedAfterStop (row : Issue) (addr : IssueId) (actor : StopActor) (prior : AgedRow row) :
    AgedRow (row.withStop (row.key addr) actor) := by
  constructor
  · intro key stored
    exact Nat.lt_trans (prior.1 key stored) (Nat.lt_succ_self _)
  · intro receipt stored
    change some (⟨row.key addr, actor, (row.key addr).epoch+1⟩ : StopReceipt) = some receipt at stored
    have exactReceipt := Option.some.inj stored
    subst receipt
    exact Nat.lt_succ_self _

private theorem stopFamilyAged (s : World) (key : EscalationKey) (row : Issue) (actor : StopActor)
    (dom : s.dispatch.issues key.issue = some row) (names : key = row.key key.issue)
    (prior : AgedRows s.dispatch.issues) : AgedRows (s.stopFamily key row actor).dispatch.issues := by
  intro i after seen
  by_cases same : i = key.issue
  · subst i
    have exactRow : row.withStop key actor = after := Option.some.inj (by simpa [World.stopFamily, put] using seen)
    subst after
    have valid := agedAfterStop row key.issue actor (prior key.issue row dom)
    rwa [← names] at valid
  · simp only [World.stopFamily, put, ite_eq_right same] at seen
    split at seen
    · cases found : s.dispatch.issues i with
      | none => rw [found] at seen; cases seen
      | some child =>
        rw [found] at seen
        simp only [Option.map] at seen
        split at seen
        · have eq := Option.some.inj seen
          subst after
          exact prior i child found
        · have eq := Option.some.inj seen
          subst after
          exact agedAfterStop child i actor (prior i child found)
    · exact prior i after seen

private theorem admissionRunEpochKeeps (old new : V3.IssueRow) (basis : V3.Basis) (grant : V3.Grant)
    (written : V3.grantAdmission old basis true = some (new, grant)) : old.basis.epoch ≤ new.basis.epoch := by
  unfold V3.grantAdmission at written
  split at written
  · have same : old.edit .in_progress false = new := congrArg Prod.fst (Option.some.inj written)
    subst new
    exact Nat.le_refl _
  · cases written

private theorem worldAges {s t : World} {p e} (move : Move s p e t)
    (prior : AgedRows s.dispatch.issues) : AgedRows t.dispatch.issues := by
  cases move <;> try exact prior
  case create =>
    apply putAgedRow prior
    constructor <;> intro _ bad <;> cases bad
  case admit =>
    expose_names
    exact preserveAgedRow prior current rfl rfl (admissionRunEpochKeeps _ _ _ _ committed)
  case resume => expose_names; exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)
  case reparent => expose_names; exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)
  case recordBasis => expose_names; exact preserveAgedRow prior existing rfl rfl (Nat.le_refl _)
  case close =>
    expose_names
    have aged := prior _ _ current
    apply putAgedRow prior
    constructor
    · intro closed saved
      change some key = some closed at saved
      have same := Option.some.inj saved
      subst closed
      rw [epoch]
      exact Nat.lt_succ_self _
    · intro receipt stopped
      exact Nat.lt_trans (aged.2 receipt stopped) (Nat.lt_succ_self _)
  case stop =>
    expose_names
    have scope := congrArg EscalationKey.issue epoch
    have scope' : key.issue = i := scope
    exact stopFamilyAged _ _ _ _ (by rwa [scope']) (epoch.trans (congrArg x.key scope'.symm)) prior
  case fenceMode => expose_names; exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)

private theorem answerAges (s : Admission.State) (res : Admission.Reservation) (prior : AgedRows s.world.dispatch.issues) :
    AgedRows (s.answer res).2.dispatch.issues := by
  cases found : s.world.dispatch.issues res.key.issue with
  | none => simpa only [Admission.State.answer, found] using prior
  | some row =>
    by_cases eligible : s.eligibility res.key.issue = some ⟨row.row.basis, true⟩
    · cases granted : V3.grantAdmission row.row res.basis true with
      | none => simpa only [Admission.State.answer, found, ite_eq_left eligible, granted] using prior
      | some pair =>
        obtain ⟨after, grant⟩ := pair
        simp only [Admission.State.answer, found, ite_eq_left eligible, granted]
        exact preserveAgedRow prior found rfl rfl (admissionRunEpochKeeps _ _ _ _ granted)
    · simpa only [Admission.State.answer, found, ite_eq_right eligible] using prior

private theorem fleetAges {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (prior : AgedRows s.engine.world.dispatch.issues) : AgedRows t.engine.world.dispatch.issues := by
  cases move <;> try exact prior
  case engine => exact worldAges (Engine.V7.projectsWorldStep (by assumption)) prior
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact prior
    case answer => expose_names; exact answerAges s.admission r prior
    case stopWaiting => exact stopFamilyAged _ _ _ _ (by assumption) rfl prior
    case worldEvent => exact worldAges (by assumption) prior
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact prior
    | contradiction
    | exact worldAges (Engine.V7.projectsWorldStep (by assumption)) prior
    | exact worldAges (by assumption) prior
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact prior
    | contradiction
    | exact worldAges (Engine.V7.projectsWorldStep (by assumption)) prior
    | exact worldAges (TerminalCommit.worldMove (by assumption)) prior

private theorem timedAges {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t)
    (prior : AgedRows (NativeDrain.world s).dispatch.issues) : AgedRows (NativeDrain.world t).dispatch.issues :=
  fleetAges (TimedFleet.projectsFleet move) prior

private theorem observedAges {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t)
    (prior : AgedRows (NativeDrain.world s).dispatch.issues) : AgedRows (NativeDrain.world t).dispatch.issues := by
  cases move <;> try exact prior
  case directWorking => expose_names; exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)

private theorem finalizationAges {flag s t f next p event}
    (move : NativeFinalization.StepWith flag s f p event t next)
    (prior : AgedRows (NativeDrain.world f).dispatch.issues) : AgedRows (NativeDrain.world next).dispatch.issues := by
  cases move <;> try exact prior
  case select => expose_names; exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split <;> first | exact prior | exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)
  case approve => expose_names; exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split <;> first | exact prior | exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)

private theorem nativeAges {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (prior : AgedRows (world s).dispatch.issues) : AgedRows (world t).dispatch.issues := by
  cases move <;> try exact prior
  case fleet => exact timedAges (Audit.originalStep (by assumption)) prior
  case admission => cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedAges (by assumption) prior | exact observedAges (by assumption) prior | contradiction
  case gap => cases ‹GapControls.Step _ _ _ _ _› <;> first | exact prior | exact timedAges (by assumption) prior | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedAges actual prior
    · exact observedAges observed prior
  case mode =>
    expose_names
    obtain ⟨row, found, _, _⟩ := observes
    change AgedRows (put _ issue (((world s).dispatch.issues issue).map _))
    rw [found]
    exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact prior
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact prior
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact prior
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact prior
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try first
    | exact prior | exact timedAges (by assumption) prior | contradiction
    case fence | finishSwitch | abortSwitch => expose_names; exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)
    case cancelWorkerReservation => expose_names; cases successor <;> exact prior
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact prior
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact prior
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact finalizationAges actual prior
    · exact prior
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact prior
    case delivery => contradiction
    case check => expose_names; exact preserveAgedRow prior found rfl rfl (Nat.le_refl _)
    case finalized =>
      expose_names
      have frame := finalizationAges recorded prior
      exact frame
  case finalization => exact finalizationAges (by assumption) prior
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedAges (Audit.originalStep (by assumption)) prior
    · exact prior
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem bootedAgedRows (r : Runner Original) (boot : Boots r) (n : Nat) :
    AgedRows (world (r.state n)).dispatch.issues := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
    intro i row seen
    change (r.state 0).fleet.fleet.engine.world.dispatch.issues i = some row at seen
    rw [blank] at seen
    cases seen
  | succ n prior =>
    have valid := r.valid n
    cases sender : r.senderEvent n with
    | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact prior
    | none =>
      rw [sender] at valid
      exact nativeAges (by simpa only [Runner.policy, ite_self] using valid.1) prior

/-- A current run cannot already carry a completed stop or close for its
own key. Both terminal handlers advance the run epoch at the same write. -/
theorem currentIssueCannotAlreadyBeReplaced (r : Runner Original) (boot : Boots r)
    (n : Nat) (key : EscalationKey) (current : (timed (r.state n)).current key) : ¬ IssueReplaced r n key := by
  intro replaced
  obtain ⟨row, found, same, _⟩ := current
  obtain ⟨other, present, kind⟩ := replaced
  have exactRow := Option.some.inj (present.symm.trans found)
  subst other
  have aged := bootedAgedRows r boot n key.issue row found
  have epoch := congrArg EscalationKey.epoch same
  change key.epoch = row.row.basis.epoch at epoch
  rcases kind with closed | ⟨receipt, stopped, previous⟩ | different
  · exact (Nat.ne_of_lt (aged.1 key closed)) epoch
  · have older := aged.2 receipt stopped
    rw [previous] at older
    exact (Nat.ne_of_lt older) epoch
  · exact different same

#print axioms currentIssueCannotAlreadyBeReplaced

end Engine.V7.Contracts.Proofs.R9BSilent
