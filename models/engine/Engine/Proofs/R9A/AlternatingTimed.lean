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

private theorem quietTail (merge : OpaqueMerge.State) (n : Nat) : QuietFleet (timed ((alternatingSettledTail merge).state n)) := by
  let f := timed ((alternatingSettledTail merge).state n)
  have facts := alternatingCutFacts merge n
  let f' : TimedFleet.State := { f with fleet := alternatingFleet merge }
  have quiet : QuietFleet f' := ⟨facts.noStart, rfl, rfl, rfl, rfl, rfl, rfl, fun _ => rfl, fun _ => rfl,
    fun _ _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl,
    fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl⟩
  have same : f' = f := by
    change { f with fleet := alternatingFleet merge } = f
    rw [← facts.sameFleet]
  exact same ▸ quiet

private theorem noAdmission {f : TimedFleet.State} {part : Part} {e : Admission.Action} {t : Admission.State}
    (quiet : QuietFleet f) (service : ServiceTag (.base (.admission e)))
    (move : Admission.Step f.fleet.admission part e t) : False := by
  cases move <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case reserve =>
    have full := quiet.capacityFull
    exact (Nat.not_lt_of_ge full.symm.le) (by assumption)
  case answer =>
    expose_names
    have same : id = 3 := by
      by_contra different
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

private theorem noTimedEngine {f : TimedFleet.State} {part : Part} {e : Engine.V7.Action} {t : Engine.V7.State}
    (quiet : QuietFleet f) (service : ServiceTag (.base (.engine e)))
    (move : Engine.V7.Step f.fleet.engine part e t) : False := by
  cases move <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case engine =>
    cases ‹Move _ _ _ _› <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
    case wakePersonWait => exact (Option.noConfusion ((quiet.noWait _).symm.trans (by assumption)) : False)
    case nudgeArchitect => exact (Option.noConfusion ((quiet.noObligation _).symm.trans (by assumption)) : False)
    case commitAsk => exact (Option.noConfusion ((quiet.noAsk _).symm.trans (by assumption)) : False)
  case overdueChild =>
    have parent := ‹ParentDutyKey.current _ _›.1
    cases (quiet.noParent _).symm.trans parent
  case reportRepeatedFailure =>
    have parent := ‹ParentDutyKey.current _ _›.1
    cases (quiet.noParent _).symm.trans parent
  case commitDuty => exact (Option.noConfusion ((quiet.noPending _).symm.trans (by assumption)) : False)
  case refuseStaleDuty => exact (Option.noConfusion ((quiet.noPending _).symm.trans (by assumption)) : False)
  case rearmDuty => exact (Option.noConfusion ((quiet.noPending _).symm.trans (by assumption)) : False)
  case commitParentChoice => exact (Option.noConfusion ((quiet.noChoice _).symm.trans (by assumption)) : False)
  case cancelParentChoice =>
    have no : ∀ k, (f.fleet.engine.owed k).isSome = false := by intro k; rw [quiet.noOwed]; rfl
    have impossible := (no _).symm.trans ‹(f.fleet.engine.owed _).isSome = true›
    cases impossible
  case commitParentEffect => exact (Option.noConfusion ((quiet.noParentDecision _).symm.trans (by assumption)) : False)
  case stopForChild => exact (Option.noConfusion ((quiet.noChoice _).symm.trans (by assumption)) : False)

private theorem noWorkExchange {f : TimedFleet.State} {part : Part} {e : WorkAction} {t : WorkState}
    (quiet : QuietFleet f) (service : ServiceTag (.base (.work e))) (move : WorkStep f.fleet.work part e t) : False := by
  cases move <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
  case enqueue =>
    expose_names
    cases duty with
    | deliver report =>
      obtain ⟨reportRow, x, present, _⟩ := ‹(DispatchDuty.deliver report).effect.ready _›
      cases (quiet.noReport report).symm.trans present
    | commit issue key =>
      obtain ⟨d, obligation, x, authored, record, present, _⟩ := ‹(DispatchDuty.commit issue key).effect.ready _›
      cases (quiet.noObligation d).symm.trans present
  all_goals exact (Option.noConfusion ((quiet.noWorkRequest _).symm.trans (by assumption)) : False)

private theorem noTimedMove {s t : TimedFleet.State} {part : Part} {e : TimedFleet.Event}
    (quiet : QuietFleet s) (service : ServiceTag e) (step : TimedFleet.Step s part e t) : False := by
  cases step <;> try (simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service)
  case base =>
    cases ‹Fleet.Step _ _ _ _› <;> try (simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service)
    case admission => exact noAdmission quiet service (by assumption)
    case engine => exact noTimedEngine quiet service (by assumption)
    case work => exact noWorkExchange quiet service (by assumption)
    case terminal =>
      cases ‹TerminalStep _ _ _ _› <;> simp [ServiceTag, DaemonHandler, DispatchHandler, CommitAskTag, EnqueueTag] at service
      all_goals exact (Option.noConfusion ((quiet.noTerminalRequest _).symm.trans (by assumption)) : False)
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ (.workerIntent _ _) _›
    exact (Option.noConfusion ((quiet.noWork _ _).symm.trans (by assumption)) : False)
  case send => have missing := quiet.noTicket _; cases missing.symm.trans (‹TimedFleet.State.pending s _ _›).1
  case timeout => have missing := quiet.noTicket _; cases missing.symm.trans (‹TimedFleet.State.pending s _ _›).1
  case retire => have missing := quiet.noTicket _; cases missing.symm.trans (‹TimedFleet.State.pending s _ _›).1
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

#print axioms alternatingTailTemporal
#print axioms alternatingTemporal

end Engine.V7.Contracts.Proofs.R9A
