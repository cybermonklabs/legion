import Engine.Proofs.R9A.AlternatingRecovery

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def CommitAskTag (event : TimedFleet.Event) : Prop :=
  ∃ id, event = .base (.engine (.engine (.commitAsk id)))

private def EnqueueTag (event : TimedFleet.Event) : Prop :=
  ∃ id duty, event = .base (.work (.enqueue id duty))

private def ServiceTag (event : TimedFleet.Event) : Prop :=
  DaemonHandler event ∨ DispatchHandler event ∨ CommitAskTag event ∨ EnqueueTag event

private theorem fleetServiceLabel {label : RuleRunner.Event} {event : TimedFleet.Event}
    (actual : timedEvent label = some event) (service : ServiceTag event) :
    label = .fleet event ∨ label = .gap (.fleet event) := by
  cases label <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj actual))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun t => RuleRunner.Event.gap (.fleet t)) (Option.some.inj actual))
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at actual
    subst event
    simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case dutyInput duty id =>
    cases duty <;> try contradiction
    have same := Option.some.inj actual
    subst event
    simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case duties e =>
    cases e <;> try contradiction
    all_goals try (cases ‹NativeDuties.Duty› <;> try contradiction)
    all_goals
      have same := Option.some.inj actual
      subst event
      simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  all_goals
    have same := Option.some.inj actual
    subst event
    simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service

private theorem onlyTimedGap {s t : RuleRunner.State} {part label event}
    (hasGap : ∃ cursor, s.gap = some cursor) (move : RuleRunner.Step Original s part label t)
    (seen : timedEvent label = some event) (service : ServiceTag event) : TimedFleet.Step s.fleet part event t.fleet := by
  rcases fleetServiceLabel seen service with rfl | rfl
  · obtain ⟨cursor, found⟩ := hasGap
    cases move <;>
      (have absent : s.gap = none := by assumption
       cases found.symm.trans absent)
  · cases move
    case gapDropChildFailureDuty =>
      cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private abbrev grantSlot : Admission.Reservation := ⟨3, ⟨0, 0⟩, ⟨1, 0⟩, .needsGrant⟩
private abbrev rootIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

private structure QuietFleet (f : TimedFleet.State) : Prop where
  noTicket : ∀ id, f.starts id = none
  release : f.fleet.release = .ready 1
  capacityFull : f.fleet.occupied.length = f.fleet.engine.capacity
  held : f.fleet.occupied = [grantSlot]
  grants : f.fleet.grants = put (fun _ => none) 3 (some grantSlot)
  replied : f.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩)
  issue : f.fleet.engine.world.dispatch.issues 0 = some rootIssue
  noParent : ∀ i, f.fleet.engine.world.dispatch.parents i = none
  noAttempt : ∀ id, f.fleet.engine.world.daemon.attempts id = none
  noWork : ∀ i req, f.fleet.engine.world.dispatch.work i req = none
  noWorkRequest : ∀ id, f.fleet.workRequests id = none
  noTerminalRequest : ∀ id, f.fleet.finalRequests id = none
  noObligation : ∀ id, f.fleet.engine.world.dispatch.obligations id = none
  noReport : ∀ id, f.fleet.engine.world.agents.reports id = none
  noAsk : ∀ id, f.fleet.engine.world.agents.personAskIntents id = none
  noWait : ∀ i, f.fleet.engine.world.daemon.personWaits i = none
  noPending : ∀ k, f.fleet.engine.pending k = none
  noChoice : ∀ k, f.fleet.engine.parentChoices k = none
  noParentDecision : ∀ k, f.fleet.engine.decisions k = none
  noOwed : ∀ k, f.fleet.engine.owed k = none

private structure QuietWork (f : TimedFleet.State) : Prop where
  noParent : ∀ i, f.fleet.engine.world.dispatch.parents i = none
  noWorkRequest : ∀ id, f.fleet.workRequests id = none
  noObligation : ∀ id, f.fleet.engine.world.dispatch.obligations id = none
  noReport : ∀ id, f.fleet.engine.world.agents.reports id = none
  noAsk : ∀ id, f.fleet.engine.world.agents.personAskIntents id = none
  noWait : ∀ i, f.fleet.engine.world.daemon.personWaits i = none
  noPending : ∀ k, f.fleet.engine.pending k = none
  noChoice : ∀ k, f.fleet.engine.parentChoices k = none
  noParentDecision : ∀ k, f.fleet.engine.decisions k = none
  noOwed : ∀ k, f.fleet.engine.owed k = none

private theorem QuietFleet.work {f : TimedFleet.State} (quiet : QuietFleet f) : QuietWork f :=
  ⟨quiet.noParent, quiet.noWorkRequest, quiet.noObligation, quiet.noReport, quiet.noAsk,
    quiet.noWait, quiet.noPending, quiet.noChoice, quiet.noParentDecision, quiet.noOwed⟩

private theorem quietTail (merge : OpaqueMerge.State) (n : Nat) : QuietFleet (timed ((alternatingSettledTail merge).state n)) := by
  let f := timed ((alternatingSettledTail merge).state n)
  have facts := alternatingCutFacts merge n
  let f' : TimedFleet.State := { f with fleet := alternatingFleet merge }
  have noParents : ∀ i, f'.fleet.engine.world.dispatch.parents i = none := by
    intro i
    change put (fun _ => none) 0 none i = none
    simp [put]
  have quiet : QuietFleet f' := ⟨facts.noStart, rfl, rfl, rfl, rfl, rfl, rfl, noParents, fun _ => rfl,
    fun _ _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl,
    fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl⟩
  have same : f' = f := by
    change { f with fleet := alternatingFleet merge } = f
    rw [← facts.sameFleet]
  change QuietFleet f
  rw [← same]
  exact quiet

private theorem vacant {α : Type} {o : Option α} {a : α} (noneAt : o = none) (found : o = some a) : False := by
  rw [noneAt] at found
  cases found

private theorem noAdmission {f : TimedFleet.State} {part : Part} {e : Admission.Action} {t : Admission.State}
    (quiet : QuietFleet f) (service : ServiceTag (.base (.admission e)))
    (move : Admission.Step f.fleet.admission part e t) : False := by
  cases move <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case reserve =>
    have full := quiet.capacityFull
    have room : f.fleet.occupied.length < f.fleet.engine.capacity := by assumption
    rw [full] at room
    exact (Nat.lt_irrefl _) room
  case answer =>
    expose_names
    have same : id = 3 := by
      apply Classical.byContradiction
      intro different
      change f.fleet.grants id = some r at sent
      rw [quiet.grants] at sent
      simp [put, different] at sent
    subst id
    cases quiet.replied.symm.trans unanswered
  case release =>
    expose_names
    change r ∈ f.fleet.occupied at held
    rw [quiet.held] at held
    have same : r = grantSlot := List.mem_singleton.mp held
    subst r
    rcases reason with ⟨why, refused⟩ | ⟨x, atIssue, bad⟩
    · cases quiet.replied.symm.trans refused
    · have exactRow : rootIssue = x := Option.some.inj (quiet.issue.symm.trans atIssue)
      subst x
      simp at bad
      exact bad rfl

private theorem noTimedEngine {f : TimedFleet.State} {part : Part} {e : Engine.V7.Action} {t : Engine.V7.State}
    (quiet : QuietWork f) (service : ServiceTag (.base (.engine e)))
    (move : Engine.V7.Step f.fleet.engine part e t) : False := by
  cases move <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case engine =>
    cases ‹Move _ _ _ _› <;> try solve | simp at service
    case wakePersonWait => exact vacant (quiet.noWait _) (by assumption)
    case nudgeArchitect => exact vacant (quiet.noObligation _) (by assumption)
    case commitAsk => exact vacant (quiet.noAsk _) (by assumption)
  case overdueChild =>
    have parent := ‹ParentDutyKey.current _ _›.1
    cases (quiet.noParent _).symm.trans parent
  case reportRepeatedFailure =>
    have parent := ‹ParentDutyKey.current _ _›.1
    cases (quiet.noParent _).symm.trans parent
  case commitDuty => exact vacant (quiet.noPending _) (by assumption)
  case refuseStaleDuty => exact vacant (quiet.noPending _) (by assumption)
  case rearmDuty => exact vacant (quiet.noPending _) (by assumption)
  case commitParentChoice => exact vacant (quiet.noChoice _) (by assumption)
  case cancelParentChoice =>
    have no : ∀ k, (f.fleet.engine.owed k).isSome = false := by intro k; rw [quiet.noOwed]; rfl
    have impossible := (no _).symm.trans ‹(f.fleet.engine.owed _).isSome = true›
    cases impossible
  case commitParentEffect => exact vacant (quiet.noParentDecision _) (by assumption)
  case stopForChild => exact vacant (quiet.noChoice _) (by assumption)

private theorem noWorkExchange {f : TimedFleet.State} {part : Part} {e : WorkAction} {t : WorkState}
    (quiet : QuietWork f) (service : ServiceTag (.base (.work e))) (move : WorkStep f.fleet.work part e t) : False := by
  cases move <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case enqueue =>
    expose_names
    cases duty with
    | deliver report =>
      obtain ⟨reportRow, x, present, _⟩ := ‹(DispatchDuty.deliver report).effect.ready _›
      cases (quiet.noReport report).symm.trans present
    | commit obligation decision =>
      obtain ⟨owed, _, _, present, _⟩ := ‹(DispatchDuty.commit obligation decision).effect.ready _›
      cases (quiet.noObligation obligation).symm.trans present
  all_goals exact vacant (quiet.noWorkRequest _) (by assumption)

private theorem noTimedMove {s t : TimedFleet.State} {part : Part} {e : TimedFleet.Event}
    (quiet : QuietFleet s) (service : ServiceTag e) (step : TimedFleet.Step s part e t) : False := by
  cases step <;> try solve | simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case base =>
    cases ‹Fleet.Step _ _ _ _› <;> try solve | simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
    case admission => exact noAdmission quiet service (by assumption)
    case engine => exact noTimedEngine quiet.work service (by assumption)
    case work => exact noWorkExchange quiet.work service (by assumption)
    case terminal =>
      cases ‹TerminalStep _ _ _ _› <;> try solve | simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
      all_goals exact vacant (quiet.noTerminalRequest _) (by assumption)
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ (.workerIntent _ _) _›
    exact vacant (quiet.noWork _ _) (by assumption)
  case send => expose_names; exact vacant (quiet.noTicket id) pending.1
  case timeout => expose_names; exact vacant (quiet.noTicket id) pending.1
  case retire => expose_names; exact vacant (quiet.noTicket id) pending.1
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    cases quiet.release.symm.trans (by assumption : s.fleet.release = .active _)

/-- A full timed service tag on the empty alternating tail cannot be
selected: the concrete prerequisite read fails before fairness matters. -/
theorem alternatingFleetServices (merge : OpaqueMerge.State) (n : Nat) {part label event next}
    (actual : RuleRunner.Step Original ((alternatingSettledTail merge).state n) part label next)
    (seen : timedEvent label = some event)
    (tag : DaemonHandler event ∨ DispatchHandler event ∨ CommitAskTag event ∨ EnqueueTag event) : False :=
  noTimedMove (quietTail merge n) tag (onlyTimedGap (alternatingCutFacts merge n).anyGap actual seen tag)

#print axioms alternatingFleetServices

private theorem alternatingTimedFamily (merge : OpaqueMerge.State) {part : Part} {selects : RuleRunner.Event → Prop}
    (matched : ∀ label, selects label → ∃ e, timedEvent label = some e ∧ ServiceTag e) :
    Services (alternatingSettledTail merge) part selects := by
  intro n recurring
  obtain ⟨m, _, label, after, selected, step, _⟩ := recurring n (Nat.le_refl _)
  have policy : (alternatingSettledTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at step
  obtain ⟨event, known, tag⟩ := matched label selected
  exact (alternatingFleetServices merge m step known tag).elim

private theorem alternatingAttachedBoot (merge : OpaqueMerge.State) :
    Services (alternatingSettledTail merge) .dispatch (· = .mode .boot) := by
  intro n recurring
  obtain ⟨m, _, label, next, known, step, _⟩ := recurring n (Nat.le_refl _)
  subst label
  have attached {s t : RuleRunner.State} {p : Part} {rules : Rules}
      (step : RuleRunner.Step rules s p (.mode .boot) t) : ∃ i, s.modeIssue = some i := by
    cases step
    exact ⟨_, by assumption⟩
  obtain ⟨_, bound⟩ := attached step
  cases (alternatingCutFacts merge m).noAttached.symm.trans bound

private theorem alternatingNativeNeeds (merge : OpaqueMerge.State) {p selects}
    (need : FairContinuation.NativeNeed p selects) : Services (alternatingSettledTail merge) p selects := by
  cases need with
  | daemonTimed event authorized =>
    exact alternatingTimedFamily merge (fun _ known => ⟨event, known, Or.inl authorized⟩)
  | dispatchTimed event authorized =>
    exact alternatingTimedFamily merge (fun _ known => ⟨event, known, Or.inr (Or.inl authorized)⟩)
  | start key => exact alternatingArchitectService merge key
  | enqueue duty =>
    exact alternatingTimedFamily merge (by rintro _ ⟨id, known⟩; exact ⟨_, known, Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩))⟩)
  | endObsolete id => exact (alternatingRetirementServices merge id 0).2.1
  | retry id => exact alternatingRequestService merge .daemon (.retry id)
  | receive id => exact alternatingRequestService merge .daemon (.receive id)
  | reconnect => exact (alternatingRecoveryService merge).1
  | expire id => exact alternatingQueueService merge id
  | workerDue id since => exact (alternatingWorkerServices merge id since).1
  | workerExhaust id => exact (alternatingWorkerServices merge id 0).2.1
  | silent owed attempt => exact (alternatingRetirementServices merge attempt owed).2.2
  | cancel i attempt => exact (alternatingDrainCancellationServices merge i attempt).2
  | retire id => exact (alternatingRetirementServices merge id 0).1
  | recoverReady id => exact (alternatingSavedReadyServices merge id).1
  | retireReady id => exact (alternatingSavedReadyServices merge id).2
  | carriedWorkerNudge attempt owed =>
    intro n recurring
    obtain ⟨m, _, label, next, chosen, move, _⟩ := recurring n (Nat.le_refl _)
    subst label
    have absent := alternatingNoWorkerCancellation merge m attempt
    cases move
    expose_names
    obtain ⟨_, recorded, _⟩ := allowed
    cases absent.symm.trans recorded
  | commitAsk id => exact alternatingTimedFamily merge (fun _ known => ⟨_, known, Or.inr (Or.inr (Or.inl ⟨id, rfl⟩))⟩)
  | session attempt seq => exact (alternatingFinalizationServices merge ⟨0, 0, 0⟩ .rejected attempt seq).2.2
  | workerSource attempt since => exact (alternatingWorkerServices merge attempt since).2.2
  | finalized key result => exact (alternatingFinalizationServices merge key result 0 0).1
  | publishFinal key result => exact (alternatingFinalizationServices merge key result 0 0).2.1
  | drainBoot i => exact (alternatingRecoveryService merge).2 i
  | attachedBoot => exact alternatingAttachedBoot merge
  | choice key => exact alternatingChoiceService merge key
  | authorizeCancel i id => exact (alternatingDrainCancellationServices merge i id).1
  | publishReply id => exact alternatingRequestService merge .dispatch (.publish id)

/-- The concrete alternating run takes its exact recurring recovery
selectors. The other selectors have no recurring applicable action in
the tail; the prefix separately handles the real grant and release end. -/
theorem alternatingTailTemporal (merge : OpaqueMerge.State) : Temporal (alternatingSettledTail merge) := by
  apply FairContinuation.temporalOfServices (alternatingNativeNeeds merge) (alternatingScopedServices merge)
  · intro part action _
    exact alternatingSenderServices merge part action
  · exact alternatingDutyServices merge
  · intro n
    exact (alternatingCutFacts merge n).noAttached.trans (alternatingCutFacts merge 0).noAttached.symm
  · exact (alternatingTailFacts merge).2
  · exact alternatingReleaseOperator merge

theorem alternatingTemporal (merge : OpaqueMerge.State) :
    Temporal ((alternatingPrefix merge).join (alternatingSettledTail merge) rfl rfl rfl) :=
  (alternatingPrefix merge).temporalJoin (alternatingSettledTail merge) rfl rfl rfl
    (alternatingPrefixCarriesRelease merge) (alternatingTailTemporal merge)

/-- Separate fair reconnect and drain recovery do not imply joint launch
availability, even from configured boot on an exact causal input tape. -/
theorem fairAlternationCanLackJointAvailability (merge : OpaqueMerge.State) :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      ¬ JointLaunchAvailability r (project r input) (.architect ⟨0, 0⟩) := by
  have causal := alternatingCausalInputs merge
  have missing := alternatingRecoveryRefutesJointAvailability merge
  refine ⟨_, _, ?_, causal, alternatingTemporal merge, missing⟩
  refine ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor tracked
    exact (Option.some.inj tracked).symm
  · intro cursor impossible
    cases impossible

#print axioms fairAlternationCanLackJointAvailability

#print axioms alternatingTailTemporal
#print axioms alternatingTemporal

private theorem retirementQuietWork (merge : OpaqueMerge.State) (n : Nat) :
    QuietWork (timed ((retirementIdleTail merge).state n)) := by
  let f := timed ((retirementIdleTail merge).state n)
  let base : TimedFleet.State := { f with fleet := retirementIdleFleet merge }
  have noParents (i : Nat) : base.fleet.engine.world.dispatch.parents i = none := by
    change put (fun _ => none) 0 none i = none
    simp [put]
  have same : base = f := by
    change { f with fleet := retirementIdleFleet merge } = f
    rw [← retirementFleetFrame merge n]
  have quiet : QuietWork base := ⟨noParents, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl,
    fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl⟩
  change QuietWork f
  rw [← same]
  exact quiet

private theorem retirementNoAdmission (merge : OpaqueMerge.State) (n : Nat) {p e t}
    (service : ServiceTag (.base (.admission e)))
    (move : Admission.Step (fleet ((retirementIdleTail merge).state n)).admission p e t) : False := by
  let f := fleet ((retirementIdleTail merge).state n)
  have frame : f = retirementIdleFleet merge := retirementFleetFrame merge n
  cases move <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case reserve =>
    expose_names
    change f.admission.candidate i x route at eligible
    rw [frame] at eligible
    exact retirementFleetCannotReserve merge i x route eligible
  case answer =>
    expose_names
    change f.grants id = some r at sent
    rw [frame] at sent
    have exactId : id = 3 := by
      apply Classical.byContradiction
      intro different
      change put (fun _ => none) 3 _ id = some r at sent
      simp [put, different] at sent
    subst id
    change f.grantReplies 3 = none at unanswered
    rw [frame] at unanswered
    cases unanswered
  case release =>
    expose_names
    change r ∈ f.occupied at held
    rw [frame] at held
    cases held

private theorem retirementTerminalAlreadyAnswered (merge : OpaqueMerge.State) (n id : Nat) (req : TerminalRequest)
    (sent : (fleet ((retirementIdleTail merge).state n)).finalRequests id = some req)
    (waiting : (fleet ((retirementIdleTail merge).state n)).finalReplies id = none) : False := by
  rw [retirementFleetFrame] at sent waiting
  have same : id = 2 := by
    apply Classical.byContradiction
    intro other
    change put (fun _ => none) 2 _ id = some req at sent
    simp [put, other] at sent
  subst id
  cases waiting

private theorem retirementNoTimedMove (merge : OpaqueMerge.State) (n : Nat) {t : TimedFleet.State} {p e}
    (service : ServiceTag e)
    (step : TimedFleet.Step (timed ((retirementIdleTail merge).state n)) p e t) : False := by
  let f := timed ((retirementIdleTail merge).state n)
  have frame : f.fleet = retirementIdleFleet merge := retirementFleetFrame merge n
  have quiet := retirementQuietWork merge n
  cases step <;> try solve | simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case base =>
    cases ‹Fleet.Step _ _ _ _› <;> try solve | simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
    case admission => exact retirementNoAdmission merge n service (by assumption)
    case engine => exact noTimedEngine quiet service (by assumption)
    case work => exact noWorkExchange quiet service (by assumption)
    case terminal =>
      cases ‹TerminalStep _ _ _ _› <;> try solve | simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
      all_goals exact retirementTerminalAlreadyAnswered merge n _ _ (by assumption) (by assumption)
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    expose_names
    obtain ⟨res, held, _⟩ := gate.2
    change res ∈ f.fleet.occupied at held
    rw [frame] at held
    cases held
  case send | timeout | retire => exact retirementIdleNoPending merge n _ _ (by assumption)
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    have ready : f.fleet.release = .ready 2 := by rw [frame]; rfl
    cases ready.symm.trans (by assumption : f.fleet.release = .active _)

private theorem retirementTimedFamily (merge : OpaqueMerge.State) {p selects}
    (matched : ∀ label, selects label → ∃ e, timedEvent label = some e ∧ ServiceTag e) :
    Services (retirementIdleTail merge) p selects := by
  intro n recurring
  obtain ⟨m, _, label, _, selected, step, _⟩ := recurring n (Nat.le_refl _)
  have policy : (retirementIdleTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at step
  obtain ⟨event, seen, tag⟩ := matched label selected
  exact (retirementNoTimedMove merge m tag (onlyTimedGap (retirementIdleHasGap merge m) step seen tag)).elim

theorem retirementIdleTemporal (merge : OpaqueMerge.State) : Temporal (retirementIdleTail merge) := by
  apply FairContinuation.temporalOfServices
    (retirementIdleNativeServices merge (retirementTimedFamily merge)) (retirementIdleScopedServices merge)
  · intro p action _
    exact retirementIdleSenderServices merge p action
  · exact retirementIdleDutyServices merge
  · intro n
    exact (retirementIdleNoAttachment merge n).trans (retirementIdleNoAttachment merge 0).symm
  · exact retirementIdleClockRuns merge
  · exact retirementIdleServicesReleaseOperator merge

theorem retirementCounterexampleTemporal (merge : OpaqueMerge.State) :
    Temporal (retirementCounterexampleRun merge) :=
  (retirementPrefix merge).temporalJoin _ rfl rfl rfl (retirementPrefixCarriesRelease merge)
    ((retirementCleanup merge).temporalJoin _ rfl rfl rfl (retirementCleanupCarriesRelease merge)
      (retirementIdleTemporal merge))

theorem retirementCounterexampleRefutesReleaseGap (merge : OpaqueMerge.State) (input : InputTrace) :
    ¬ ReleaseGap (retirementCounterexampleRun merge) (project (retirementCounterexampleRun merge) input) :=
  retirementPrefixRefutesReleaseGap merge input _ rfl rfl rfl

theorem fairRetirementRefutesStagedReleaseGap (merge : OpaqueMerge.State) :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      ¬ ReleaseGap r (project r input) :=
  ⟨retirementCounterexampleRun merge, retirementCounterexampleInputs merge,
    retirementCounterexampleBoot merge, retirementCounterexampleCausal merge,
    retirementCounterexampleTemporal merge, retirementCounterexampleRefutesReleaseGap merge _⟩

theorem notCertifiedStagedReleaseGap : ¬ CertifiedOriginal Temporal (fun r b => ReleaseGap r b) := by
  intro certified
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  obtain ⟨r, input, boot, causal, temporal, missing⟩ := fairRetirementRefutesStagedReleaseGap merge
  exact missing (certified r input boot causal temporal)

#print axioms fairRetirementRefutesStagedReleaseGap
#print axioms notCertifiedStagedReleaseGap
#print axioms retirementIdleTemporal
#print axioms retirementCounterexampleTemporal
#print axioms retirementCounterexampleRefutesReleaseGap

end Engine.V7.Contracts.Proofs.R9A
