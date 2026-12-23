import Engine.Proofs.R9BSilent.TypedProvenance
import Engine.Proofs.R9BSilent.LegacyNudgeResolution
import Engine.Proofs.R9BSilent.NudgeBeforeInstall
import Engine.Proofs.R9BSilent.WorkerNudgeLineage

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def originalDebt (entry : NativeDutyDrain.InheritedWorkerNudge) : NativeDutyDrain.Debt :=
  ⟨entry.source.clock.key, entry.source.clock.since, entry.source.clock.deadline, none⟩

private theorem uncapturedAddressHasNoConclusion (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue generation owed installed : Nat) (old next : Mode)
    (noProposal : s.proposals (issue, generation, .work owed) = none)
    (noFinal : s.dispositions (issue, generation, .work owed) = none)
    (noLegacy : s.legacyWorkerCuts (issue, generation, .work owed) = none) :
    (s.conclude f issue old generation next installed).dispositions (issue, generation, .work owed) = none := by
  cases old with
  | a2 =>
    have noResolution := NativeDutyDrain.State.resolveWithoutProposal (f := f) noFinal noProposal
    simp [NativeDutyDrain.State.conclude, noFinal, noResolution]
  | a1 =>
    simp [NativeDutyDrain.State.conclude, noFinal]
    change (s.legacyWorkerCuts (issue, generation, .work owed)).bind _ = none
    rw [noLegacy]
    rfl

/-- A fresh cancellation successor was not part of the old typed cut.
The actual first installing compare-and-set stamps its inherited entry. -/
theorem actualFirstCASInstallsSeededNudge (r : Runner Original) (boot : Boots r)
    (m issue fence owed : Nat) (old target : Mode) (abort : Bool) (limits : Limits)
    (configured : (r.state m).native.limits = some limits)
    (conclusion : CutoverConclusion r m issue fence old target abort)
    (entry : NativeDutyDrain.InheritedWorkerNudge)
    (stored : (r.state m).native.dutyDrain.workerNudges (issue, owed) = some entry)
    (uninstalled : entry.installed = none) (birthFence : entry.fence = fence)
    (scope : entry.source.clock.key.issue = issue)
    (source : (world (r.state m)).dispatch.obligations owed = some entry.source.clock)
    (pending : (world (r.state m)).dispatch.decided owed = none)
    (unwritten : (world (r.state m)).daemon.nudged owed = none)
    (noCut : (r.state m).native.dutyDrain.snapshots (issue, fence-1, .work owed) = none)
    (notLegacy : (r.state m).native.dutyDrain.legacyWorkerCuts (issue, fence-1, .work owed) = none) :
    (r.state (m+1)).native.dutyDrain.workerNudges (issue, owed) =
      some { entry with installed := some (if abort then fence+1 else fence) } := by
  let before := (r.state m).native.dutyDrain
  let installed := if abort then fence+1 else fence
  let resolved := before.conclude (timed (r.state m)) issue old (fence-1) (if abort then old else target) installed
  obtain ⟨noProposal, noFinal, _⟩ := typedRowsRequireSnapshot r boot m issue (fence-1) (.work owed) noCut notLegacy
  have empty : resolved.dispositions (issue, fence-1, .work owed) = none :=
    uncapturedAddressHasNoConclusion _ _ _ _ _ _ _ _ noProposal noFinal notLegacy
  have exactDebt : NativeDutyDrain.source (timed (r.state m)) (.work owed) = some (originalDebt entry) := by
    change ((world (r.state m)).dispatch.obligations owed).map _ = _
    rw [source]
    simp [originalDebt, unwritten]
  rw [cutoverWritesTypedConclusion r m issue fence target abort limits configured conclusion]
  exact initialInstallationCarriesWorkerNudge before resolved (timed (r.state m)) issue owed fence installed entry
    stored exactDebt scope uninstalled birthFence pending unwritten (fun d found => (by rw [empty] at found; cases found))

/-- An onward compare-and-set cannot restamp the entry from an old,
replayed successor. It uses the exact new carry from that same cut. -/
theorem actualOnwardCASRestampsNudge (r : Runner Original) (m issue fence owed : Nat)
    (old target : Mode) (abort : Bool) (limits : Limits)
    (configured : (r.state m).native.limits = some limits)
    (conclusion : CutoverConclusion r m issue fence old target abort)
    (entry : NativeDutyDrain.InheritedWorkerNudge)
    (stored : (r.state m).native.dutyDrain.workerNudges (issue, owed) = some entry)
    (previous : entry.installed = some (fence-1)) (scope : entry.source.clock.key.issue = issue)
    (source : (world (r.state m)).dispatch.obligations owed = some entry.source.clock)
    (pending : (world (r.state m)).dispatch.decided owed = none)
    (unwritten : (world (r.state m)).daemon.nudged owed = none)
    (fresh : (r.state m).native.dutyDrain.successors (issue, fence-1, .work owed) = none)
    (carried : (r.state (m+1)).native.dutyDrain.successors (issue, fence-1, .work owed) =
      some ⟨originalDebt entry, if abort then old else target, if abort then fence+1 else fence⟩)
    (final : (r.state (m+1)).native.dutyDrain.dispositions (issue, fence-1, .work owed) =
      some ⟨originalDebt entry, .carry⟩) :
    (r.state (m+1)).native.dutyDrain.workerNudges (issue, owed) =
      some { entry with installed := some (if abort then fence+1 else fence) } := by
  let before := (r.state m).native.dutyDrain
  let installed := if abort then fence+1 else fence
  let resolved := before.conclude (timed (r.state m)) issue old (fence-1) (if abort then old else target) installed
  have write := cutoverWritesTypedConclusion r m issue fence target abort limits configured conclusion
  rw [write] at carried final ⊢
  have exactDebt : NativeDutyDrain.source (timed (r.state m)) (.work owed) = some (originalDebt entry) := by
    change ((world (r.state m)).dispatch.obligations owed).map _ = _
    rw [source]
    simp [originalDebt, unwritten]
  exact onwardInstallationCarriesWorkerNudge before resolved (timed (r.state m)) issue owed fence installed entry
    (if abort then old else target) stored exactDebt scope previous fresh carried pending unwritten (fun d found => by
      change resolved.dispositions (issue, fence-1, .work owed) = some _ at final
      have same := Option.some.inj (found.symm.trans final)
      subst d
      intro bad
      cases bad)

#print axioms actualFirstCASInstallsSeededNudge
#print axioms actualOnwardCASRestampsNudge

end Engine.V7.Contracts.Proofs.R9BSilent
