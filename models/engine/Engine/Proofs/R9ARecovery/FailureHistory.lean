import Engine.Contracts
import Engine.Proofs.R9A.SessionRecovery
import Engine.Proofs.R9ARecovery.ResultFrame

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem capturePreservesFailure (s : NativeDuties.State) (f g : TimedFleet.State)
    (edge : NativeDuties.FailureEdge) (changed id : SessionId) {failure : NativeDuties.Failure}
    (existing : s.failures id = some failure) :
    (s.captureFailedWorker f g edge changed).failures id = some failure := by
  unfold NativeDuties.State.captureFailedWorker
  cases captured : NativeDuties.failedWorker f g edge changed with
  | none => exact existing
  | some key =>
    change (s.recordWorkerFailure changed key).failures id = some failure
    by_cases same : id = changed
    · subst id
      simp [NativeDuties.State.recordWorkerFailure, existing]
    · cases prior : s.failures changed <;> simp [NativeDuties.State.recordWorkerFailure, prior, put, same, existing]

private theorem fleetPreservesFailure (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : TimedFleet.Event) (id : SessionId) {failure : NativeDuties.Failure}
    (existing : s.duties.failures id = some failure) :
    (s.captureFleet f event g).duties.failures id = some failure := by
  simp only [RuleRunner.NativeState.captureFleet]
  split
  · cases event <;> first | exact existing | exact capturePreservesFailure _ _ _ _ _ _ existing
  · exact existing

private theorem gapPreservesFailure (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : GapControls.Event) (id : SessionId) {failure : NativeDuties.Failure}
    (existing : s.duties.failures id = some failure) :
    (s.captureGap f event g).duties.failures id = some failure := by
  cases limits : s.limits
  · simpa [RuleRunner.NativeState.captureGap, limits] using existing
  · cases event <;> simp only [RuleRunner.NativeState.captureGap, limits] <;>
      first | exact existing | exact fleetPreservesFailure _ _ _ _ _ existing

private theorem dutyKeepsFailures {s t f g z z' p event}
    (move : NativeDuties.Step s f z p event t g z') : t.failures = s.failures := by
  cases move <;> rfl

private theorem deliveryKeepsFailures {fault s t f g z z' p duty attempt}
    (move : NativeDuties.DutyIntake fault s f z p duty attempt t g z') : t.failures = s.failures := by
  cases move <;> first | rfl | exact dutyKeepsFailures (by assumption)

private theorem stepPreservesFailure {rules : Rules} {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step rules s p event t) (id : SessionId) {failure : NativeDuties.Failure}
    (existing : s.native.duties.failures id = some failure) : t.native.duties.failures id = some failure := by
  cases move <;> first
  | exact existing
  | exact fleetPreservesFailure _ _ _ _ _ existing
  | exact gapPreservesFailure _ _ _ _ _ existing
  | exact capturePreservesFailure _ _ _ _ _ _ existing
  | (cases ‹RuleRunner.Ingress› <;> exact existing)
  | (unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact existing)
  | exact (congrFun (dutyKeepsFailures (by assumption)) id).trans existing
  | exact (congrFun (deliveryKeepsFailures (by assumption)) id).trans existing

/-- The exact failure sequence survives subsequent steps, including replay of
other workers' failures and the Dispatch commit consuming this one. -/
theorem failureRowPersists {rules : Rules} (r : Runner rules) (id n : Nat)
    {failure : NativeDuties.Failure} (recorded : (r.state n).native.duties.failures id = some failure) :
    ∀ m ≥ n, (r.state m).native.duties.failures id = some failure := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => simpa only [Nat.add_zero] using recorded
  | succ k ih =>
    have valid := r.valid (n + k)
    cases tag : r.senderEvent (n + k) with
    | none =>
      rw [tag] at valid
      exact stepPreservesFailure valid.1 id ih
    | some action =>
      have same := ((r.senderMoveAt (n + k) action).mp tag).2.1
      exact (congrArg (fun s : RuleRunner.State => s.native.duties.failures id) same).trans ih

#print axioms failureRowPersists

private theorem captureKeepsConsumption (s : NativeDuties.State) (f g : TimedFleet.State)
    (edge : NativeDuties.FailureEdge) (attempt : SessionId) :
    (s.captureFailedWorker f g edge attempt).consumedFailures = s.consumedFailures := by
  unfold NativeDuties.State.captureFailedWorker
  cases captured : NativeDuties.failedWorker f g edge attempt
  · rfl
  · change (s.recordWorkerFailure attempt _).consumedFailures = s.consumedFailures
    unfold NativeDuties.State.recordWorkerFailure
    split <;> rfl

private theorem fleetKeepsConsumption (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : TimedFleet.Event) :
    (s.captureFleet f event g).duties.consumedFailures = s.duties.consumedFailures := by
  simp only [RuleRunner.NativeState.captureFleet]
  split
  · cases event <;> first | rfl | exact captureKeepsConsumption _ _ _ _ _
  · rfl

private theorem gapKeepsConsumption (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : GapControls.Event) :
    (s.captureGap f event g).duties.consumedFailures = s.duties.consumedFailures := by
  cases limits : s.limits <;> cases event <;>
    simp only [RuleRunner.NativeState.captureGap, limits] <;>
    first | rfl | exact fleetKeepsConsumption _ _ _ _

private theorem dutyConsumption {s t f g z z' p event}
    (move : NativeDuties.Step s f z p event t g z') (id : Nat) :
    t.consumedFailures id = s.consumedFailures id ∨ ∃ seq owed, event = .session id seq owed := by
  cases move <;> try exact Or.inl rfl
  case session =>
    expose_names
    by_cases same : id = attempt
    · subst id
      exact Or.inr ⟨_, _, rfl⟩
    · exact Or.inl (by simp [put, same])

private theorem intakeKeepsConsumption {fault s t f g z z' p duty attempt}
    (move : NativeDuties.DutyIntake fault s f z p duty attempt t g z') :
    t.consumedFailures = s.consumedFailures := by
  cases move <;> try rfl
  cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
  rfl

private theorem stepConsumption {rules : Rules} {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step rules s p event t) (id : Nat) :
    t.native.duties.consumedFailures id = s.native.duties.consumedFailures id ∨
    ∃ seq owed, event = .duties (.session id seq owed) := by
  cases move <;> try exact Or.inl rfl
  all_goals try first
  | exact Or.inl (congrFun (fleetKeepsConsumption _ _ _ _) id)
  | exact Or.inl (congrFun (gapKeepsConsumption _ _ _ _) id)
  | exact Or.inl (congrFun (captureKeepsConsumption _ _ _ _ _) id)
  | (cases ‹RuleRunner.Ingress› <;> exact Or.inl rfl)
  | (unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact Or.inl rfl)
  | exact Or.inl (congrFun (intakeKeepsConsumption (by assumption)) id)
  all_goals
    rcases dutyConsumption (‹NativeDuties.Step _ _ _ _ _ _ _ _›) id with same | ⟨seq, owed, selected⟩
    · exact Or.inl same
    · exact Or.inr ⟨seq, owed, congrArg RuleRunner.Event.duties selected⟩

/-- A changed consumed marker comes from the exact Dispatch session handler,
not from time passing, another worker's result, or sender replay. -/
theorem consumedFailureHasHandler {rules : Rules} (r : Runner rules) (id n m : Nat)
    (later : n ≤ m) (unused : (r.state n).native.duties.consumedFailures id = none)
    (consumed : (r.state m).native.duties.consumedFailures id ≠ none) :
    ∃ k, n ≤ k ∧ k < m ∧ ∃ seq owed, r.event k = .duties (.session id seq owed) := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction offset with
  | zero =>
    exact (consumed (by simpa only [Nat.add_zero] using unused)).elim
  | succ k ih =>
    have step := r.valid (n + k)
    cases tag : r.senderEvent (n + k) with
    | none =>
      rw [tag] at step
      rcases stepConsumption step.1 id with same | ⟨seq, owed, selected⟩
      · obtain ⟨j, after, before, witness⟩ := ih (fun missing => consumed (same.trans missing))
        exact ⟨j, after, by omega, witness⟩
      · exact ⟨n + k, by omega, by omega, seq, owed, selected⟩
    | some action =>
      have same := ((r.senderMoveAt (n + k) action).mp tag).2.1
      have frame := congrArg (fun s : RuleRunner.State => s.native.duties.consumedFailures id) same
      obtain ⟨j, after, before, witness⟩ := ih (fun missing => consumed (frame.trans missing))
      exact ⟨j, after, by omega, witness⟩

#print axioms consumedFailureHasHandler

private theorem handlerSource {s t : NativeDuties.State} {f g z z' p id seq owed}
    (move : NativeDuties.Step s f z p (.session id seq owed) t g z') :
    ∃ key, s.failures id = some ⟨key, seq⟩ ∧
      NativeDuties.sourceCommit (.session id seq owed) t = some (.session id seq, key, owed) := by
  cases move
  exact ⟨_, by assumption, by simp [NativeDuties.sourceCommit, NativeDuties.Event.source,
    NativeDuties.State.markSource, put]⟩

/-- On a continuing current run, either an actual handler has already consumed
the saved failure, or recurring service consumes it. The original sequence
and run key are the ones in the obligation's source record. -/
theorem recordedCurrentFailureOpensExactDuty (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (service : DispatchService r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits)
    (n attempt sequence : Nat) (key : EscalationKey)
    (saved : (r.state n).native.duties.failures attempt = some ⟨key, sequence⟩)
    (unused : (r.state n).native.duties.consumedFailures attempt = none)
    (current : ∀ m ≥ n, (timed (r.state m)).current key) :
    ∃ m ≥ n, ∃ id owed, (project r input).sourceCommit m = some (.session attempt sequence, key, id) ∧
      (world (r.state (m + 1))).dispatch.obligations id = some owed ∧ owed.key = key := by
  have persists := failureRowPersists r attempt n saved
  by_cases used : ∃ m ≥ n, (r.state m).native.duties.consumedFailures attempt ≠ none
  · obtain ⟨m, later, consumed⟩ := used
    obtain ⟨j, after, _, actualSequence, owed, label⟩ :=
      consumedFailureHasHandler r attempt n m later unused consumed
    have move := (r.nativeStepAt j _ label (by intro action impossible; cases impossible)).dutyEffect (Or.inr rfl)
    obtain ⟨actualKey, atHandler, recorded⟩ := handlerSource move
    have same := Option.some.inj (atHandler.symm.trans (persists j after))
    have sameKey := congrArg NativeDuties.Failure.key same
    have sameSequence := congrArg NativeDuties.Failure.sequence same
    change actualKey = key at sameKey
    change actualSequence = sequence at sameSequence
    subst actualKey
    subst actualSequence
    have projection := projectedNativeSource r input j (.session attempt sequence owed) label
    obtain ⟨d, existsDuty, exactKey⟩ := projection.2 (.session attempt sequence) key owed recorded
    exact ⟨j, after, owed, d, by rw [projection.1, recorded]; rfl, existsDuty, exactKey⟩
  · exact R9A.stableWorkerFailureReopensDuty r input boot service configured n attempt sequence key (by
      intro m later
      refine ⟨persists m later, ?_, current m later⟩
      exact Classical.byContradiction fun consumed => used ⟨m, later, consumed⟩)

#print axioms recordedCurrentFailureOpensExactDuty

private theorem failureObservationHasResult {s t : TimedFleet.State} {edge id key}
    (seen : NativeDuties.failedWorker s t edge id = some key) : t.results id ≠ none := by
  unfold NativeDuties.failedWorker at seen
  split at seen
  · cases seen
  · split at seen
    · rename_i valid
      intro missing
      have result := valid.2.2.2.2.2.1
      rw [missing] at result
      cases result
    · cases seen

private theorem captureKeepsMissingFailure (s : NativeDuties.State) (f g : TimedFleet.State)
    (edge : NativeDuties.FailureEdge) (changed id : Nat) (missing : g.results id = none) :
    (s.captureFailedWorker f g edge changed).failures id = s.failures id := by
  unfold NativeDuties.State.captureFailedWorker
  cases found : NativeDuties.failedWorker f g edge changed with
  | none => rfl
  | some key =>
    by_cases same : id = changed
    · subst id
      exact (failureObservationHasResult found missing).elim
    · change (s.recordWorkerFailure changed key).failures id = s.failures id
      unfold NativeDuties.State.recordWorkerFailure
      split <;> simp [put, same]

private theorem fleetKeepsMissingFailure (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : TimedFleet.Event) (id : Nat) (missing : g.results id = none) :
    (s.captureFleet f event g).duties.failures id = s.duties.failures id := by
  simp only [RuleRunner.NativeState.captureFleet]
  split
  · cases event <;> first | rfl | exact captureKeepsMissingFailure _ _ _ _ _ _ missing
  · rfl

private theorem gapKeepsMissingFailure (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : GapControls.Event) (id : Nat) (missing : g.results id = none) :
    (s.captureGap f event g).duties.failures id = s.duties.failures id := by
  cases limits : s.limits <;> cases event <;>
    simp only [RuleRunner.NativeState.captureGap, limits] <;>
    first | rfl | exact fleetKeepsMissingFailure _ _ _ _ _ missing

private theorem missingResultKeepsFailure {rules : Rules} {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step rules s p event t) (id : Nat) (missing : (timed t).results id = none) :
    t.native.duties.failures id = s.native.duties.failures id := by
  cases move <;> first
  | rfl
  | exact fleetKeepsMissingFailure _ _ _ _ _ missing
  | exact gapKeepsMissingFailure _ _ _ _ _ missing
  | exact captureKeepsMissingFailure _ _ _ _ _ _ missing
  | (cases ‹RuleRunner.Ingress› <;> rfl)
  | (unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl)
  | exact congrFun (dutyKeepsFailures (by assumption)) id
  | exact congrFun (deliveryKeepsFailures (by assumption)) id

/-- In an original booted execution, pending until the first result means no
older worker failure already owns this attempt's native sequence. -/
theorem missingStartResultHasNoFailureRow (r : Runner Original) (boot : Boots r)
    (id n : Nat) (missing : (timed (r.state n)).results id = none) :
    (r.state n).native.duties.failures id = none := by
  induction n with
  | zero =>
    have initial := boot.2.2.2.2.2
    change (r.state 0).native.duties.failures id = none
    exact congrArg (fun s : RuleRunner.NativeState => s.duties.failures id) initial
  | succ n ih =>
    have before : (timed (r.state n)).results id = none :=
      Classical.byContradiction fun present => startResultStaysPresent r id n present (n+1) (by omega) missing
    have step := r.valid n
    cases tag : r.senderEvent n with
    | none =>
      rw [tag] at step
      exact (missingResultKeepsFailure step.1 id missing).trans (ih before)
    | some action =>
      have same := ((r.senderMoveAt n action).mp tag).2.1
      exact (congrArg (fun s : RuleRunner.State => s.native.duties.failures id) same).trans (ih before)

#print axioms missingStartResultHasNoFailureRow

theorem noFailureHasNoConsumption (r : Runner Original) (boot : Boots r) (attempt n : Nat)
    (missing : (r.state n).native.duties.failures attempt = none) :
    (r.state n).native.duties.consumedFailures attempt = none := by
  have initial := boot.2.2.2.2.2
  have initiallyUnused : (r.state 0).native.duties.consumedFailures attempt = none :=
    congrArg (fun s : RuleRunner.NativeState => s.duties.consumedFailures attempt) initial
  apply Classical.byContradiction
  intro consumed
  obtain ⟨j, _, before, seq, owed, label⟩ :=
    consumedFailureHasHandler r attempt 0 n (Nat.zero_le _) initiallyUnused consumed
  have move := (r.nativeStepAt j _ label (by intro action impossible; cases impossible)).dutyEffect (Or.inr rfl)
  obtain ⟨_, present, _⟩ := handlerSource move
  have atN := failureRowPersists r attempt j present n (Nat.le_of_lt before)
  rw [missing] at atN
  cases atN

#print axioms noFailureHasNoConsumption

end Engine.V7.Contracts.Proofs.R9ARecovery
