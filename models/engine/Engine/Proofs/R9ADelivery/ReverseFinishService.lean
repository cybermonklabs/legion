import Engine.Proofs.R9ADelivery.DeferredWait
import Engine.Proofs.R9ADelivery.FenceLink
import Engine.Proofs.R9ADelivery.ObservationLift

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem departedDrainCannotInstallAnotherReader (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input)
    {fence departed settled : Nat} {key : EscalationKey}
    {owner target : OpaqueModeDrain.Mode}
    (afterFence : fence < departed) (beforeInstall : departed ≤ settled)
    (during : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) key.issue owner target)
    (vacant : ¬ LiveOrReplacing (world (r.state (departed + 1))) key) :
    ¬ ∃ attempt, (world (r.state (settled + 1))).currentArchitect key attempt := by
  rintro ⟨attempt, running⟩
  obtain ⟨ticket, saved, sameKey, role⟩ := R9A.attemptTicketMatches r boot (settled + 1) attempt
    ⟨key, .architect, .running⟩ running.2
  obtain ⟨authored, before, _, _, owned, written, _, _, _, _⟩ :=
    storedTicketHasOwnedNativeStamp r input boot causal (settled + 1) attempt ticket saved
  rw [show ticket.key = key from sameKey] at owned
  have early : authored ≤ fence := by
    apply Classical.byContradiction
    intro late
    obtain ⟨_, _, _, _, phase, _⟩ := owned
    cases phase.symm.trans (during authored (by omega) (by omega))
  obtain ⟨prior, seen, oldKey, oldRole⟩ :=
    R9A.attemptIdentityPersists r (authored + 1) attempt _ written.2.2 (departed + 1) (by omega)
  refine vacant ⟨attempt, prior, seen, oldKey.trans sameKey, oldRole.trans role, ?_⟩
  cases status : prior.phase with
  | running => exact Or.inl rfl
  | pending => exact Or.inr rfl
  | ended =>
    have forever := R9A.endedAttemptPersists r (departed + 1) attempt prior seen status (settled + 1) (by omega)
    have same := Option.some.inj (forever.symm.trans running.2)
    have stillRunning := (congrArg Attempt.phase same).trans (show (⟨key, .architect, .running⟩ : Attempt).phase = .running from rfl)
    cases status.symm.trans stillRunning

/-- The actual conclusion returns A2 to the same run and duty. If its
reader was lost in the unread drain window, the first wait or the owed
architect at installation carries the departure debt. -/
theorem exactNativeInstallSettlesOpenDuty (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r) (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n id fence settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool} {res : Admission.Reservation}
    (executable : DutyExecutable (r.state n) key duty) (reader : (world (r.state n)).currentArchitect key id)
    (lower : fence < n) (upper : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence owner target) (before : CutoverRunAt (r.state fence) key old res)
    (window : ∀ j, fence < j → j ≤ settled → CutoverRunAt (r.state j) key (old + 1) res ∧
      IssueDrainPhase (r.state j) key.issue owner target ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = old + 1 ∧
      (timed (r.state j)).current key)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (installScope : (owner = .a1 ∧ target = .a2 ∧ abort = false) ∨
      (owner = .a2 ∧ target = .a1 ∧ abort = true ∧ ¬ DutyOpen (r.state fence) key duty ∧
        (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, old, duty.native) = none ∧
        ∃ opened debt, fence < opened ∧ opened < n ∧ LastDutyOpening r opened (settled + 1) key duty debt))
    (installed : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (current : (timed (r.state (settled + 1))).current key)
    (granted : res.route = .alreadyWorking ∨
      ∃ grant, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed grant))
    (openRun : ∀ j ≥ n, DutyOpen (r.state j) key duty ∧ ¬ IssueReplaced r j key)
    (unread : ∀ j, n ≤ j → j ≤ settled → ¬ ReadDuty r (project r input) j duty key id) :
    DeliveryOutcome r (project r input) n key duty ∨ LiveDepartedDuty r (project r input) n key duty id ∨
      DutyModeDisposition r n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  have returns : (if abort then owner else target) = .a2 := by
    rcases installScope with ⟨_, mode, finished⟩ | ⟨mode, _, aborted, _⟩
    · simpa [finished] using mode
    · simpa [aborted] using mode
  let k := settled + 1
  have atInstall : n ≤ k := by dsimp [k]; omega
  have opened := executable.1
  have currentAt := R9A.noReplacementKeepsCurrent r n key executable.2.1 (fun m later => (openRun m later).2)
  have phase (j : Nat) (lo : fence < j) (hi : j ≤ settled) := (window j lo hi).2.1
  have clock (j : Nat) (later : n ≤ j) := dutyClockPersists r boot n j key duty opened later
  have openAt := (openRun k atInstall).1
  have admitted : (fleet (r.state k)).hasAdmittedSlot key := ⟨res, installed.2.1, installed.2.2, granted⟩
  obtain ⟨row, found, exactKey, rowEpoch, mode⟩ :=
    conclusionReflectsExactRun r ((r.configurationIsImmutable settled).trans configured) cutover installed
  rw [returns] at mode
  have stepless : row.stepless = true := by
    cases flag : row.stepless
    · simp [NativeDrain.issueMode, flag] at mode
    · rfl
  have owns : RuleRunner.nativeDeciderOwns (r.state k).native.drain (timed (r.state k)) key :=
    ⟨row, found, exactKey.symm, stepless,
      cutover.2.2.2.2.2.1.trans (congrArg OpaqueModeDrain.Phase.active returns),
      cutover.2.2.2.2.2.2.1.trans rowEpoch.symm⟩
  by_cases surviving : (world (r.state k)).currentArchitect key id
  · obtain ⟨ticket, stamp, stored, sameKey, role, marked, stale⟩ :=
      architectAtSwitchInstallHasOldStamp r input boot causal fenced phase cutover surviving
    rcases staleNativeDepartureOrFence r input boot causal fair.1 k key duty id stamp ticket
      openAt admitted current surviving owns stored sameKey role marked stale with delivered | departed | ⟨next, after, target, switch⟩
    · exact Or.inl (installedOutcomeAlsoDischargesEarlierDuty r input boot causal fenced atInstall phase cutover delivered)
    · exact Or.inr (Or.inl (Or.inl (departedDutyFromLaterObservation r (project r input) atInstall (clock k atInstall).symm
        (fun j lo hi => unread j lo (by dsimp [k] at hi; omega)) departed)))
    · let epoch := ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch
      have onward : DutyFenceAt r key.issue epoch next := ⟨switch.1, switch.2.1, target, switch.2.2⟩
      rcases fairAdmittedFenceDischargesExactDuty r input boot fair.2.1 coverage configured n key duty epoch next
        (Nat.le_trans atInstall after) executable onward with delivered | typed
      · exact Or.inl delivered
      · exact Or.inr (Or.inr ⟨epoch, next, typed⟩)
  obtain ⟨lost, past, through, gone, earliest⟩ :=
    R9ARecovery.earliestAtMost (fun j => ¬ (world (r.state j)).currentArchitect key id) n k
      ⟨k, atInstall, Nat.le_refl _, surviving⟩
  have realLoss : n < lost := by
    by_cases same : n = lost
    · subst lost; exact (gone reader).elim
    · omega
  let departed := lost - 1
  have succ : departed + 1 = lost := by dsimp [departed]; omega
  have departedAfter : n ≤ departed := by omega
  have during : departed ≤ settled := by dsimp [k] at through; omega
  have prior : (world (r.state departed)).currentArchitect key id :=
    Classical.byContradiction (earliest departed departedAfter (by omega))
  have nowGone : ¬ (world (r.state (departed + 1))).currentArchitect key id := by rwa [succ]
  have ended := architectLossEndsExactAttempt r boot departed key id prior nowGone
  have vacancy := exactArchitectEndLeavesVacancy r boot departed key id prior ended
  have noReader := departedDrainCannotInstallAnotherReader r input boot causal (by omega : fence < departed) during phase vacancy
  have vacant : ¬ LiveOrReplacing (world (r.state k)) key := by
    rcases coveredSwitchHasReaderOrVacancy r input boot causal lower upper phase cutover reader with running | vacant
    · exact (noReader running).elim
    · exact vacant
  have departure : ReaderDepartsAt (r.state departed) (r.state (departed+1)) key id := ⟨prior, nowGone⟩
  have noRead (j : Nat) (lo : n ≤ j) (hi : j ≤ departed) := unread j lo (Nat.le_trans hi during)
  have postOpen := (openRun (departed+1) (by omega)).1
  have postClock := clock (departed+1) (by omega)
  rcases vacantNativeIssueOwesOrWaits r boot k key current admitted owns vacant with owed | ⟨ask, wait, unanswered⟩
  · refine Or.inr (Or.inl (Or.inr ⟨departed, departedAfter, departure, noRead, postOpen, postClock,
      Or.inr ⟨fence, settled, old, res, owner, target, abort, by omega, during, fenced, before,
        (fun j lo hi => ⟨(window j lo hi).1, (window j lo hi).2.1, (window j lo hi).2.2.1⟩),
        cutover, installScope, installed, ?_, owed⟩⟩))
    intro j lo _
    exact ⟨(openRun j (by omega)).1, clock j (by omega)⟩
  · have occupied (j : Nat) (lo : departed ≤ j) (hi : j ≤ k) : res ∈ (fleet (r.state j)).occupied := by
      by_cases atEnd : j = k
      · subst j; exact installed.2.1
      · exact (window j (by omega) (by dsimp [k] at hi atEnd; omega)).1.2.1
    rcases waitAfterDepartureOfRegisteredWait r input boot causal fair.1 departedAfter
      (by dsimp [k]; omega) opened (fun j lo _ => ⟨currentAt j (by omega), (openRun j (by omega)).1⟩)
      installed.2.2 occupied wait unanswered with immediate | deferred
    · exact Or.inr (Or.inl (Or.inl ⟨departed, departedAfter, departure, noRead, postOpen, postClock,
        Or.inr (Or.inr immediate)⟩))
    · exact Or.inr (Or.inl (Or.inr ⟨departed, departedAfter, departure, noRead, postOpen, postClock, Or.inl deferred⟩))

/-- The selected A1-to-A2 finish returns native service for the same
open duty. The reverse drain cannot supply a read for its prior reader. -/
theorem reverseFinishSettlesLiveDuty (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r) (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n id : Nat} {key : EscalationKey} {duty : DutyId}
    (first : FirstExecutable r n key duty) (reader : (world (r.state n)).currentArchitect key id)
    (_notLegacy : ¬ LegacyOwnsDeliveryDuty r (project r input) n key duty)
    (_reverse : IssueDrainPhase (r.state n) key.issue .a1 .a2)
    (finish : ∃ fence settled old res, fence < n ∧ n ≤ settled ∧
      IssueFenceAt r key.issue old fence .a1 .a2 ∧ CutoverRunAt (r.state fence) key old res ∧
      (∀ k, fence < k → k ≤ settled → CutoverRunAt (r.state k) key (old + 1) res ∧
        IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
        ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
        (timed (r.state k)).current key) ∧
      CutoverConclusion r settled key.issue (old + 1) .a1 .a2 false ∧
      CutoverRunAt (r.state (settled + 1)) key (old + 1) res ∧
      (timed (r.state (settled + 1))).current key ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed grant)) ∧
      (∀ k ≥ n, DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key)) :
    DeliveryOutcome r (project r input) n key duty ∨ LiveDepartedDuty r (project r input) n key duty id ∨
    DutyModeDisposition r n key duty ∨ LateDutyCutover r (project r input) n key duty ∨
    LegacyCarriedDuty r (project r input) n key duty := by
  obtain ⟨fence, settled, old, res, lower, upper, fenced, before, window, cutover,
    installed, current, granted, openRun⟩ := finish
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  have unread (j : Nat) (lo : n ≤ j) (hi : j ≤ settled) : ¬ ReadDuty r (project r input) j duty key id :=
    reverseDrainHasNoRead r input boot configured (window j (by omega) hi).2.1
  rcases exactNativeInstallSettlesOpenDuty r input boot causal fair coverage first.1 reader
    lower upper fenced before window cutover (Or.inl ⟨rfl, rfl, rfl⟩) installed current granted openRun unread with delivered | departed | typed
  · exact Or.inl delivered
  · exact Or.inr (Or.inl departed)
  · exact Or.inr (Or.inr (Or.inl typed))

#print axioms exactNativeInstallSettlesOpenDuty
#print axioms reverseFinishSettlesLiveDuty

end Engine.V7.Contracts.Proofs.R9ADelivery
