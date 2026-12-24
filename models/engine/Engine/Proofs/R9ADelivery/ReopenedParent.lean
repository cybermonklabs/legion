import Engine.Proofs.R9ADelivery.FrozenHistory
import Engine.Proofs.R9ADelivery.AlreadyDraining
import Engine.Proofs.R9ADelivery.LegacyOwnership
import Engine.Proofs.R9ADelivery.LegacyBirth

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- A closed parent duty cannot enter a frozen cut through another duty
key: the stored source determines the exact parent key. -/
theorem closedParentIsIneligible (s : RuleRunner.State) (parent : ParentDutyKey)
    (closed : ¬ DutyOpen s parent.parent (.parent parent)) :
    NativeDutyDrain.eligible (timed s) parent.parent.issue (.parent parent) = none := by
  cases eligible : NativeDutyDrain.eligible (timed s) parent.parent.issue (.parent parent) with
  | none => rfl
  | some debt =>
    obtain ⟨source, _, _, opened⟩ := NativeDutyDrain.eligibleSource eligible
    change ((timed s).fleet.engine.owed parent).map
      (fun d => (⟨parent.parent, d.owedSince, d.deadline, none⟩ : NativeDutyDrain.Debt)) = some debt at source
    cases stored : (timed s).fleet.engine.owed parent with
    | none => rw [stored] at source; cases source
    | some d =>
      rw [stored] at source
      have same := Option.some.inj source
      subst debt
      exact (closed opened).elim

#print axioms closedParentIsIneligible

/-- The issue-row reflection at a fence cannot itself reopen a parent
duty. It changes neither the run key nor the parent relation. -/
theorem parentOpenAfterModeReflection {f : TimedFleet.State} {issue : IssueId} {row : Issue}
    (found : (NativeDuties.world f).dispatch.issues issue = some row)
    (mode : OpaqueModeDrain.Mode) (epoch : Nat) (parent : ParentDutyKey) (key : EscalationKey)
    (opened : NativeDuties.Open (NativeDrain.reflect f issue row mode epoch) key (.parent parent)) :
    NativeDuties.Open f key (.parent parent) := by
  have oldRow (i : IssueId) (new : Issue)
      (visible : (NativeDuties.world (NativeDrain.reflect f issue row mode epoch)).dispatch.issues i = some new) :
      ∃ old, (NativeDuties.world f).dispatch.issues i = some old ∧ old.key i = new.key i ∧
        (new.active → old.active) := by
    change put (NativeDuties.world f).dispatch.issues issue
      (some { row with stepless := decide (mode = .a2), modeEpoch := epoch }) i = some new at visible
    by_cases same : i = issue
    · subst i
      simp only [put] at visible
      have same := Option.some.inj visible
      subst new
      exact ⟨row, found, rfl, id⟩
    · exact ⟨new, by simpa only [put, same, ite_false] using visible, rfl, id⟩
  obtain ⟨exactKey, ⟨link, p, c, hasParent, hasChild, keyP, keyC, active, unadmitted⟩, debt, undecided, uncancelled⟩ := opened
  obtain ⟨p', hasP, sameP, wasActive⟩ := oldRow parent.parent.issue p hasParent
  obtain ⟨c', hasC, sameC, _⟩ := oldRow parent.child.issue c hasChild
  exact ⟨exactKey, ⟨link, p', c', hasP, hasC, sameP.trans keyP, sameC.trans keyC, wasActive active, unadmitted⟩,
    debt, undecided, uncancelled⟩

#print axioms parentOpenAfterModeReflection

private theorem attachedReflectionIsNativeReflection (f : TimedFleet.State) (issue : IssueId)
    (mode : OpaqueModeDrain.State) (row : Issue)
    (found : (NativeDuties.world f).dispatch.issues issue = some row) :
    RuleRunner.reflectMode f issue mode =
      NativeDrain.reflect f issue row (if RuleRunner.modeIsA2 mode then .a2 else .a1) mode.epoch := by
  let withIssues (table : Table IssueId Issue) : TimedFleet.State :=
    {f with fleet := {f.fleet with engine := {f.fleet.engine with world :=
      {(NativeDuties.world f) with dispatch := {(NativeDuties.world f).dispatch with issues := table}}}}}
  let issues := (NativeDuties.world f).dispatch.issues
  change withIssues (put issues issue ((issues issue).map fun x =>
    {x with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode})) =
    withIssues (put issues issue (some {
      row with
      modeEpoch := mode.epoch
      stepless := decide ((if RuleRunner.modeIsA2 mode then OpaqueModeDrain.Mode.a2 else .a1) = .a2) }))
  have atIssue : issues issue = some row := found
  rw [atIssue]
  cases RuleRunner.modeIsA2 mode <;> rfl

private theorem fenceStepDoesNotOpenParent {s t : RuleRunner.State} {p : Part}
    {issue : IssueId} {target : OpaqueModeDrain.Mode} {parent : ParentDutyKey} {key : EscalationKey}
    (edge : RuleRunner.Step Original s p (.drain (.fence issue target)) t)
    (opened : DutyOpen t key (.parent parent)) : DutyOpen s key (.parent parent) := by
  cases edge
  cases ‹NativeDrain.Step _ _ _ (.fence _ _) _ _›
  exact parentOpenAfterModeReflection (by assumption) _ _ _ _ opened

private theorem attachedStepDoesNotOpenParent {s t : RuleRunner.State} {p : Part}
    {event : OpaqueModeDrain.Event} {parent : ParentDutyKey} {key : EscalationKey}
    (edge : RuleRunner.Step Original s p (.mode event) t)
    (opened : DutyOpen t key (.parent parent)) : DutyOpen s key (.parent parent) := by
  have reflected : ∃ issue mode row,
      (NativeDuties.world s.fleet).dispatch.issues issue = some row ∧
      t.fleet = RuleRunner.reflectMode s.fleet issue mode := by
    cases edge
    expose_names
    obtain ⟨row, found, _, _⟩ := observes
    exact ⟨_, _, row, found, rfl⟩
  obtain ⟨issue, mode, row, found, reflected⟩ := reflected
  change NativeDuties.Open t.fleet key (.parent parent) at opened
  rw [reflected] at opened
  rw [attachedReflectionIsNativeReflection s.fleet issue mode row found] at opened
  exact parentOpenAfterModeReflection found _ _ _ _ opened

theorem actualFenceDoesNotOpenParent (r : Runner Original) {fence issue old : Nat}
    {owner target : OpaqueModeDrain.Mode} {parent : ParentDutyKey} {key : EscalationKey}
    (fenced : IssueFenceAt r issue old fence owner target) (closed : ¬ DutyOpen (r.state fence) key (.parent parent)) :
    ¬ DutyOpen (r.state (fence + 1)) key (.parent parent) := by
  intro opened
  have uniform : r.policy fence = Original := by simp [Runner.policy]
  rcases fenced.2.2 with native | ⟨_, attached⟩
  · have edge := r.nativeStepAt fence _ native (by intro _ h; cases h)
    rw [uniform] at edge
    exact closed (fenceStepDoesNotOpenParent edge opened)
  · have edge := r.nativeStepAt fence _ attached (by intro _ h; cases h)
    rw [uniform] at edge
    exact closed (attachedStepDoesNotOpenParent edge opened)

#print axioms actualFenceDoesNotOpenParent

private theorem finishStepDoesNotOpenParent {s t : RuleRunner.State} {p : Part}
    {issue epoch : Nat} {target : OpaqueModeDrain.Mode} {parent : ParentDutyKey} {key : EscalationKey}
    (edge : RuleRunner.Step Original s p (.drain (.finishSwitch issue epoch target)) t)
    (opened : DutyOpen t key (.parent parent)) : DutyOpen s key (.parent parent) := by
  cases edge
  cases ‹NativeDrain.Step _ _ _ (.finishSwitch _ _ _) _ _›
  exact parentOpenAfterModeReflection (by assumption) _ _ _ _ opened

private theorem abortStepDoesNotOpenParent {s t : RuleRunner.State} {p : Part}
    {issue epoch : Nat} {parent : ParentDutyKey} {key : EscalationKey}
    (edge : RuleRunner.Step Original s p (.drain (.abortSwitch issue epoch)) t)
    (opened : DutyOpen t key (.parent parent)) : DutyOpen s key (.parent parent) := by
  cases edge
  cases ‹NativeDrain.Step _ _ _ (.abortSwitch _ _) _ _›
  exact parentOpenAfterModeReflection (by assumption) _ _ _ _ opened

theorem actualConclusionDoesNotOpenParent (r : Runner Original) {m issue epoch : Nat}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool} {parent : ParentDutyKey} {key : EscalationKey}
    (concluded : CutoverConclusion r m issue epoch owner target abort)
    (closed : ¬ DutyOpen (r.state m) key (.parent parent)) :
    ¬ DutyOpen (r.state (m + 1)) key (.parent parent) := by
  intro opened
  have uniform : r.policy m = Original := by simp [Runner.policy]
  rcases concluded.2.1 with native | ⟨_, attached⟩
  · cases abort
    · change r.event m = .drain (.finishSwitch issue epoch target) at native
      have edge := r.nativeStepAt m _ native (by intro _ h; cases h)
      rw [uniform] at edge
      exact closed (finishStepDoesNotOpenParent edge opened)
    · change r.event m = .drain (.abortSwitch issue epoch) at native
      have edge := r.nativeStepAt m _ native (by intro _ h; cases h)
      rw [uniform] at edge
      exact closed (abortStepDoesNotOpenParent edge opened)
  · have edge := r.nativeStepAt m _ attached (by intro _ h; cases h)
    rw [uniform] at edge
    exact closed (attachedStepDoesNotOpenParent edge opened)

#print axioms actualConclusionDoesNotOpenParent

/-- Reopening eligibility cannot manufacture an old snapshot for a
parent duty that was ineligible at the native fence. -/
theorem reopenedParentHasNoOldTypedRows (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence last issue old : Nat} {parent : ParentDutyKey}
    (fenced : IssueFenceAt r issue old fence .a2 .a1)
    (ineligible : NativeDutyDrain.eligible (timed (r.state fence)) issue (.parent parent) = none)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) issue .a2 .a1)
    (epochs : ∀ k, fence < k → k ≤ last →
      ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = old + 1) :
    ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.proposals (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.dispositions (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.successors (issue, old, .parent parent) = none := by
  intro k lo hi
  obtain ⟨empty, _, rest⟩ := freshDrainHasNoRows r boot configured fenced (.parent parent)
    (fun _ => ineligible) (fun different _ => by cases different) draining epochs k lo hi
  exact ⟨empty, rest⟩

#print axioms reopenedParentHasNoOldTypedRows

theorem reverseDrainHasNoParentRows (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence last issue old : Nat} {parent : ParentDutyKey}
    (fenced : IssueFenceAt r issue old fence .a1 .a2)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) issue .a1 .a2)
    (epochs : ∀ k, fence < k → k ≤ last →
      ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = old + 1) :
    ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.legacyWorkerCuts (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.proposals (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.dispositions (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.successors (issue, old, .parent parent) = none :=
  freshDrainHasNoRows r boot configured fenced (.parent parent) (fun different => by cases different)
    (fun _ empty => by simpa only [NativeDutyDrain.State.fence] using empty) draining epochs

#print axioms reverseDrainHasNoParentRows

/-- A parent duty that reopens after being ineligible at an A2 fence
keeps its source at the installing edge. A1 takes it by the last-opening
rule; an abort to A2 invokes native service on that source. -/
theorem reopenedParentFollowsActualConclusion (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n fence reopened settled old id : Nat} {key : EscalationKey} {parent : ParentDutyKey}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt} {abort : Bool}
    (afterFence : fence < reopened) (beforeQuery : reopened < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) key old res)
    (ineligible : NativeDutyDrain.eligible (timed (r.state fence)) key.issue (.parent parent) = none)
    (reader : (world (r.state n)).currentArchitect key id)
    (lastOpening : LastDutyOpening r reopened (settled + 1) key (.parent parent) debt)
    (during : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a2 .a1 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧ (timed (r.state k)).current key)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 .a1 abort)
    (installed : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (current : (timed (r.state (settled + 1))).current key)
    (grant : res.route = .alreadyWorking ∨ ∃ result, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed result)) :
    let b := project r input
    if abort then DeliveryOutcome r b n key (.parent parent) ∨
      InstalledNativeDutySettlement r b (settled + 1) key (.parent parent) (old + 2) res debt
    else LegacyOwnsDeliveryDuty r b n key (.parent parent) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let b := project r input
  have epoch (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (during k lo hi).2.2.1
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (during k lo hi).2.1
  have fromOpening := lastOpening.2.2.1
  have sameKey := lastOpening.2.2.2.1
  have atConclusion := sourceDebtStaysInsideDrain r boot configured (duty := .parent parent) fromOpening sameKey
    (show reopened + 1 ≤ settled by omega) (fun k lo hi => phase k (by omega) (by omega))
  have atInstall := (conclusionKeepsDutySource r cutover (.parent parent)).trans atConclusion
  have openAtInstall := (lastOpening.2.2.2.2 _ (by omega) (Nat.le_refl _)).1
  cases abort with
  | true =>
    rcases fairInstalledNativeDelivery r input boot causal temporal coverage fenced (by omega) beforeInstall reader
      phase cutover rfl installed current grant openAtInstall atInstall with delivered | resumed
    · exact Or.inl (installedOutcomeAlsoDischargesEarlierDuty r input boot causal fenced (by omega) phase cutover delivered)
    · exact Or.inr resumed
  | false =>
    have blank := freshDrainHasNoRows r boot configured fenced (.parent parent)
      (fun _ => ineligible) (fun different _ => by cases different) phase epoch
    exact untabledOpeningTakesLegacyInstall r b boot configured afterFence beforeQuery beforeInstall fenced before
      lastOpening blank during cutover rfl installed current

#print axioms reopenedParentFollowsActualConclusion

/-- A fence that captures no open parent duty cannot reopen it itself.
The last opening is an actual later edge and retains the original clock
through conclusion, not just through the observation. -/
theorem parentLastOpeningAfterA2Fence (r : Runner Original) (boot : Boots r)
    {n fence settled old : Nat} {parent : ParentDutyKey}
    (afterFence : fence < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r parent.parent.issue old fence .a2 .a1)
    (closed : ¬ DutyOpen (r.state fence) parent.parent (.parent parent))
    (staysOpen : ∀ k, n ≤ k → k ≤ settled + 1 → DutyOpen (r.state k) parent.parent (.parent parent)) :
    ∃ opened debt, fence < opened ∧ opened < n ∧
      LastDutyOpening r opened (settled + 1) parent.parent (.parent parent) debt := by
  have closedAfter := actualFenceDoesNotOpenParent r fenced closed
  have openAtQuery := staysOpen n (Nat.le_refl _) (by omega)
  obtain ⟨opening, after, debt, atQuery⟩ := dutyHasLastOpeningAfterClosedCut r boot
    (show fence + 1 ≤ n by omega) closedAfter openAtQuery
  have openedBefore := atQuery.1
  refine ⟨opening, debt, by omega, openedBefore,
    lastDutyOpeningOfForwardRun r boot (by omega) atQuery.2.1 atQuery.2.2.1 atQuery.2.2.2.1 ?_⟩
  intro k lo hi
  by_cases query : n ≤ k
  · exact staysOpen k query hi
  · exact (atQuery.2.2.2.2 k lo (by omega)).1

#print axioms parentLastOpeningAfterA2Fence

/-- The caller supplies real openness from the observation forward, not
a historical assumption that an existing parent source was always open. -/
theorem closedFenceParentFollowsActualConclusion (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n fence settled old id : Nat} {parent : ParentDutyKey}
    {res : Admission.Reservation} {abort : Bool}
    (afterFence : fence < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r parent.parent.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) parent.parent old res)
    (closed : ¬ DutyOpen (r.state fence) parent.parent (.parent parent))
    (reader : (world (r.state n)).currentArchitect parent.parent id)
    (staysOpen : ∀ k, n ≤ k → k ≤ settled + 1 → DutyOpen (r.state k) parent.parent (.parent parent))
    (during : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) parent.parent (old + 1) res ∧ IssueDrainPhase (r.state k) parent.parent.issue .a2 .a1 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) parent.parent.issue).epoch = old + 1 ∧
      (timed (r.state k)).current parent.parent)
    (cutover : CutoverConclusion r settled parent.parent.issue (old + 1) .a2 .a1 abort)
    (installed : CutoverRunAt (r.state (settled + 1)) parent.parent (if abort then old + 2 else old + 1) res)
    (current : (timed (r.state (settled + 1))).current parent.parent)
    (grant : res.route = .alreadyWorking ∨ ∃ result, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed result)) :
    let key := parent.parent
    let b := project r input
    if abort then DeliveryOutcome r b n key (.parent parent) ∨
      ∃ debt, InstalledNativeDutySettlement r b (settled + 1) key (.parent parent) (old + 2) res debt
    else LegacyOwnsDeliveryDuty r b n key (.parent parent) := by
  obtain ⟨opening, debt, openedLater, beforeQuery, through⟩ :=
    parentLastOpeningAfterA2Fence r boot afterFence beforeInstall fenced closed staysOpen
  have follows := reopenedParentFollowsActualConclusion r input boot causal temporal coverage openedLater
    beforeQuery beforeInstall fenced before (closedParentIsIneligible _ parent closed) reader through
    during cutover installed current grant
  cases abort
  · exact follows
  · rcases follows with delivered | resumed
    · exact Or.inl delivered
    · exact Or.inr ⟨debt, resumed⟩

#print axioms closedFenceParentFollowsActualConclusion

/-- A parent's last reopening in installed A1 is the assignment edge even
when the source was written under an earlier owner. -/
theorem parentReopenedInActiveLegacyHasOwner (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n handoff epoch opened : Nat} {parent : ParentDutyKey}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (afterHandoff : handoff < opened)
    (initialSwitch : CutoverConclusion r handoff parent.parent.issue epoch .a2 .a1 false)
    (initialRun : CutoverRunAt (r.state (handoff + 1)) parent.parent epoch res)
    (opening : LastDutyOpening r opened n parent.parent (.parent parent) debt)
    (active : ((r.state (opened + 1)).native.drain.ledger (timed (r.state (opened + 1))) parent.parent.issue).phase =
      .active .a1)
    (observedOwner : LegacyDeciderOwns r n parent.parent)
    (tenure : ∀ k, handoff < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current parent.parent ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) parent.parent.issue).phase ≠ .active .a2) :
    LegacyOwnsDeliveryDuty r b n parent.parent (.parent parent) := by
  have afterOpening := opening.1
  obtain ⟨owner, assignment⟩ := openingInActiveLegacyHasEntry r boot configured afterHandoff initialSwitch initialRun
    active (fun k lo hi => ⟨(tenure k lo (by omega)).1, (tenure k lo (by omega)).2.1⟩) (by
      intro e previous target abort conclusion
      exact actualConclusionDoesNotOpenParent r conclusion opening.2.1
        (opening.2.2.2.2 (opened + 1) (by omega) (by omega)).1)
  refine legacyOwnsDeliveryOfExactEntry r b boot (entry := opened + 1) (owned := n) (by omega) (Nat.le_refl _)
    owner (by omega) opening (Or.inl assignment) ⟨observedOwner, Or.inl rfl⟩ initialRun.2.2 ?_
  intro k lo hi
  have afterEntry : opened + 1 ≤ k := by
    simpa only [Nat.min_eq_left (show opened + 1 ≤ n by omega)] using lo
  exact tenure k (by omega) hi

#print axioms parentReopenedInActiveLegacyHasOwner

end Engine.V7.Contracts.Proofs.R9ADelivery
