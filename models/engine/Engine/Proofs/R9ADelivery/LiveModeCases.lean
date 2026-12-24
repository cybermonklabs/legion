import Engine.Proofs.R9ADelivery.AlreadyDraining
import Engine.Proofs.R9ADelivery.LegacyOwnership
import Engine.Proofs.R9ADelivery.LegacyBirthEntry

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- Every observed phase has one of the two owners, or follows a real
fence toward the other owner. There are no same-owner drain cases. -/
theorem liveDeliveryObservationMode (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits) (n issue : Nat) :
    ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active .a2 ∨
    ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active .a1 ∨
    IssueDrainPhase (r.state n) issue .a2 .a1 ∨ IssueDrainPhase (r.state n) issue .a1 .a2 := by
  cases phase : ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase with
  | active owner =>
    cases owner
    · exact Or.inr (Or.inl rfl)
    · exact Or.inl rfl
  | draining owner target =>
    obtain ⟨fence, epoch, _, actual, _⟩ := initialDrainingCutHasExactFence r boot configured n issue owner target phase
    obtain ⟨before, active, different⟩ := R9ARecovery.selectedFenceRequiresDifferentActive r fence issue target
      ((r.configurationIsImmutable fence).trans configured) actual.2.2
    have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans actual.1)
    subst before
    cases owner <;> cases target
    · exact (different rfl).elim
    · exact Or.inr (Or.inr (Or.inr phase))
    · exact Or.inr (Or.inr (Or.inl phase))
    · exact (different rfl).elim

#print axioms liveDeliveryObservationMode

/-- The active A2 tag comes from the exact installed generation on the
running architect's reservation, so its native delivery service applies. -/
theorem liveDeliveryWhileNative (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n id : Nat} {key : EscalationKey} {duty : DutyId}
    (first : FirstExecutable r n key duty) (reader : (world (r.state n)).currentArchitect key id)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a2) :
    DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty id ∨
      DutyModeDisposition r n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  rcases runningArchitectEntryHasExactMode r (project r input) boot configured n key id reader first.1.2.1 with
    native | ⟨fence, earlier, _, _, _, _, _, _, window⟩ | ⟨install, earlier, _, _, _, window⟩
  · exact liveNativeEntryOfAdmittedFenceCoverage r input boot causal temporal coverage n key duty id first reader native
  · have draining := (window n earlier (Nat.le_refl _)).2.1
    cases active.symm.trans draining
  · have legacy := (window n earlier (Nat.le_refl _)).1.2.1
    cases active.symm.trans legacy

/-- The actual first conclusion classifies a late birth in a reverse
abort. It is an ownership exclusion, not a native disposition record. -/
theorem reverseAbortOfLateBirthExcludesLive (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input)
    {n fence birth settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (afterFence : fence < birth) (beforeQuery : birth < n) (beforeAbort : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a1 .a2) (before : CutoverRunAt (r.state fence) key old res)
    (writer : r.owner birth = .dispatch) (sameKey : debt.key = key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (timed (r.state k)).current key)
    (abort : CutoverConclusion r settled key.issue (old + 1) .a1 .a2 true)
    (installed : CutoverRunAt (r.state (settled + 1)) key (old + 2) res)
    (currentAfter : (timed (r.state (settled + 1))).current key)
    (stillOpen : ∀ k ≥ n, DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key) :
    LegacyOwnsDeliveryDuty r (project r input) n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact reverseAbortOwnsLateSource r (project r input) boot configured afterFence beforeQuery beforeAbort
    fenced before writer sameKey missing born inside abort installed currentAfter (fun k lo => (stillOpen k lo).1)


private theorem durableDutyOpenFromSource (r : Runner Original) (boot : Boots r)
    {k n : Nat} {key : EscalationKey} {duty : DutyId} {debt : NativeDutyDrain.Debt}
    (notParent : ∀ parent, duty ≠ .parent parent) (earlier : k ≤ n)
    (stored : NativeDutyDrain.source (timed (r.state k)) duty.native = some debt)
    (openNow : DutyOpen (r.state n) key duty) : DutyOpen (r.state k) key duty := by
  cases duty with
  | work _ => exact workDutyOpenFromKnownSource r boot earlier stored openNow
  | refusal _ => exact refusalDutyOpenFromDebt r boot earlier stored openNow
  | parent parent => exact (notParent parent rfl).elim

/-- At an active A1 observation, a durable duty either has the exact
historical carry or an actual legacy birth certificate. -/
theorem activeLegacySettlesDurableDuty (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input)
    {n id : Nat} {key : EscalationKey} {duty : DutyId}
    (notParent : ∀ parent, duty ≠ .parent parent)
    (first : FirstExecutable r n key duty) (reader : (world (r.state n)).currentArchitect key id)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1) :
    DeliveryOutcome r (project r input) n key duty ∨ LegacyCarriedDuty r (project r input) n key duty ∨
      LegacyOwnsDeliveryDuty r (project r input) n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let b := project r input
  have opened := first.1.1
  have current := first.1.2.1
  have legacy := (runningArchitectHasLegacyDecider r b boot configured n key id reader current active).1
  obtain ⟨fence, install, old, res, ordered, earlier, fenced, ⟨before, currentBefore⟩,
    draining, handoff, installed, tenure⟩ :=
    runningLegacyArchHasLastNativeHandoff r b boot configured n key id reader current (Or.inl active)
  rcases openDispatchDutyOriginAtFence r boot opened fenced (Nat.lt_trans ordered earlier) with
    ⟨debt, stored, _⟩ | ⟨birth, debt, afterFence, beforeQuery, writer, sameKey, missing, born⟩
  · have past := durableDutyOpenFromSource r boot notParent (Nat.le_of_lt (Nat.lt_trans ordered earlier)) stored opened
    have scope (k : Nat) (lower : fence < k) (upper : k ≤ install) :
        DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key := by
      obtain ⟨_, sourceAt, _⟩ := dutySourceKeepsKeyAndClock r boot fence k duty debt stored (by omega)
      exact ⟨durableDutyOpenFromSource r boot notParent (by omega) sourceAt opened,
        R9.currentRunIsNotReplaced r boot k key
          (currentBetweenExactCuts r fence n key currentBefore current k (by omega) (by omega))⟩
    rcases historicalCarryAtKnownLegacyHandoff r b boot configured ordered earlier fenced before currentBefore
      draining handoff tenure past scope (fun _ _ _ => Or.inr (Or.inl legacy)) with delivered | carried
    · exact Or.inl delivered
    · exact Or.inr (Or.inl carried)
  · have openedSinceBirth (k : Nat) (lower : birth < k) (upper : k ≤ n) : DutyOpen (r.state k) key duty := by
      obtain ⟨_, sourceAt, _⟩ := dutySourceKeepsKeyAndClock r boot (birth + 1) k duty debt born (by omega)
      exact durableDutyOpenFromSource r boot notParent upper sourceAt opened
    obtain ⟨entry, installedBefore, byQuery, afterBirth, entryOwner, authored⟩ :=
      legacyBirthHasEntryBeforeActiveCut r boot configured afterFence beforeQuery earlier fenced before draining
        handoff installed active tenure writer sameKey missing born openedSinceBirth
    refine Or.inr (Or.inr (legacyOwnsDeliveryOfExactEntry r b boot byQuery (Nat.le_refl _) entryOwner
      (Or.inl authored) ⟨legacy, Or.inl rfl⟩ before.2.2 ?_ opened ?_))
    · simpa [Nat.min_eq_left byQuery] using openedSinceBirth entry afterBirth byQuery
    · intro k lower upper
      have afterEntry : entry ≤ k := by simpa [Nat.min_eq_left byQuery] using lower
      exact tenure k (by omega : install < k) upper

#print axioms activeLegacySettlesDurableDuty
#print axioms liveDeliveryWhileNative
#print axioms reverseAbortOfLateBirthExcludesLive

end Engine.V7.Contracts.Proofs.R9ADelivery
