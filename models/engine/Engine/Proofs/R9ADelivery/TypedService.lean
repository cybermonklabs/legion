import Engine.Proofs.R9ADelivery.SwitchExit
import Engine.Proofs.R9ADelivery.DrainAlignment
import Engine.Proofs.Outbox.LiveQuiet
import Engine.Proofs.R9A.ReceiptProgress

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem selectedTypedRecordAppears (r : Runner Original) {m issue old : Nat} {duty : NativeDuties.Duty}
    (selected : DutyDispositionSelects issue old duty (r.state m) (r.event m)) :
    ∃ record, (r.state (m + 1)).native.dutyDrain.dispositions (issue, old, duty) = some record ∨
      (r.state (m + 1)).native.dutyDrain.proposals (issue, old, duty) = some record := by
  obtain ⟨record, ran, _⟩ := selected
  have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
  have frame : (r.state (m + 1)).native.dutyDrain = (r.state m).native.dutyDrain.record issue old duty record := by
    cases step
    rfl
  refine ⟨record, ?_⟩
  rw [frame]
  cases kind : record.conclusion <;> simp [NativeDutyDrain.State.record, kind, put]

/-- If the exact old debt remains available to be carried in a continuing
A2 drain, Dispatch must record a real proposal or a real final disposition.
The proposal branch does not claim that the switch has installed it. -/
theorem exactOpenTypedDutyGetsRecord (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n issue old : Nat) (duty : NativeDuties.Duty) (snapshot : NativeDutyDrain.Debt)
    (window : ∀ k ≥ n, DutyDrainAt (r.state k) issue old)
    (captured : ∀ k ≥ n,
      (r.state k).native.dutyDrain.cut (timed (r.state k)) issue .a2 old duty = some snapshot)
    (ready : ∃ first ≥ n, ∀ k ≥ first, ∃ debt,
      NativeDutyDrain.eligible (timed (r.state k)) issue duty = some debt ∧
      snapshot.key = debt.key ∧ snapshot.since = debt.since ∧ snapshot.deadline = debt.deadline ∧
      ∀ stamp, snapshot.nudged = some stamp → debt.nudged = some stamp) :
    ∃ m ≥ n, ∃ record, (r.state m).native.dutyDrain.dispositions (issue, old, duty) = some record ∨
      (r.state m).native.dutyDrain.proposals (issue, old, duty) = some record := by
  apply Classical.byContradiction
  intro never
  obtain ⟨start, lowerStart, available⟩ := ready
  have mode (k : Nat) (lower : n ≤ k) : (r.state k).keepsMode (r.state k).fleet := by
    obtain ⟨_, target, phase⟩ := window k lower
    obtain ⟨row, seen, _⟩ := drainingUsesIssueEpoch r boot limits configured k issue .a2 target phase
    exact R9A.existingIssueKeepsMode r boot k issue row seen
  have unrecorded (k : Nat) (lower : n ≤ k) :
      (r.state k).native.dutyDrain.dispositions (issue, old, duty) = none ∧
      (r.state k).native.dutyDrain.proposals (issue, old, duty) = none := by
    constructor
    · cases h : (r.state k).native.dutyDrain.dispositions (issue, old, duty) with
      | none => rfl
      | some record => exact (never ⟨k, lower, record, Or.inl h⟩).elim
    · cases h : (r.state k).native.dutyDrain.proposals (issue, old, duty) with
      | none => rfl
      | some record => exact (never ⟨k, lower, record, Or.inr h⟩).elim
  have typed : DrainDispositionService r := dispatch.2.2.2.2.2.2.2.2.2.2.2.1
  obtain ⟨m, later, _, picked⟩ := typed.2.2.1 issue old duty start (by
    intro k threshold
    have since := Nat.le_trans lowerStart threshold
    obtain ⟨sample, after, quiet, live⟩ := Outbox.quietLiveIssueRecurs r boot dispatch limits
      (fun j => (r.configurationIsImmutable j).trans configured) k issue
      (fun j lower => mode j (Nat.le_trans since lower))
    have pastStart := Nat.le_trans threshold after
    have pastEntry := Nat.le_trans lowerStart pastStart
    obtain ⟨debt, eligible, same, since, deadline, nudge⟩ := available sample pastStart
    obtain ⟨noFinal, noProposal⟩ := unrecorded sample pastEntry
    have sampleConfig : (r.state sample).native.limits.isSome := by
      rw [(r.configurationIsImmutable sample).trans configured]
      rfl
    obtain ⟨next, selected, step, urgent⟩ := frozenDutyCarryOffered (r.state sample) issue old duty snapshot debt
      sampleConfig live quiet (window sample pastEntry) (captured sample pastEntry)
      eligible same since deadline nudge noProposal noFinal
    have uniform : r.policy sample = Original := by simp [Runner.policy]
    exact ⟨sample, after, _, next, selected, uniform.symm ▸ step, uniform.symm ▸ urgent⟩)
  obtain ⟨record, appears⟩ := selectedTypedRecordAppears r picked
  exact never ⟨m + 1, Nat.le_trans lowerStart (Nat.le_succ_of_le later), record, appears⟩

#print axioms exactOpenTypedDutyGetsRecord

end Engine.V7.Contracts.Proofs.R9ADelivery
