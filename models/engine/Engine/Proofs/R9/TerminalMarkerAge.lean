import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def OlderMarkers (row : Issue) : Prop :=
  (∀ key, row.closed = some key → key.epoch < row.row.basis.epoch) ∧
    ∀ stop, row.stopped = some stop → stop.stopped.epoch < row.row.basis.epoch

private def MarkerInvariant (w : World) : Prop :=
  ∀ i row, w.dispatch.issues i = some row → OlderMarkers row

private def PreservesMarkers (s t : World) : Prop := MarkerInvariant s → MarkerInvariant t

private theorem unchanged {s t : World} (same : t.dispatch.issues = s.dispatch.issues) : PreservesMarkers s t := by
  intro previous i row found
  rw [same] at found
  exact previous i row found

private theorem updates {s t : World} {i : IssueId} {row : Issue}
    (table : t.dispatch.issues = put s.dispatch.issues i (some row))
    (atIssue : MarkerInvariant s → OlderMarkers row) : PreservesMarkers s t := by
  intro invariant j x found
  by_cases same : j = i
  · subst j
    cases Option.some.inj (by simpa [table, put] using found : some row = some x)
    exact atIssue invariant
  · exact invariant j x (by simpa [table, put, same] using found)

private theorem markersOfMonotoneEdit {before after : Issue}
    (prior : OlderMarkers before)
    (closed : after.closed = before.closed) (stopped : after.stopped = before.stopped)
    (epoch : before.row.basis.epoch ≤ after.row.basis.epoch) : OlderMarkers after := by
  exact ⟨fun key mark => Nat.lt_of_lt_of_le (prior.1 key (closed.symm.trans mark)) epoch,
    fun stop mark => Nat.lt_of_lt_of_le (prior.2 stop (stopped.symm.trans mark)) epoch⟩

private theorem knownEdit {s t : World} {i : IssueId} {before after : Issue}
    (known : s.dispatch.issues i = some before)
    (table : t.dispatch.issues = put s.dispatch.issues i (some after))
    (closed : after.closed = before.closed) (stopped : after.stopped = before.stopped)
    (epoch : before.row.basis.epoch ≤ after.row.basis.epoch) : PreservesMarkers s t :=
  updates table (fun prior => markersOfMonotoneEdit (prior i before known) closed stopped epoch)

private theorem stopKeepsOlder (row : Issue) (key : EscalationKey) (actor : StopActor)
    (epoch : key.epoch = row.row.basis.epoch) (prior : OlderMarkers row) : OlderMarkers (row.withStop key actor) := by
  constructor
  · intro closed marker
    exact Nat.lt_trans (prior.1 closed marker) (Nat.lt_succ_self _)
  · intro stop marker
    cases Option.some.inj marker
    change key.epoch < row.row.basis.epoch + 1
    omega

private theorem stopFamilyKeepsOlder {s : World} {key : EscalationKey} {row : Issue} {actor : StopActor}
    (known : s.dispatch.issues key.issue = some row) (epoch : key = row.key key.issue) :
    PreservesMarkers s (s.stopFamily key row actor) := by
  intro invariant i after found
  by_cases root : i = key.issue
  · subst i
    have exactRow : row.withStop key actor = after := Option.some.inj (by simpa [World.stopFamily, put] using found)
    subst after
    exact stopKeepsOlder row key actor (congrArg EscalationKey.epoch epoch) (invariant _ _ known)
  · by_cases child : s.stopDescendant key.issue i = true
    · cases stored : s.dispatch.issues i with
      | none => simp [World.stopFamily, put, root, child, stored] at found
      | some prior =>
        by_cases closed : prior.row.status = .done
        · have same : prior = after := Option.some.inj (by simpa [World.stopFamily, put, root, child, stored, closed] using found)
          subst after
          exact invariant i prior stored
        · have same : prior.withStop (prior.key i) actor = after :=
            Option.some.inj (by simpa [World.stopFamily, put, root, child, stored, closed] using found)
          subst after
          exact stopKeepsOlder prior (prior.key i) actor rfl (invariant i prior stored)
    · exact invariant i after (by simpa [World.stopFamily, put, root, child] using found)

private theorem closeKeepsOlder {s t : World} {i : Nat} {row : Issue} {key : EscalationKey}
    (known : s.dispatch.issues i = some row) (epoch : key = row.key i)
    (updated : t.dispatch.issues = put s.dispatch.issues i (some { row with row := row.row.edit .done true, closed := some key })) :
    PreservesMarkers s t := by
  apply updates updated
  intro invariant
  constructor
  · intro closed marker
    cases Option.some.inj marker
    have same := congrArg EscalationKey.epoch epoch
    change key.epoch = row.row.basis.epoch at same
    change key.epoch < row.row.basis.epoch + 1
    omega
  · intro stop marker
    exact Nat.lt_trans ((invariant i row known).2 stop marker) (Nat.lt_succ_self _)

private theorem grantEpochForward {before after : V3.IssueRow} {basis : V3.Basis} {grant : V3.Grant}
    (committed : V3.grantAdmission before basis true = some (after, grant)) : before.basis.epoch ≤ after.basis.epoch := by
  unfold V3.grantAdmission at committed
  split at committed
  · have same : before.edit .in_progress false = after := congrArg Prod.fst (Option.some.inj committed)
    rw [← same]
    exact Nat.le_refl _
  · cases committed

private theorem coreMarkers {s t : World} {p e} (step : Move s p e t) : PreservesMarkers s t := by
  cases step <;> try exact unchanged rfl
  case create =>
    apply updates rfl
    intro _
    exact ⟨(fun _ h => by cases h), (fun _ h => by cases h)⟩
  case admit =>
    expose_names
    exact knownEdit current rfl rfl rfl (grantEpochForward committed)
  case close => exact closeKeepsOlder (by assumption) (by assumption) rfl
  case stop =>
    expose_names
    have scope := congrArg EscalationKey.issue epoch
    change key.issue = i at scope
    subst i
    exact stopFamilyKeepsOlder current epoch
  case reparent =>
    expose_names
    exact knownEdit found rfl rfl rfl (Nat.le_refl _)
  all_goals refine knownEdit (before := ‹Issue›) ?_ rfl ?_ ?_ ?_
  all_goals first | assumption | rfl | exact Nat.le_refl _

private theorem versionMarkers {s t : V7.State} {p e} (step : V7.Step s p e t) : PreservesMarkers s.world t.world := by
  cases step <;> try exact unchanged rfl
  case engine => exact coreMarkers (by assumption)
  case stopForChild => exact stopFamilyKeepsOlder (by assumption) (by assumption)

private theorem admissionMarkers {s t : Admission.State} {p e} (step : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : PreservesMarkers s.world t.world := by
  cases step <;> try exact unchanged rfl
  case stopWaiting => exact stopFamilyKeepsOlder (by assumption) rfl
  case answer =>
    unfold Admission.State.answer
    split <;> try exact unchanged rfl
    split <;> try exact unchanged rfl
    split <;> try exact unchanged rfl
    refine knownEdit (before := ‹Issue›) ?_ rfl ?_ ?_ ?_
    · assumption
    · rfl
    · rfl
    · exact grantEpochForward (by assumption)
  all_goals exact allowed.elim

private theorem terminalMarkers {s t : World} {req : TerminalRequest} (step : TerminalCommit req s t) :
    PreservesMarkers s t := by
  cases step
  · exact closeKeepsOlder (by assumption) (by assumption) rfl
  · exact stopFamilyKeepsOlder (by assumption) (by assumption)

private theorem fleetMarkers {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    PreservesMarkers s.engine.world t.engine.world := by
  cases step <;> try exact unchanged rfl
  case engine => exact versionMarkers (by assumption)
  case admission => exact admissionMarkers (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact unchanged rfl
    case execute => exact coreMarkers (by assumption)
    all_goals expose_names; exact (show False from allowed).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact unchanged rfl
    case accept => exact terminalMarkers (by assumption)
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedMarkers {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    PreservesMarkers (NativeDrain.world s) (NativeDrain.world t) := fleetMarkers (TimedFleet.projectsFleet step)

private theorem observedMarkers {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    PreservesMarkers (NativeDrain.world s) (NativeDrain.world t) := by
  cases step <;> try exact unchanged rfl
  all_goals refine knownEdit (before := ‹Issue›) ?_ rfl ?_ ?_ ?_
  all_goals first | assumption | rfl | exact Nat.le_refl _

private theorem readyMarkers {s : TimedFleet.State} {id ticket w}
    (step : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) :
    PreservesMarkers (NativeDrain.world s) (NativeDrain.world (NativeTiming.acceptReady s id ticket w)) := by
  cases step
  unfold NativeTiming.acceptReady
  split <;> exact unchanged rfl

private theorem trainMarkers {flag s t f next p e} (step : NativeFinalization.StepWith flag s f p e t next) :
    PreservesMarkers (NativeDrain.world f) (NativeDrain.world next) := by
  cases step <;> try exact unchanged rfl
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> first | exact unchanged rfl | exact knownEdit (before := ‹Issue›) (by assumption) rfl rfl rfl (Nat.le_refl _)
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> first | exact unchanged rfl | exact knownEdit (before := ‹Issue›) (by assumption) rfl rfl rfl (Nat.le_refl _)
  all_goals refine knownEdit (before := ‹Issue›) ?_ rfl ?_ ?_ ?_
  all_goals first | assumption | rfl | exact Nat.le_refl _

private theorem attachedMarkers (f : TimedFleet.State) (issue : IssueId) (next old : OpaqueModeDrain.State)
    (observes : RuleRunner.observeMode f issue old) :
    PreservesMarkers (NativeDrain.world f) (NativeDrain.world (RuleRunner.reflectMode f issue next)) := by
  obtain ⟨row, found, _, _⟩ := observes
  change (NativeDrain.world f).dispatch.issues issue = some row at found
  apply knownEdit (after := { row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next }) found _ rfl rfl (Nat.le_refl _)
  change put (NativeDrain.world f).dispatch.issues issue ((NativeDrain.world f).dispatch.issues issue |>.map _) = _
  rw [found]
  rfl

private theorem drainMarkers {s t : NativeDrain.State} {f g p e owner}
    (step : NativeDrain.Step s f p e t g) (addressed : e.cutoverIssue = some owner) :
    PreservesMarkers (NativeDrain.world f) (NativeDrain.world g) := by
  cases step <;> try exact unchanged rfl
  case fleet => cases addressed
  case cancelWorkerReservation => expose_names; cases successor <;> exact unchanged rfl
  all_goals refine knownEdit (before := ‹Issue›) ?_ rfl ?_ ?_ ?_
  all_goals first | assumption | rfl | exact Nat.le_refl _

private theorem nativeMarkers {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    PreservesMarkers (world s) (world t) := by
  cases step <;> try exact unchanged rfl
  case fleet => exact timedMarkers (Audit.originalStep (by assumption))
  case mode => exact attachedMarkers _ _ _ _ (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedMarkers (by assumption) | exact observedMarkers (by assumption) | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact unchanged rfl | exact timedMarkers (by assumption) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedMarkers actual
    · exact observedMarkers observed
  case acceptReady | recoverReady => exact readyMarkers (by assumption)
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact unchanged rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact unchanged rfl
  case drain => exact drainMarkers (by assumption) (by assumption)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact unchanged rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact unchanged rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact trainMarkers actual
    · exact unchanged rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact unchanged rfl
    case delivery => contradiction
    case check =>
      refine knownEdit (before := ‹Issue›) ?_ rfl ?_ ?_ ?_
      all_goals first | assumption | rfl | exact Nat.le_refl _
    case finalized =>
      expose_names
      intro invariant i x known
      exact trainMarkers recorded invariant i x known
  case finalization => exact trainMarkers (by assumption)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedMarkers (Audit.originalStep publish)
    · exact unchanged rfl

/-- A durable terminal marker is stamped with the old run, not the run
named by the row after the atomic close or stop. Reopening cannot turn
such a marker into evidence that the current key has already ended. -/
theorem currentRunIsNotReplaced (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) : ¬ IssueReplaced r n key := by
  have invariant (j : Nat) : MarkerInvariant (world (r.state j)) := by
    induction j with
    | zero =>
      obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
      intro i row found
      change (r.state 0).fleet.fleet.engine.world.dispatch.issues i = some row at found
      rw [empty] at found
      cases found
    | succ j previous =>
      cases sender : r.senderEvent j with
      | some a => rwa [((r.senderMoveAt j a).mp sender).2.1]
      | none =>
        have actual := r.valid j
        rw [sender] at actual
        exact nativeMarkers (by simpa only [Runner.policy, ite_self] using actual.1) previous
  rintro ⟨row, found, closed | ⟨stop, stopped, exactKey⟩ | moved⟩
  all_goals
    obtain ⟨active, known, same, _⟩ := current
    cases Option.some.inj (found.symm.trans known)
  · have older := (invariant n key.issue row found).1 key closed
    have epoch := congrArg EscalationKey.epoch same
    exact (Nat.ne_of_lt older) epoch
  · have older := (invariant n key.issue row found).2 stop stopped
    rw [exactKey] at older
    have epoch := congrArg EscalationKey.epoch same
    exact (Nat.ne_of_lt older) epoch
  · exact moved same

#print axioms currentRunIsNotReplaced

end Engine.V7.Contracts.Proofs.R9
