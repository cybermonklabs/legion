import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def BoundedRows (rows : Table Nat α) : Prop := ∃ bound, ∀ id ≥ bound, rows id = none

private theorem boundedPut {rows : Table Nat α} {atId : Nat} {value : Option α}
    (old : BoundedRows rows) : BoundedRows (put rows atId value) := by
  obtain ⟨bound, above⟩ := old
  refine ⟨max bound (atId+1), fun id h => ?_⟩
  have later : atId + 1 ≤ id := Nat.le_trans (Nat.le_max_right _ _) h
  have different : id ≠ atId := by omega
  simpa only [put, ite_eq_right different] using above id (Nat.le_trans (Nat.le_max_left _ _) h)

private def BoundedDispatch (d : Dispatch) : Prop := BoundedRows d.obligations ∧ BoundedRows d.decided

private theorem boundedWorldOwed {s t : World} {p e} (move : Move s p e t)
    (old : BoundedDispatch s.dispatch) : BoundedDispatch t.dispatch := by
  cases move <;> first
  | exact old
  | exact ⟨boundedPut old.1, old.2⟩
  | exact ⟨old.1, boundedPut old.2⟩

private theorem boundedAnswerOwed (s : Admission.State) (r : Admission.Reservation)
    (old : BoundedDispatch s.world.dispatch) : BoundedDispatch (s.answer r).2.dispatch := by
  unfold Admission.State.answer
  split <;> try exact old
  split <;> try exact old
  split <;> exact old

private theorem boundedObservedOwed {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) (old : BoundedDispatch (NativeDrain.world s).dispatch) :
    BoundedDispatch (NativeDrain.world t).dispatch := by
  cases step <;> exact old

private theorem boundedFleetOwed {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (old : BoundedDispatch s.engine.world.dispatch) :
    BoundedDispatch t.engine.world.dispatch := by
  cases move <;> try exact old
  case engine => exact boundedWorldOwed (V7.projectsWorldStep (by assumption)) old
  case work =>
    cases ‹WorkStep _ _ _ _› <;>
      first | exact old | contradiction | exact boundedWorldOwed (by assumption) old
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;>
      first | exact old | contradiction | exact boundedWorldOwed (TerminalCommit.worldMove (by assumption)) old
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | exact old | contradiction | exact boundedAnswerOwed _ _ old

private theorem boundedTimedOwed {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t)
    (old : BoundedDispatch (NativeDrain.world s).dispatch) :
    BoundedDispatch (NativeDrain.world t).dispatch :=
  boundedFleetOwed (TimedFleet.projectsFleet move) old

private theorem trainKeepsBound {s t : NativeFinalization.State} {f next p e}
    (step : NativeFinalization.Step s f p e t next)
    (old : BoundedDispatch (NativeDrain.world f).dispatch) : BoundedDispatch (NativeDrain.world next).dispatch := by
  cases step <;> try exact old
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> exact old
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> exact old

private theorem boundedOpenOwed (f : TimedFleet.State) (key : EscalationKey) (id : Nat)
    (prior : BoundedDispatch (NativeDrain.world f).dispatch) :
    BoundedDispatch (NativeDrain.world (NativeDuties.openOwed f key id)).dispatch :=
  ⟨boundedPut prior.1, prior.2⟩


private theorem failedWorkerKeepsSources (s : NativeDuties.State) (f t : TimedFleet.State)
    (event : NativeDuties.FailureEdge) (id : Nat) :
    (s.captureFailedWorker f t event id).sources = s.sources := by
  unfold NativeDuties.State.captureFailedWorker
  cases NativeDuties.failedWorker f t event id with
  | none => rfl
  | some key =>
    change (s.recordWorkerFailure id key).sources = s.sources
    unfold NativeDuties.State.recordWorkerFailure
    split <;> rfl

private theorem capturedSources (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (event : TimedFleet.Event) : (s.captureFleet f event t).duties.sources = s.duties.sources := by
  unfold RuleRunner.NativeState.captureFleet
  split
  · cases event <;> first | rfl | exact failedWorkerKeepsSources _ _ _ _ _
  · rfl

private theorem gapSources (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (event : GapControls.Event) : (s.captureGap f event t).duties.sources = s.duties.sources := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · cases event <;> first | rfl | exact capturedSources _ _ _ _

private theorem boundedNativeTables {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (obligations : BoundedDispatch (world s).dispatch)
    (sources : BoundedRows s.native.duties.sources) :
    BoundedDispatch (world t).dispatch ∧ BoundedRows t.native.duties.sources := by
  cases move <;> try exact ⟨obligations, sources⟩
  case fleet =>
    exact ⟨boundedTimedOwed (Audit.originalStep (by assumption)) obligations,
      by rw [capturedSources]; exact sources⟩
  case admission =>
    constructor
    · cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
        first | exact boundedTimedOwed (by assumption) obligations |
          exact boundedObservedOwed (by assumption) obligations | contradiction
    · rw [capturedSources]; exact sources
  case gap =>
    constructor
    · cases ‹GapControls.Step _ _ _ _ _› <;>
        first | exact obligations | exact boundedTimedOwed (by assumption) obligations
    · rw [gapSources]; exact sources
  case parent =>
    constructor
    · rcases ParentCapacityControls.originalMoves (by assumption) with real | ⟨_, observed⟩
      · exact boundedTimedOwed real obligations
      · exact boundedObservedOwed observed obligations
    · rw [capturedSources]; exact sources
  case acceptReady =>
    constructor
    · have stable := boundedWorldOwed (‹Move _ _ _ _›) obligations
      unfold world NativeTiming.acceptReady
      split <;> exact stable
    · rw [capturedSources]; exact sources
  case recoverReady =>
    constructor
    · have stable := boundedWorldOwed (‹Move _ _ _ _›) obligations
      unfold world NativeTiming.acceptReady
      split <;> exact stable
    · rw [capturedSources]; exact sources
  case expireQueue =>
    constructor
    · exact obligations
    · change BoundedRows ((s.native.duties.captureFailedWorker _ _ .queueExpiry _).sources)
      rw [failedWorkerKeepsSources]
      exact sources
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact ⟨obligations, sources⟩
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact ⟨⟨boundedPut obligations.1, obligations.2⟩, sources⟩
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;>
      try solve | exact ⟨obligations, sources⟩ | exact ⟨⟨boundedPut obligations.1, obligations.2⟩, sources⟩ | contradiction
    case cancelWorkerReservation =>
      expose_names
      cases successor
      · exact ⟨obligations, sources⟩
      · exact ⟨⟨boundedPut obligations.1, obligations.2⟩, sources⟩
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact ⟨obligations, sources⟩
    case deliver delivery =>
      obtain ⟨_, _, _, _, _, _, _, marked, frame, _⟩ := delivery.deliveryExactly
      constructor
      · change BoundedDispatch (NativeDuties.world _).dispatch
        rw [frame, NativeDuties.deliver_current]
        exact obligations
      · change BoundedRows (NativeDuties.State.sources _)
        rw [marked]
        exact sources
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, frame⟩
    · exact ⟨trainKeepsBound actual obligations, sources⟩
    · refine ⟨?_, sources⟩
      change BoundedDispatch (NativeDrain.world _).dispatch
      rw [frame]
      exact obligations
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;>
      try exact ⟨⟨boundedPut obligations.1, obligations.2⟩, boundedPut sources⟩
    case finalized =>
      expose_names
      have prior := trainKeepsBound recorded obligations
      exact ⟨boundedOpenOwed _ _ _ prior, boundedPut sources⟩
    all_goals exact ‹False›.elim
  case finalization => exact ⟨trainKeepsBound (by assumption) obligations, sources⟩
  case ingress =>
    cases ‹RuleRunner.Ingress› <;> exact ⟨obligations, sources⟩
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact ⟨obligations, sources⟩
  case eligibility =>
    expose_names
    constructor
    · rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
      · exact boundedTimedOwed (Audit.originalStep publish) obligations
      · exact obligations
    · rw [capturedSources]; exact sources
  case openChoice => exact ⟨⟨boundedPut obligations.1, obligations.2⟩, sources⟩
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem bootedBoundedRows (r : Runner Original) (boot : Boots r) (n : Nat) :
    BoundedDispatch (world (r.state n)).dispatch ∧ BoundedRows (r.state n).native.duties.sources := by
  induction n with
  | zero =>
    have initial := boot.2.2.2.2.2
    obtain ⟨⟨_, _, _, fleet⟩, _⟩ := boot
    constructor
    · have empty : (world (r.state 0)).dispatch = {} :=
        congrArg (fun s : TimedFleet.State => s.fleet.engine.world.dispatch) fleet
      rw [empty]
      exact ⟨⟨0, fun _ _ => rfl⟩, ⟨0, fun _ _ => rfl⟩⟩
    · rw [initial]
      exact ⟨0, fun _ _ => rfl⟩
  | succ k ih =>
    cases sender : r.senderEvent k with
    | some action => rw [((r.senderMoveAt k action).mp sender).2.1]; exact ih
    | none =>
      have valid := r.valid k
      rw [sender] at valid
      have move : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k+1)) :=
        by simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy k) _ _ _ _)
      exact boundedNativeTables move ih.1 ih.2

theorem bootedBoundedObligations (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∃ bound, ∀ id ≥ bound, (world (r.state n)).dispatch.obligations id = none :=
  (bootedBoundedRows r boot n).1.1

/-- Boot starts with empty tables. Each genuine finite prefix leaves an unused
identity for an atomic Dispatch source commit. -/
theorem freshUndecidedOwedAt (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∃ id, NativeDuties.FreshOwed (r.state n).native.duties (timed (r.state n)) id ∧
      (world (r.state n)).dispatch.decided id = none := by
  obtain ⟨⟨⟨a, owed⟩, ⟨b, decided⟩⟩, ⟨c, source⟩⟩ := bootedBoundedRows r boot n
  let fresh := max (max a b) c
  have enoughA : a ≤ fresh := Nat.le_trans (Nat.le_max_left _ _) (Nat.le_max_left _ _)
  have enoughB : b ≤ fresh := Nat.le_trans (Nat.le_max_right _ _) (Nat.le_max_left _ _)
  exact ⟨fresh, ⟨source _ (Nat.le_max_right _ _), owed _ enoughA⟩, decided _ enoughB⟩

theorem freshOwedAt (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∃ id, NativeDuties.FreshOwed (r.state n).native.duties (timed (r.state n)) id := by
  obtain ⟨id, fresh, _⟩ := freshUndecidedOwedAt r boot n
  exact ⟨id, fresh⟩

#print axioms bootedBoundedObligations
#print axioms freshUndecidedOwedAt

#print axioms freshOwedAt

end Engine.V7.Contracts.Ownership
