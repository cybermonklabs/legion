import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.Ownership.FiniteRows

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem sessionOffer (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (k attempt seq : Nat) (key : EscalationKey)
    (kept : ∀ m ≥ k, (r.state m).native.duties.failures attempt = some ⟨key, seq⟩ ∧
      (r.state m).native.duties.consumedFailures attempt = none ∧ (timed (r.state m)).current key) :
    ∃ m ≥ k, ∃ event next, (∃ owed, event = .duties (.session attempt seq owed)) ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event := by
  obtain ⟨m, later, quiet⟩ := Proofs.R9.nextQuietSample r limits k
    (fun j => (r.configurationIsImmutable j).trans configured)
  let s := r.state m
  obtain ⟨failure, unconsumed, current⟩ := kept m later
  obtain ⟨owed, fresh⟩ := Ownership.freshOwedAt r boot m
  let theEvent : RuleRunner.Event := .duties (.session attempt seq owed)
  have keptMode : s.keepsMode (NativeDuties.openOwed s.fleet key owed) := by
    obtain ⟨row, found, _⟩ := current
    exact existingIssueKeepsMode r boot m key.issue row found
  have action : ∃ next, RuleRunner.Step Original s .dispatch theEvent next :=
    ⟨_, .duties s trivial (.session _ _ _ _ _ _ _ failure unconsumed current fresh) keptMode⟩
  obtain ⟨next, step⟩ := action
  have original : r.policy m = Original := by simp [Runner.policy]
  refine ⟨m, later, theEvent, next, ⟨owed, rfl⟩, original.symm ▸ step, ?_⟩
  rw [original]
  exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

private theorem sessionSource {s t : NativeDuties.State} {f g z z' p attempt seq owed}
    (step : NativeDuties.Step s f z p (.session attempt seq owed) t g z') :
    ∃ key, s.failures attempt = some ⟨key, seq⟩ ∧
      NativeDuties.sourceCommit (.session attempt seq owed) t = some (.session attempt seq, key, owed) := by
  cases step
  exact ⟨_, by assumption, by simp [NativeDuties.sourceCommit, NativeDuties.Event.source,
    NativeDuties.State.markSource, put]⟩

private theorem sessionWritesExactSource (r : Runner Original) (input : InputTrace) (m attempt seq owed : Nat)
    (label : r.event m = .duties (.session attempt seq owed)) :
    ∃ key record, (r.state m).native.duties.failures attempt = some ⟨key, seq⟩ ∧
      (project r input).sourceCommit m = some (.session attempt seq, key, owed) ∧
      (world (r.state (m + 1))).dispatch.obligations owed = some record ∧ record.key = key := by
  have raw := r.nativeStepAt m _ label (by intro action impossible; cases impossible)
  obtain ⟨key, found, written⟩ := sessionSource (raw.dutyEffect (Or.inr rfl))
  have projected := projectedNativeSource r input m (.session attempt seq owed) label
  obtain ⟨record, obligation, exactKey⟩ := projected.2 (.session attempt seq) key owed written
  exact ⟨key, record, found, by rw [projected.1, written]; rfl, obligation, exactKey⟩

/-- A persistent unconsumed worker failure reopens the exact issue's duty.
The selected handler, not the fairness premise, writes the obligation. -/
theorem stableWorkerFailureReopensDuty (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (dispatch : DispatchService r) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n attempt seq : Nat) (key : EscalationKey)
    (kept : ∀ m ≥ n, (r.state m).native.duties.failures attempt = some ⟨key, seq⟩ ∧
      (r.state m).native.duties.consumedFailures attempt = none ∧ (timed (r.state m)).current key) :
    ∃ m ≥ n, ∃ id record, (project r input).sourceCommit m = some (.session attempt seq, key, id) ∧
      (world (r.state (m + 1))).dispatch.obligations id = some record ∧ record.key = key := by
  obtain ⟨m, later, _, owed, taken⟩ := dispatch.2.2.1 attempt seq n (fun k lower =>
    sessionOffer r boot configured k attempt seq key (fun j after => kept j (Nat.le_trans lower after)))
  obtain ⟨actual, record, failure, source, exactWrite, keyed⟩ := sessionWritesExactSource r input m attempt seq owed taken
  have same : actual = key := congrArg NativeDuties.Failure.key
    (Option.some.inj (failure.symm.trans (kept m later).1))
  exact ⟨m, later, owed, record, by simpa only [same] using source, exactWrite, keyed.trans same⟩

#print axioms stableWorkerFailureReopensDuty

end Engine.V7.Contracts.Proofs.R9A
