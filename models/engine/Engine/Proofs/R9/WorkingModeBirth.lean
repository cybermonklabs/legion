import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def FreshStamp (before after : World) : Prop :=
  ∀ i row, before.dispatch.issues i = none → after.dispatch.issues i = some row →
    row.stepless = true ∧ row.modeEpoch = 0

private theorem unchanged {s t : World} (same : t.dispatch.issues = s.dispatch.issues) : FreshStamp s t := by
  intro i row empty found
  rw [same, empty] at found
  cases found

private theorem updatesKnown {s t : World} {i : IssueId} {before after : Issue}
    (found : s.dispatch.issues i = some before)
    (rows : t.dispatch.issues = put s.dispatch.issues i (some after)) : FreshStamp s t := by
  intro j row empty stored
  by_cases aliases : j = i
  · subst j
    cases empty.symm.trans found
  · rw [rows, put, ite_eq_right aliases, empty] at stored
    cases stored

private theorem stopsOnlyKnown (s : World) (key : EscalationKey) (row : Issue) (actor : StopActor)
    (found : s.dispatch.issues key.issue = some row) : FreshStamp s (s.stopFamily key row actor) := by
  intro i after empty stored
  by_cases root : i = key.issue
  · subst i
    cases empty.symm.trans found
  · by_cases desc : s.stopDescendant key.issue i <;> simp [World.stopFamily, put, root, desc, empty] at stored

private theorem coreBirth {s t : World} {p e} (move : Move s p e t) : FreshStamp s t := by
  cases move <;> try exact unchanged rfl
  case create =>
    expose_names
    intro j new empty stored
    by_cases aliases : j = i
    · subst j
      change put s.dispatch.issues i (some ({ row } : Issue)) i = some new at stored
      have exactRow : ({ row } : Issue) = new := Option.some.inj (by simpa [put] using stored)
      subst new
      exact ⟨rfl, rfl⟩
    · change put s.dispatch.issues i (some ({ row } : Issue)) j = some new at stored
      rw [put, ite_eq_right aliases, empty] at stored
      cases stored
  case stop =>
    expose_names
    exact stopsOnlyKnown s key x actor (by rw [epoch]; exact current)
  all_goals exact updatesKnown (by assumption) rfl

private theorem engineBirth {s t : V7.State} {p e} (move : V7.Step s p e t) : FreshStamp s.world t.world := by
  cases move <;> try exact unchanged rfl
  case engine => exact coreBirth (by assumption)
  case stopForChild => exact stopsOnlyKnown _ _ _ _ (by assumption)

private theorem admissionBirth {s t : Admission.State} {p e} (move : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : FreshStamp s.world t.world := by
  cases move <;> try exact unchanged rfl
  case stopWaiting => exact stopsOnlyKnown _ _ _ _ (by assumption)
  case answer =>
    unfold Admission.State.answer
    split <;> try exact unchanged rfl
    split <;> try exact unchanged rfl
    split <;> try exact unchanged rfl
    exact updatesKnown (by assumption) rfl
  all_goals exact allowed.elim

private theorem terminalBirth {s t : World} {req : TerminalRequest} (move : TerminalCommit req s t) : FreshStamp s t := by
  cases move
  · exact updatesKnown (by assumption) rfl
  · exact stopsOnlyKnown _ _ _ _ (by assumption)

private theorem fleetBirth {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    FreshStamp s.engine.world t.engine.world := by
  cases move <;> try exact unchanged rfl
  case engine => exact engineBirth (by assumption)
  case admission => exact admissionBirth (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact unchanged rfl
    case execute => exact coreBirth (by assumption)
    all_goals expose_names; exact (show False from allowed).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact unchanged rfl
    case accept => exact terminalBirth (by assumption)
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedBirth {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    FreshStamp (NativeDrain.world s) (NativeDrain.world t) := fleetBirth (TimedFleet.projectsFleet move)

private theorem observedBirth {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    FreshStamp (NativeDrain.world s) (NativeDrain.world t) := by
  cases move <;> first | exact unchanged rfl | exact updatesKnown (by assumption) rfl

private theorem readyBirth {s : TimedFleet.State} {id ticket w}
    (move : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) :
    FreshStamp (NativeDrain.world s) (NativeDrain.world (NativeTiming.acceptReady s id ticket w)) := by
  cases move
  unfold NativeTiming.acceptReady
  split <;> exact unchanged rfl

private theorem trainBirth {flag s t f next p e} (move : NativeFinalization.StepWith flag s f p e t next) :
    FreshStamp (NativeDrain.world f) (NativeDrain.world next) := by
  cases move <;> first | exact unchanged rfl | exact updatesKnown (by assumption) rfl | skip
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> first | exact unchanged rfl | exact updatesKnown (by assumption) rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> first | exact unchanged rfl | exact updatesKnown (by assumption) rfl

private theorem attachedBirth (f : TimedFleet.State) (issue : IssueId) (next : OpaqueModeDrain.State)
    (old : OpaqueModeDrain.State) (observes : RuleRunner.observeMode f issue old) :
    FreshStamp (NativeDrain.world f) (NativeDrain.world (RuleRunner.reflectMode f issue next)) := by
  obtain ⟨row, found, _, _⟩ := observes
  change (NativeDrain.world f).dispatch.issues issue = some row at found
  apply updatesKnown (after := { row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next }) found
  change put (NativeDrain.world f).dispatch.issues issue ((NativeDrain.world f).dispatch.issues issue |>.map _) = _
  rw [found]
  rfl

private theorem drainBirth {s t : NativeDrain.State} {f g p e owner}
    (move : NativeDrain.Step s f p e t g) (addressed : e.cutoverIssue = some owner) :
    FreshStamp (NativeDrain.world f) (NativeDrain.world g) := by
  cases move <;> try exact unchanged rfl
  case fleet => cases addressed
  case cancelWorkerReservation => expose_names; cases successor <;> exact unchanged rfl
  all_goals exact updatesKnown (by assumption) rfl

private theorem nativeBirth {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    FreshStamp (world s) (world t) := by
  cases move <;> try exact unchanged rfl
  case fleet => exact timedBirth (Audit.originalStep (by assumption))
  case mode => exact attachedBirth _ _ _ _ (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedBirth (by assumption) | exact observedBirth (by assumption) | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact unchanged rfl | exact timedBirth (by assumption) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedBirth actual
    · exact observedBirth observed
  case acceptReady | recoverReady => exact readyBirth (by assumption)
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact unchanged rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact unchanged rfl
  case drain => exact drainBirth (by assumption) (by assumption)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact unchanged rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact unchanged rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact trainBirth actual
    · exact unchanged rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact unchanged rfl
    case delivery => contradiction
    case check => exact updatesKnown (by assumption) rfl
    case finalized =>
      expose_names
      intro i row absent stored
      exact trainBirth recorded i row absent stored
  case finalization => exact trainBirth (by assumption)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedBirth (Audit.originalStep publish)
    · exact unchanged rfl

/-- Creating an issue never seeds legacy ownership or an advanced mode
epoch. Every other row writer needs an existing issue, including reflection. -/
theorem firstIssueRowHasNativeStamp (r : Runner Original) (n i : Nat) (row : Issue)
    (absent : (world (r.state n)).dispatch.issues i = none)
    (created : (world (r.state (n + 1))).dispatch.issues i = some row) :
    row.stepless = true ∧ row.modeEpoch = 0 := by
  cases tag : r.senderEvent n with
  | some a =>
    rw [((r.senderMoveAt n a).mp tag).2.1, absent] at created
    cases created
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using valid.1
    exact nativeBirth actual i row absent created

#print axioms firstIssueRowHasNativeStamp

end Engine.V7.Contracts.Proofs.R9
