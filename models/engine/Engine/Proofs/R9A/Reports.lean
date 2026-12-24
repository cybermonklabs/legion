import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def AtomicReports (s t : World) : Prop :=
  ∀ id report, s.dispatch.recordedReports id = none → t.dispatch.recordedReports id = some report →
    ∃ owed, t.dispatch.obligations report.obligation = some owed ∧ owed.key = report.key

private theorem unchanged {s t : World} (same : t.dispatch.recordedReports = s.dispatch.recordedReports) :
    AtomicReports s t := by
  intro id report absent wrote
  rw [same, absent] at wrote
  cases wrote

private theorem coreAtomic {s t : World} {p e} (move : Move s p e t) : AtomicReports s t := by
  cases move <;> try exact unchanged rfl
  case recordReport recorded now deadline authored row _ _ _ _ _ _ =>
    intro id report absent wrote
    by_cases same : id = recorded
    · subst id
      have exactReport : authored = report := Option.some.inj (by simpa [put] using wrote)
      subst report
      exact ⟨⟨authored.key, now, deadline⟩, by simp [put], rfl⟩
    · simp [put, same, absent] at wrote

private theorem engineAtomic {s t : Engine.V7.State} {p e} (step : Engine.V7.Step s p e t) :
    AtomicReports s.world t.world := by
  cases step <;> first | exact unchanged rfl | exact coreAtomic (by assumption)

private theorem fleetAtomic {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    AtomicReports s.engine.world t.engine.world := by
  cases step <;> try exact unchanged rfl
  case engine => exact engineAtomic (by assumption)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact unchanged rfl
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact unchanged rfl
      split <;> try exact unchanged rfl
      split <;> exact unchanged rfl
    case worldEvent => exact coreAtomic (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact unchanged rfl
    | contradiction
    | exact engineAtomic (by assumption)
    | exact coreAtomic (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact unchanged rfl
    | contradiction
    | exact engineAtomic (by assumption)
    | exact coreAtomic (TerminalCommit.worldMove (by assumption))

private theorem timedAtomic {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    AtomicReports s.fleet.engine.world t.fleet.engine.world := fleetAtomic (projectsFleet step)

private theorem observedAtomic {s t : TimedFleet.State} {e} (o : AdmissionControls.DispatchObservation s e t) :
    AtomicReports s.fleet.engine.world t.fleet.engine.world := by
  cases o <;> exact unchanged rfl

private theorem finalizationKeepsReports {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) :
    (NativeDuties.world next).dispatch.recordedReports = (NativeDuties.world f).dispatch.recordedReports := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> rfl
  · unfold NativeFinalization.recordFleet
    split <;> rfl

private theorem intakeKeepsReports {s t f next p event}
    (move : NativeFinalization.Intake s f p event t next) :
    (NativeDuties.world next).dispatch.recordedReports = (NativeDuties.world f).dispatch.recordedReports := by
  rcases move.effectOrUnchanged with accepted | ⟨_, same⟩
  · exact finalizationKeepsReports accepted
  · rw [same]

private theorem nativeAtomic {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    AtomicReports (world s) (world t) := by
  cases step <;> try exact unchanged rfl
  case fleet => exact timedAtomic (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedAtomic (by assumption)
    | exact observedAtomic (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact unchanged rfl
    | exact timedAtomic (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with m | ⟨_, m⟩
    · exact timedAtomic m
    · exact observedAtomic m
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    simp only [world, NativeTiming.acceptReady]
    split <;> exact unchanged rfl
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    simp only [world, NativeTiming.acceptReady]
    split <;> exact unchanged rfl
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> try exact unchanged rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact unchanged rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact timedAtomic (by assumption)
    | exact unchanged rfl
    | (expose_names; cases successor <;> exact unchanged rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact unchanged rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    apply unchanged
    cases ‹NativeDuties.Duty› <;> rfl
  case trainInput =>
    exact unchanged (intakeKeepsReports (by assumption))
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact unchanged rfl
    case delivery => contradiction
    case finalized =>
      have frame := finalizationKeepsReports (‹NativeFinalization.Step _ _ _ _ _ _›)
      exact unchanged frame
  case finalization =>
    exact unchanged (finalizationKeepsReports (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedAtomic (Audit.originalStep (by assumption))
    · exact unchanged rfl
  case creditWrongDelivery =>
    simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- A newly recorded report and its exact Dispatch obligation are one write. -/
theorem reportAtomic (r : Runner Original) : ReportAtomic r := by
  intro n
  have step := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at step
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := step.1
    rw [original] at move
    exact nativeAtomic move
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    exact unchanged (congrArg (fun s : RuleRunner.State => (world s).dispatch.recordedReports) same)

private theorem chosenSatisfies {α : Type} {P : α → Prop} {item : α} [Decidable (∃ a, P a)]
    (chosen : (if h : ∃ a, P a then some (Classical.choose h) else none) = some item) : P item := by
  split at chosen
  · rename_i existsItem
    rw [← Option.some.inj chosen]
    exact Classical.choose_spec existsItem
  · cases chosen

private theorem mapSeen {α β : Type} {o : Option α} {f : α → β} {b : β}
    (mapped : o.map f = some b) : ∃ a, o = some a ∧ f a = b := by
  cases o with
  | none => cases mapped
  | some a => exact ⟨a, rfl, Option.some.inj mapped⟩

private theorem reportSourceAtomic (r : Runner Original) (n : Nat)
    {source : SourceId × EscalationKey × Nat}
    (seen : ∃ report, source.1 = .report report ∧ ActualReport r n report source.2.1 source.2.2) :
    ∃ owed, (world (r.state (n + 1))).dispatch.obligations source.2.2 = some owed ∧ owed.key = source.2.1 := by
  obtain ⟨id, _, report, absent, wrote, key, owed⟩ := seen
  rw [← key, ← owed]
  exact reportAtomic r n id report absent wrote

/-- Each source admitted by the boundary projection comes with its own exact obligation write. -/
theorem sourceAtomic (r : Runner Original) (input : InputTrace) : SourceAtomic r (project r input) := by
  classical
  intro n source key id seen
  cases label : r.event n <;> simp only [project, label] at seen
  case workerDueSource e =>
    obtain ⟨⟨⟨attempt, sequence⟩, actualKey, actualId⟩, stored, same⟩ := mapSeen seen
    cases same
    exact (projectedRunningWorkerSource r input n e attempt sequence actualId actualKey label stored).2
  case duties e =>
    obtain ⟨⟨actualSource, actualKey, actualId⟩, stored, same⟩ := mapSeen seen
    cases same
    exact (projectedNativeSource r input n e label).2 actualSource actualKey actualId stored
  all_goals
    exact reportSourceAtomic r n (source := (source, key, id))
      (chosenSatisfies (P := fun x : SourceId × EscalationKey × Nat =>
        ∃ report, x.1 = .report report ∧ ActualReport r n report x.2.1 x.2.2) seen)

/-- A real Dispatch answer records both the worker report and its matching duty
even though no architect is live or replacing. -/
theorem reportAcceptanceWitness (merge : OpaqueMerge.State) :
    ∃ before after report owed,
      RuleRunner.Step Original before .dispatch (.fleet (.base (.work (.answer 5)))) after ∧
      (world before).dispatch.recordedReports 4 = none ∧
      (world after).dispatch.recordedReports 4 = some report ∧
      (world after).dispatch.obligations report.obligation = some owed ∧ owed.key = report.key ∧
      ¬ LiveOrReplacing (world before) report.key := by
  obtain ⟨_, answer, noArchitect, written⟩ := RequestTransport.reportCommitWithNoArchitect
  let wrap : TimedFleet.State → RuleRunner.State := fun f =>
    { fleet := f, merge, mode := OpaqueModeDrain.initial .a2 }
  let source {s t : TimedFleet.State} (_ : TimedFleet.Step s .dispatch (.base (.work (.answer 5))) t) := s
  let before := wrap (source answer)
  let after := { before with
    fleet := RequestTransport.accepted
    native := before.native.captureFleet before.fleet (.base (.work (.answer 5))) RequestTransport.accepted }
  have edge : RuleRunner.Step Original before .dispatch (.fleet (.base (.work (.answer 5)))) after :=
    .fleet before (.native answer) (by intro i absent; cases absent) rfl trivial (Or.inl rfl) trivial trivial
  exact ⟨before, after, _, _, edge, rfl, rfl, written, rfl, noArchitect⟩

#print axioms reportAcceptanceWitness
#print axioms sourceAtomic
#print axioms reportAtomic

end Engine.V7.Contracts.Proofs.R9A
