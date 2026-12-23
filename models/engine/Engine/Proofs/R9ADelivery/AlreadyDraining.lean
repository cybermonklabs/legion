import Engine.Proofs.R9ADelivery.FenceLink
import Engine.Proofs.R9ADelivery.InitialDrain
import Engine.Proofs.R9ADelivery.InstalledGeneration
import Engine.Proofs.R9ADelivery.LateSource
import Engine.Proofs.R9ADelivery.TypedService
import Engine.Proofs.R9.TerminalMarkerAge
import Engine.Proofs.R9ADelivery.InstalledCutover
import Engine.Proofs.Outbox.GrantHeld

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- An already-draining observation reaches the first covered conclusion
of that same drain, on the reservation of the architect's actual launch.
A delivery, handling, or run exit can settle the observation instead. -/
theorem runningDrainYieldsExactConclusionOrOutcome (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (dispatch : DispatchService r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (id : SessionId) (owner target : Mode)
    (current : (timed (r.state n)).current key) (reader : (world (r.state n)).currentArchitect key id)
    (phase : IssueDrainPhase (r.state n) key.issue owner target) :
    DeliveryOutcome r (project r input) n key duty ∨
    ∃ fence settled old res abort, fence < n ∧ n ≤ settled ∧
      IssueFenceAt r key.issue old fence owner target ∧ CutoverRunAt (r.state fence) key old res ∧
      (timed (r.state fence)).current key ∧
      (∀ k, fence < k → k ≤ settled →
        CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
        ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
        (timed (r.state k)).current key) ∧
      CutoverConclusion r settled key.issue (old + 1) owner target abort ∧
      CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res ∧
      (timed (r.state (settled + 1))).current key ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed grant)) ∧
      (∀ k ≥ n, DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key) := by
  by_cases settledDuty : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl settledDuty
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨fence, old, earlier, fenced, history⟩ :=
    initialDrainingCutHasExactFence r boot configured n key.issue owner target phase
  obtain ⟨launch, early, _, res, launched, initialCurrent, initialRun, initialGrant⟩ :=
    runningArchitectHasNativeLaunch r (project r input) boot configured n key id reader
  have beforeFence : launch ≤ fence := by
    apply Classical.byContradiction
    intro late
    have prior := (history launch (Nat.lt_of_not_ge late) (Nat.le_of_lt early)).1
    cases launched.2.1.symm.trans prior
  have openPastQuery (k : Nat) (later : n ≤ k) : DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key := by
    constructor
    · exact Classical.byContradiction (fun closed => settledDuty (Or.inr ⟨k, later, Or.inr (Or.inr closed)⟩))
    · exact fun replaced => settledDuty (Or.inr ⟨k, later, Or.inr (Or.inl replaced)⟩)
  have afterQuery := R9A.noReplacementKeepsCurrent r n key current (fun k after => (openPastQuery k after).2)
  have beforeQuery := currentBetweenExactCuts r launch n key initialCurrent current
  have currentAt (k : Nat) (later : launch ≤ k) : (timed (r.state k)).current key := by
    by_cases before : k ≤ n
    · exact beforeQuery k later before
    · exact afterQuery k (by omega)
  have reserved (k : Nat) (later : launch ≤ k) :=
    admittedExactReservationPersists r boot later (fun j lower _ => currentAt j lower)
      initialRun.2.1 initialRun.2.2 initialGrant
  obtain ⟨settled, ordered, ⟨abort, conclusion⟩, first⟩ :=
    fairAdmittedFenceSelectsFirstConclusion r boot dispatch coverage configured fenced (by
      intro k after
      have lower := Nat.le_trans beforeFence after
      obtain ⟨held, grant⟩ := reserved k lower
      exact ⟨currentAt k lower, res, held, initialRun.2.2, grant⟩)
  have nBeforeInstall : n ≤ settled := by
    apply Classical.byContradiction
    intro impossible
    have after := (history (settled + 1) (by omega) (by omega)).1
    cases after.symm.trans conclusion.2.2.2.2.2.1
  obtain ⟨starts, epoch⟩ := fenceStartsAndAdvances r (cfg fence) fenced
  have between (k : Nat) (after : fence < k) (before : k ≤ settled) :=
    drainStaysUntilExactConclusion r configured (fence + 1) k key.issue (old + 1) (by omega) starts epoch
      (fun j lo hi => first j (by omega) (by omega))
  have runAt (k stamp : Nat) (later : launch ≤ k) (row : Issue)
      (recorded : (world (r.state k)).dispatch.issues key.issue = some row) (modeEpoch : row.modeEpoch = stamp) :
      CutoverRunAt (r.state k) key stamp res := by
    obtain ⟨actual, found, exactKey, _⟩ := currentAt k later
    have same := Option.some.inj (found.symm.trans recorded)
    subst actual
    exact ⟨⟨row, recorded, exactKey.symm, modeEpoch⟩, (reserved k later).1, initialRun.2.2⟩
  obtain ⟨oldRow, oldFound, oldStamp⟩ := fenceReadsAlignedRow r (cfg fence) fenced
  let installed := if abort then old + 2 else old + 1
  obtain ⟨_, cert⟩ := Ownership.certifiedConclusionAt r settled key.issue installed (cfg settled)
    (cutoverHasConclusionLabel r conclusion)
  obtain ⟨installedRow, installedFound, installedStamp, _⟩ := cert.reflection
  refine Or.inr ⟨fence, settled, old, res, abort, earlier, nBeforeInstall, fenced,
    runAt fence old beforeFence oldRow oldFound oldStamp, currentAt fence beforeFence, ?_, conclusion,
    runAt (settled + 1) installed (by omega) installedRow installedFound installedStamp,
    currentAt (settled + 1) (by omega), (reserved (settled + 1) (by omega)).2, openPastQuery⟩
  intro k lower upper
  obtain ⟨draining, stamp⟩ := between k lower upper
  obtain ⟨row, found, aligned⟩ := drainingUsesIssueEpoch r boot input.limits configured k key.issue owner target draining
  exact ⟨runAt k (old + 1) (by omega) row found (aligned.trans stamp), draining, stamp, currentAt k (by omega)⟩

#print axioms runningDrainYieldsExactConclusionOrOutcome

/-- A late source never gains a row in either old typed cut. The exact
conclusion installs its clock, and an A2 installation serves the same debt. -/
theorem lateSourceSettlesFromAlreadyDraining (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n fence birth settled old id : Nat} {key : EscalationKey} {duty : DutyId}
    {owner target : Mode} {res : Admission.Reservation} {abort : Bool} {debt : NativeDutyDrain.Debt}
    (afterFence : fence < birth) (beforeQuery : birth < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence owner target) (before : CutoverRunAt (r.state fence) key old res)
    (reader : (world (r.state n)).currentArchitect key id)
    (writer : r.owner birth = .dispatch) (sameKey : debt.key = key)
    (absent : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1)
    (opened : ∀ k, birth < k → k ≤ settled + 1 → DutyOpen (r.state k) key duty)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (newRun : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (current : (timed (r.state (settled + 1))).current key)
    (grant : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed grant)) :
    DeliveryOutcome r (project r input) n key duty ∨ LateDutyCutover r (project r input) n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  have afterBirth : birth < settled := by omega
  have afterOld : fence < settled := by omega
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (inside k lo hi).2.1
  have blank := lateBirthInEitherDrainHasNoOldTypedRows r boot configured fenced afterFence duty absent phase
    (fun k lo hi => (inside k lo hi).2.2)
  have atExit := blank settled afterOld (Nat.le_refl _)
  have provenance := sourceDebtStaysInsideDrain r boot configured (duty := duty) born sameKey
    (Nat.succ_le_of_lt afterBirth) (fun k lo hi => phase k (by omega) (by omega))
  have unchanged := (conclusionKeepsDutySource r cutover duty.native).trans provenance
  have notOpen : ¬ DutyOpen (r.state birth) key duty := by
    intro wasOpen
    obtain ⟨_, _, _, saved⟩ := dutyOpenHasSource wasOpen
    rw [absent] at saved
    cases saved
  have openAndClock (k : Nat) (lo : birth < k) (hi : k ≤ settled) :
      DutyOpen (r.state k) key duty ∧ DutyClock (r.state k) duty = some (debt.since, debt.deadline) := by
    obtain ⟨sourceNow, found, _, since, deadline⟩ :=
      dutySourceKeepsKeyAndClock r boot (birth + 1) k duty debt born (by omega)
    have clock := dutyClockReadsSource (r.state k) duty
    rw [found, Option.map_some, since, deadline] at clock
    exact ⟨opened k lo (by omega), clock.symm⟩
  have atNext := opened (settled + 1) (by omega) (Nat.le_refl _)
  let install (continues : (if abort then owner else target) = .a2 →
      InstalledNativeDutySettlement r (project r input) (settled + 1) key duty (if abort then old + 2 else old + 1) res debt) :=
    lateDutyCutoverOfSourceHistory r (project r input) ((r.configurationIsImmutable settled).trans configured)
      afterFence beforeQuery beforeInstall fenced before writer notOpen sameKey absent born
      (by
        intro k lo hi
        obtain ⟨run, draining, stamp⟩ := inside k lo hi
        obtain ⟨noSnapshot, _, noProposal, noFinal, _⟩ := blank k lo hi
        exact ⟨run, draining, stamp, noSnapshot, noProposal, noFinal⟩)
      openAndClock provenance cutover newRun atNext atExit.2.2.2.2 atExit.2.1 continues
  by_cases native : (if abort then owner else target) = .a2
  · rcases fairInstalledNativeDelivery r input boot causal temporal coverage fenced (by omega) beforeInstall reader
      phase cutover native newRun current grant atNext unchanged with discharged | resumed
    · exact Or.inl (installedOutcomeAlsoDischargesEarlierDuty r input boot causal fenced (by omega) phase cutover discharged)
    · exact Or.inr (install (fun _ => resumed))
  · exact Or.inr (install (fun h => (native h).elim))

#print axioms lateSourceSettlesFromAlreadyDraining

/-- An old debt still open on the same run when the drain concludes is
settled by the exact installed carry, even if it became executable only
after that carry was proposed. -/
theorem frozenSourceSettlesFromAlreadyDraining (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n fence settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {target : Mode} {res : Admission.Reservation} {abort : Bool}
    (beforeQuery : fence < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a2 target)
    (priorOpen : DutyOpen (r.state fence) key duty) (priorCurrent : (timed (r.state fence)).current key)
    (during : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) key.issue .a2 target)
    (openRun : ∀ k, fence < k → k ≤ settled → DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 target abort)
    (newRun : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res) :
    DutyModeDispositionAt r n key duty old fence := by
  have ordered : fence < settled := Nat.lt_of_lt_of_le beforeQuery beforeInstall
  have named : DutyFenceAt r key.issue old fence := ⟨fenced.1, fenced.2.1, target, fenced.2.2⟩
  obtain ⟨snapshot, sameKey, clock, captured⟩ :=
    nativeFenceSnapshotsExactDuty r ((r.configurationIsImmutable fence).trans configured) named priorCurrent priorOpen
  have snapshots (k : Nat) (lo : fence < k) (hi : k ≤ settled) :
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot :=
    (typedSnapshotStaysInBoundedDrain r configured (fence + 1) k key.issue old .a2 target duty.native
      (by omega) (fun j lower upper => during j (by omega) (by omega))).trans captured
  have noFinal := stillOpenFrozenDutyHasNoEarlyFinal r boot configured fenced ordered during snapshots sameKey
    (fun k lo hi => openRun k lo (Nat.le_of_lt hi))
  have noSuccessor := freshFenceHasNoEarlySuccessor r boot configured fenced ordered during duty.native
  have sameClock := (dutyClockPersists r boot fence n key duty priorOpen (Nat.le_of_lt beforeQuery)).trans clock
  obtain ⟨opened, unreplaced⟩ := openRun settled ordered (Nat.le_refl _)
  exact coveredOpenDutyInstallsCarry r boot configured named ordered beforeInstall
    (fun k lo hi => ⟨R9BSilent.bootedTypedCutIsFrozen r boot k key.issue old, snapshots k lo hi⟩)
    sameKey sameClock cutover newRun noFinal noSuccessor opened unreplaced

#print axioms frozenSourceSettlesFromAlreadyDraining

/-- A carried old duty observed in the reverse drain survives an abort
under the legacy decider, or receives exact native service on a finish. -/
theorem carriedSourceSettlesThroughReverseConclusion (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {carried n fence settled old id : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt} {abort : Bool}
    (afterCarry : carried < fence) (atDrain : fence < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a1 .a2)
    (reader : (world (r.state n)).currentArchitect key id)
    (before : CutoverRunAt (r.state fence) key old res)
    (during : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1)
    (stored : NativeDutyDrain.source (timed (r.state (carried + 1))) duty.native = some debt)
    (sameKey : debt.key = key)
    (stillOpen : ∀ k, n ≤ k → k ≤ settled + 1 → DutyOpen (r.state k) key duty)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a1 .a2 abort)
    (after : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (current : (timed (r.state (settled + 1))).current key)
    (grant : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed grant)) :
    DeliveryOutcome r (project r input) n key duty ∨
    LegacyCarriedReverseDrain r (project r input) carried n key duty res debt := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (during k lo hi).2.1
  cases abort with
  | true =>
    exact Or.inr (reverseCarryAtExactConclusion r (project r input) boot configured afterCarry atDrain beforeInstall
      fenced before during stored sameKey stillOpen cutover after (fun _ impossible _ => by cases impossible))
  | false =>
    obtain ⟨returned, exactSource, _, _, _⟩ :=
      dutySourceKeepsKeyAndClock r boot (carried + 1) (settled + 1) duty debt stored (by omega)
    have openAfter := stillOpen (settled + 1) (Nat.le_succ_of_le beforeInstall) (Nat.le_refl _)
    rcases fairInstalledNativeDelivery r input boot causal temporal coverage fenced atDrain beforeInstall reader
      phase cutover rfl after current grant openAfter exactSource with delivered | resumes
    · exact Or.inl (installedOutcomeAlsoDischargesEarlierDuty r input boot causal fenced (by omega) phase cutover delivered)
    · refine Or.inr (reverseCarryAtExactConclusion r (project r input) boot configured afterCarry atDrain beforeInstall
        fenced before during stored sameKey stillOpen cutover after ?_)
      intro actual _ source
      have same := Option.some.inj (source.symm.trans exactSource)
      subst actual
      exact resumes

#print axioms carriedSourceSettlesThroughReverseConclusion

/-- Classify the source by its actual writing edge, not by when an
architect first could act on it. The fence itself cannot create it. -/
theorem openDispatchDutyOriginAtFence (r : Runner Original) (boot : Boots r)
    {n fence old : Nat} {key : EscalationKey} {duty : DutyId} {owner target : Mode}
    (opened : DutyOpen (r.state n) key duty)
    (fenced : IssueFenceAt r key.issue old fence owner target)
    (fenceBefore : fence < n) :
    (∃ debt, NativeDutyDrain.source (timed (r.state fence)) duty.native = some debt ∧ debt.key = key) ∨
    ∃ birth debt, fence < birth ∧ birth < n ∧ r.owner birth = .dispatch ∧ debt.key = key ∧
      NativeDutyDrain.source (timed (r.state birth)) duty.native = none ∧
      NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt := by
  obtain ⟨atN, scope, _, saved⟩ := dutyOpenHasSource opened
  cases past : NativeDutyDrain.source (timed (r.state fence)) duty.native with
  | some debt =>
    obtain ⟨still, now, keyEq, _, _⟩ :=
      dutySourceKeepsKeyAndClock r boot fence n duty debt past (Nat.le_of_lt fenceBefore)
    have same := Option.some.inj (now.symm.trans saved)
    subst still
    exact Or.inl ⟨debt, rfl, keyEq.symm.trans scope⟩
  | none =>
    have present : (NativeDutyDrain.source (timed (r.state n)) duty.native).isSome := by rw [saved]; rfl
    obtain ⟨birth, earlier, writer, empty, debt, born⟩ :=
      dutySourceHasFirstDispatchEdge r boot n duty.native present
    have beforeBirth : fence ≤ birth := by
      apply Classical.byContradiction
      intro tooLate
      obtain ⟨_, impossible, _⟩ := dutySourceKeepsKeyAndClock r boot (birth + 1) fence duty debt born (by omega)
      rw [past] at impossible
      cases impossible
    have earlierFence : fence < birth := by
      rcases Nat.eq_or_lt_of_le beforeBirth with same | later
      · subst birth
        exact ((dutyBirthIsNotControlEdge r empty born).1 _ _ _ _ fenced).elim
      · exact later
    obtain ⟨still, now, keyEq, _, _⟩ :=
      dutySourceKeepsKeyAndClock r boot (birth + 1) n duty debt born earlier
    have same := Option.some.inj (now.symm.trans saved)
    subst still
    exact Or.inr ⟨birth, debt, earlierFence, earlier, writer, keyEq.symm.trans scope, empty, born⟩

#print axioms openDispatchDutyOriginAtFence

/-- An already-draining A2 observation settles its old frozen source or
its late source at the first covered conclusion. The earlier-open
condition separates durable source kinds from parent-current eligibility. -/
theorem alreadyDrainingA2SettlesOfEarlierOpen (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n : Nat} {key : EscalationKey} {duty : DutyId} {id : SessionId} {target : Mode}
    (opened : DutyOpen (r.state n) key duty) (current : (timed (r.state n)).current key)
    (reader : (world (r.state n)).currentArchitect key id)
    (phase : IssueDrainPhase (r.state n) key.issue .a2 target)
    (openEarlier : ∀ k ≤ n, ∀ debt, NativeDutyDrain.source (timed (r.state k)) duty.native = some debt →
      DutyOpen (r.state k) key duty) :
    DeliveryOutcome r (project r input) n key duty ∨ DutyModeDisposition r n key duty ∨
    LateDutyCutover r (project r input) n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  rcases runningDrainYieldsExactConclusionOrOutcome r input boot causal temporal.2.1 coverage n key duty id .a2 target
    current reader phase with delivered | ⟨fence, settled, old, res, abort, earlier, beforeInstall, fenced, before,
      priorCurrent, inside, cutover, newRun, currentAfter, grant, stillOpen⟩
  · exact Or.inl delivered
  rcases openDispatchDutyOriginAtFence r boot opened fenced earlier with ⟨past, stored, _⟩ |
    ⟨birth, debt, later, beforeQuery, writer, sameKey, absent, born⟩
  · have pastOpen := openEarlier fence (Nat.le_of_lt earlier) past stored
    have throughout (k : Nat) (lo : fence < k) (hi : k ≤ settled) :
        DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key := by
      by_cases afterQuery : n ≤ k
      · exact stillOpen k afterQuery
      · obtain ⟨preserved, found, _⟩ := dutySourceKeepsKeyAndClock r boot fence k duty past stored (by omega)
        exact ⟨openEarlier k (by omega) preserved found, R9.currentRunIsNotReplaced r boot k key (inside k lo hi).2.2.2⟩
    exact Or.inr (Or.inl ⟨old, fence, frozenSourceSettlesFromAlreadyDraining r boot configured earlier beforeInstall
      fenced pastOpen priorCurrent (fun k lo hi => (inside k lo hi).2.1) throughout cutover newRun⟩)
  · have openAt (k : Nat) (lo : birth < k) (_ : k ≤ settled + 1) : DutyOpen (r.state k) key duty := by
      by_cases afterQuery : n ≤ k
      · exact (stillOpen k afterQuery).1
      · obtain ⟨preserved, found, _⟩ := dutySourceKeepsKeyAndClock r boot (birth + 1) k duty debt born (by omega)
        exact openEarlier k (by omega) preserved found
    rcases lateSourceSettlesFromAlreadyDraining r input boot causal temporal coverage later beforeQuery beforeInstall
      fenced before reader writer sameKey absent born (fun k lo hi =>
        ⟨(inside k lo hi).1, (inside k lo hi).2.1, (inside k lo hi).2.2.1⟩)
      openAt cutover newRun currentAfter grant with delivered | late
    · exact Or.inl delivered
    · exact Or.inr (Or.inr late)

#print axioms alreadyDrainingA2SettlesOfEarlierOpen

/-- Work and refusal duties have durable decisions; neither can become
open again after its decision. -/
theorem alreadyDrainingA2SettlesDurableDuty (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n : Nat} {key : EscalationKey} {duty : DutyId} {id : SessionId} {target : Mode}
    (durable : ∀ parent, duty ≠ .parent parent)
    (opened : DutyOpen (r.state n) key duty) (current : (timed (r.state n)).current key)
    (reader : (world (r.state n)).currentArchitect key id)
    (phase : IssueDrainPhase (r.state n) key.issue .a2 target) :
    DeliveryOutcome r (project r input) n key duty ∨ DutyModeDisposition r n key duty ∨
    LateDutyCutover r (project r input) n key duty := by
  apply alreadyDrainingA2SettlesOfEarlierOpen r input boot causal temporal coverage opened current reader phase
  intro k lo debt stored
  cases duty with
  | work _ => exact workDutyOpenFromKnownSource r boot lo stored opened
  | refusal _ => exact refusalDutyOpenFromDebt r boot lo stored opened
  | parent parent => exact (durable parent rfl).elim

#print axioms alreadyDrainingA2SettlesDurableDuty

/-- Follow a real old native carry through its legacy tenure. If the
observation falls in a reverse drain, its first covered conclusion
determines whether the same duty remains legacy or resumes native service. -/
theorem historicalCarrySettlesLegacyObservation (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n : Nat} {key : EscalationKey} {duty : DutyId} {id : SessionId}
    (current : (timed (r.state n)).current key) (reader : (world (r.state n)).currentArchitect key id)
    (legacyMode : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1 ∨
      IssueDrainPhase (r.state n) key.issue .a1 .a2)
    (openPast : ∀ fence settled old, fence < settled → settled < n →
      IssueFenceAt r key.issue old fence .a2 .a1 → CutoverConclusion r settled key.issue (old + 1) .a2 .a1 false →
      DutyOpen (r.state fence) key duty ∧
      ∀ k, fence < k → k ≤ settled → DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key) :
    DeliveryOutcome r (project r input) n key duty ∨ LegacyCarriedDuty r (project r input) n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  apply historicalCarryThroughLegacyTenure r (project r input) boot configured reader current legacyMode openPast
  intro carried priorEpoch res debt earlier sameKey installed stored held belongs
  rcases legacyMode with legacy | reversing
  · exact Or.inr (Or.inl (runningArchitectHasLegacyDecider r (project r input) boot configured n key id reader current legacy).1)
  · rcases runningDrainYieldsExactConclusionOrOutcome r input boot causal temporal.2.1 coverage n key duty id
      .a1 .a2 current reader reversing with outcome | ⟨fence, settled, old, slot, abort, atDrain, beforeInstall, fenced,
        before, _, within, cutover, after, activeAfter, paid, stillOpen⟩
    · exact Or.inl outcome
    · have carriedBefore : carried < fence := by
        apply Classical.byContradiction
        intro tooLate
        have oldPhase := installed.2.2.1
        by_cases equal : carried = fence
        · subst carried
          cases oldPhase.symm.trans fenced.1
        · have newPhase := (within carried (by omega) (by omega)).2.1
          have impossible := (OpaqueModeDrain.Phase.draining.inj (oldPhase.symm.trans newPhase)).1
          cases impossible
      have kept := (within n atDrain beforeInstall).1
      have sameSlot := Outbox.occupiedReservationsAgree r boot n slot res kept.2.1 held
        (congrArg EscalationKey.issue (kept.2.2.trans belongs.symm))
      subst slot
      rcases carriedSourceSettlesThroughReverseConclusion r input boot causal temporal coverage carriedBefore atDrain
        beforeInstall fenced reader before (fun k lo hi =>
          ⟨(within k lo hi).1, (within k lo hi).2.1, (within k lo hi).2.2.1⟩)
        stored sameKey (fun k lo _ => (stillOpen k lo).1) cutover after activeAfter paid with delivered | retained
      · exact Or.inl delivered
      · exact Or.inr (Or.inr retained)

#print axioms historicalCarrySettlesLegacyObservation

end Engine.V7.Contracts.Proofs.R9ADelivery
