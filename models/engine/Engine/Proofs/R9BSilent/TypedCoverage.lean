import Engine.Proofs.R9BSilent.TypedDispositionProgress
import Engine.Proofs.R9.TypedDrainSupport

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem finiteEventually {α : Type} {ready : Nat → α → Prop} (items : List α) (n : Nat)
    (each : ∀ item ∈ items, ∃ k ≥ n, ∀ m ≥ k, ready m item) :
    ∃ k ≥ n, ∀ m ≥ k, ∀ item ∈ items, ready m item := by
  induction items with
  | nil => exact ⟨n, Nat.le_refl _, fun _ _ _ impossible => by cases impossible⟩
  | cons first rest ih =>
    obtain ⟨a, before, one⟩ := each first (List.mem_cons_self ..)
    obtain ⟨b, _, later⟩ := ih (fun item member => each item (List.mem_cons_of_mem _ member))
    refine ⟨max a b, Nat.le_trans before (Nat.le_max_left ..), ?_⟩
    intro m after item found
    rcases List.mem_cons.mp found with rfl | inRest
    · exact one m (Nat.le_trans (Nat.le_max_left ..) after)
    · exact later m (Nat.le_trans (Nat.le_max_right ..) after) item inRest

private theorem fenceKeepsProposals (r : Runner Original) (fence issue : Nat) (limits : Limits)
    (configured : (r.state fence).native.limits = some limits)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue .a1) :
    (r.state (fence + 1)).native.dutyDrain.proposals = (r.state fence).native.dutyDrain.proposals := by
  have pinned : r.policy fence = Original := by simp [Runner.policy]
  obtain ⟨old, active⟩ := Outbox.fenceRequiresActive r fence issue .a1 configured fenced
  rcases fenced with native | ⟨bound, attached⟩
  · have move := r.nativeStepAt fence _ native (by intro _ impossible; cases impossible)
    rw [pinned] at move
    rw [nativeDutyWrite (issue := issue) rfl move]
    cases old <;> simp [Original, RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain,
      NativeDutyDrain.State.fence, configured, active]
  · have move := r.nativeStepAt fence _ attached (by intro _ impossible; cases impossible)
    rw [pinned] at move
    have seen := move.attachedControlAgreesAtPhaseEdge configured bound rfl
    have phase := seen.1.symm.trans active
    rw [attachedDutyWrite bound move]
    cases old <;> simp [Original, RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
      NativeDutyDrain.State.fence, configured, phase]

/-- From an actual A2 fence, the finite old typed cut becomes covered once
its sources each admit an exact disposition. Rows authored after the fence
are not selected by this argument or prerequisites for the conclusion. -/
theorem typedDrainGetsFiniteCoverage (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (limits : Limits) (config : ∀ m, (r.state m).native.limits = some limits)
    (fence issue epoch : Nat) (row : Issue)
    (seen : (world (r.state fence)).dispatch.issues issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (active : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).phase = .active .a2)
    (stamped : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch = epoch)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue .a1)
    (draining : ∀ m ≥ fence+1, ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining .a2 .a1 ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch + 1)
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m)))
    (legal : ∀ duty debt, (r.state (fence+1)).native.dutyDrain.snapshots (issue, epoch, duty) = some debt →
      (∀ m ≥ fence+1, ∀ record,
        NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch duty record →
        record.debt = debt) ∧
      ∃ ready ≥ fence+1, ∀ m ≥ ready,
        ∃ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch duty record) :
    ∃ k ≥ fence+1, ∀ m ≥ k, (r.state m).native.dutyDrain.covered (timed (r.state m)) issue .a2 epoch := by
  let start := fence + 1
  have initial := Outbox.typedRowsBeforeOldEpoch r boot limits config fence issue epoch (by
    intro other found
    have same := Option.some.inj (found.symm.trans seen)
    subst other
    rw [rowEpoch] <;> exact Nat.le_refl _)
  have proposals := fenceKeepsProposals r fence issue limits (config fence) fenced
  have snapshot (m : Nat) (past : start ≤ m) (duty : NativeDuties.Duty) :
      (r.state m).native.dutyDrain.snapshots (issue, epoch, duty) =
      NativeDutyDrain.eligible (timed (r.state fence)) issue duty :=
    (typedSnapshotStaysInDrain r limits config start issue epoch .a2 .a1 (fun m later => (draining m later).1) m past duty).trans
      (typedSnapshotAtWorkFence r boot limits config fence issue epoch row seen rowEpoch active stamped fenced duty)
  obtain ⟨support, enumerated⟩ := R9.finiteEligibleTypedDuties r boot fence issue
  let actual := support.filter fun duty => (NativeDutyDrain.eligible (timed (r.state fence)) issue duty).isSome
  have every (duty : NativeDuties.Duty) (listed : duty ∈ actual) :
      ∃ k ≥ start, ∀ m ≥ k, ((r.state m).native.dutyDrain.resolve (timed (r.state m)) issue epoch duty).isSome := by
    cases found : NativeDutyDrain.eligible (timed (r.state fence)) issue duty with
    | none =>
      have nonempty := (List.mem_filter.mp listed).2
      rw [found] at nonempty
      cases nonempty
    | some debt =>
      have noProposal : (r.state start).native.dutyDrain.proposals (issue, epoch, duty) = none :=
        (congrFun proposals _).trans (initial duty).2
      obtain ⟨exactDebt, availability⟩ := legal duty debt ((snapshot start (Nat.le_refl _) duty).trans found)
      exact frozenTypedDutyEventuallySettles r boot dispatch start issue epoch duty debt limits config mode
        (fun m later => ⟨.a1, (draining m later).1⟩) (fun m later => (draining m later).2) noProposal
        exactDebt availability
  obtain ⟨k, lower, all⟩ := finiteEventually actual start every
  refine ⟨k, lower, fun m later => ?_⟩
  have past := Nat.le_trans lower later
  have archived (duty : NativeDuties.Duty) (debt : NativeDutyDrain.Debt)
      (known : (r.state m).native.dutyDrain.snapshots (issue, epoch, duty) = some debt) : duty ∈ actual := by
    have stored := (snapshot m past duty).symm.trans known
    exact List.mem_filter.mpr ⟨enumerated duty debt stored, by rw [stored]; rfl⟩
  constructor
  · intro duty debt cut
    rw [NativeDutyDrain.State.frozenCut (bootedTypedCutIsFrozen r boot m issue epoch)] at cut
    exact all m later duty (archived duty debt cut)
  · intro duty proposal proposed
    obtain ⟨debt, known⟩ := typedProposalHasSnapshot r boot limits config m issue epoch duty proposal proposed
    exact all m later duty (archived duty debt known)

#print axioms typedDrainGetsFiniteCoverage

end Engine.V7.Contracts.Proofs.R9BSilent
