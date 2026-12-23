import Engine.Proofs.R9BSilent.WorkerNudgeLineage

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open NativeDutyDrain (Debt Disposition InheritedWorkerNudge)
open OpaqueModeDrain (Mode)

private abbrev debtOf (entry : InheritedWorkerNudge) : Debt :=
  ⟨entry.source.clock.key, entry.source.clock.since, entry.source.clock.deadline, none⟩

/-- The legacy fence records the exact previously installed worker entry,
not a fresh clock or a newly selected nudge. -/
theorem legacyFenceCapturesInstalledNudge (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch id : Nat) (entry : InheritedWorkerNudge)
    (noPrevious : s.legacyWorkerCuts (issue, epoch, .work id) = none)
    (stored : s.workerNudges (issue, id) = some entry) (installed : entry.installed = some epoch)
    (scope : entry.source.clock.key.issue = issue) (source : NativeDutyDrain.source f (.work id) = some (debtOf entry))
    (undecided : (NativeDuties.world f).dispatch.decided id = none)
    (current : f.current entry.source.clock.key) :
    (s.fence f issue .a1 epoch).legacyWorkerCuts (issue, epoch, .work id) = some entry := by
  obtain ⟨row, found, key, active⟩ := current
  have visible : (NativeDuties.world f).dispatch.issues issue = some row := by simpa only [scope] using found
  have named : row.key issue = entry.source.clock.key := by simpa only [scope] using key.symm
  simp only [NativeDutyDrain.State.fence, eq_self, and_self, ite_true, noPrevious, Option.orElse_none, stored, Option.filter_some]
  change (if decide (entry.installed = some epoch) && (decide (entry.source.clock.key.issue = issue ∧
      NativeDutyDrain.source f (.work id) = some (debtOf entry) ∧ (NativeDuties.world f).dispatch.decided id = none) &&
      ((NativeDuties.world f).dispatch.issues issue).any (fun (x : Issue) =>
        letI : Decidable x.active := by unfold Issue.active; infer_instance
        decide (x.key issue = entry.source.clock.key ∧ x.active)))
      then some entry else none) = some entry
  simp [installed, scope, source, undecided, visible, named, active]

/-- While a captured legacy debt remains open on that run, the installing
compare-and-set writes its exact successor, with the original work clock. -/
theorem legacyConclusionCarriesExactNudgeDebt (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch id installed : Nat) (owner : Mode) (entry : InheritedWorkerNudge)
    (captured : s.legacyWorkerCuts (issue, epoch, .work id) = some entry)
    (stored : s.workerNudges (issue, id) = some entry)
    (scope : entry.source.clock.key.issue = issue) (source : NativeDutyDrain.source f (.work id) = some (debtOf entry))
    (undecided : (NativeDuties.world f).dispatch.decided id = none)
    (current : f.current entry.source.clock.key)
    (noClosed : ∀ row, (NativeDuties.world f).dispatch.issues issue = some row → row.closed ≠ some entry.source.clock.key)
    (noStopped : ∀ row, (NativeDuties.world f).dispatch.issues issue = some row →
      ∀ receipt, row.stopped = some receipt → receipt.stopped ≠ entry.source.clock.key)
    (noFinal : s.dispositions (issue, epoch, .work id) = none)
    (noSuccessor : s.successors (issue, epoch, .work id) = none) :
    let t := s.conclude f issue .a1 epoch owner installed
    t.dispositions (issue, epoch, .work id) = some ⟨debtOf entry, .carry⟩ ∧
    t.successors (issue, epoch, .work id) = some ⟨debtOf entry, owner, installed⟩ := by
  obtain ⟨row, found, key, active⟩ := current
  have visible : (NativeDuties.world f).dispatch.issues issue = some row := by simpa only [scope] using found
  have named : row.key issue = entry.source.clock.key := by simpa only [scope] using key.symm
  have noStop : row.stopped.any (fun stop => decide (stop.stopped = entry.source.clock.key)) = false := by
    cases stopped : row.stopped with
    | none => rfl
    | some receipt => simp [noStopped row visible receipt stopped]
  simp only [NativeDutyDrain.State.conclude, eq_self, and_self, ite_true, noFinal, noSuccessor, Option.orElse_none]
  have resolve : (s.conclude f issue .a1 epoch owner installed).dispositions (issue, epoch, .work id) =
      some ⟨debtOf entry, .carry⟩ := by
    simp only [NativeDutyDrain.State.conclude, eq_self, and_self, ite_true, noFinal, Option.orElse_none]
    change ((s.legacyWorkerCuts (issue, epoch, .work id)).bind fun record =>
      if s.workerNudges (issue, id) = some record then
        if ((NativeDuties.world f).dispatch.decided id).isSome then some (⟨debtOf record, .handled⟩ : Disposition)
        else if ((NativeDuties.world f).dispatch.issues issue).any (fun (x : Issue) =>
          decide (x.key issue ≠ record.source.clock.key ∨ x.closed = some record.source.clock.key) ||
          x.stopped.any (fun stop => decide (stop.stopped = record.source.clock.key))) then some ⟨debtOf record, .cancelled⟩
        else if decide (record.source.clock.key.issue = issue ∧ NativeDutyDrain.source f (.work id) = some (debtOf record) ∧
          (NativeDuties.world f).dispatch.decided id = none) &&
          ((NativeDuties.world f).dispatch.issues issue).any
            (fun (x : Issue) =>
              letI : Decidable x.active := by unfold Issue.active; infer_instance
              decide (x.key issue = record.source.clock.key ∧ x.active)) then some ⟨debtOf record, .carry⟩
        else none
      else none) = some ⟨debtOf entry, .carry⟩
    simp [captured, stored, undecided, scope, source, visible, named, active, noClosed row visible, noStop]
  simp only [NativeDutyDrain.State.conclude, eq_self, and_self, ite_true, noFinal, Option.orElse_none] at resolve
  rw [resolve]
  exact ⟨rfl, rfl⟩

#print axioms legacyFenceCapturesInstalledNudge
#print axioms legacyConclusionCarriesExactNudgeDebt

end Engine.V7.Contracts.Proofs.R9BSilent
