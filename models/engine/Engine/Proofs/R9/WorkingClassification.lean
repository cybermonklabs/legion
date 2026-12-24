import Engine.Proofs.R9.WorkingAdmission
import Engine.Proofs.R9.WorkingLegacy
import Engine.Proofs.R9.WorkingOutcomes
import Engine.Proofs.R9.WorkingArchitectCutover
import Engine.Proofs.R9.ExecutableOutboxes

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- The working reservation determines which actual mode and architect
case applies. Drain service and the running-reader case are separate
obligations; neither an uncommitted grant nor a bare mode bit can stand
in for these obligations. -/
theorem workingCasesOfDrainAndReaderService (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r)
    (config : (r.state 0).native.limits = some input.limits) (outboxes : OutboxProgress r)
    (drains : ∀ n key, (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state n) key.issue old target → CutoverOwed r n key)
    (readerService : ∀ n key reader, (timed (r.state n)).current key →
      (fleet (r.state n)).hasAdmittedSlot key →
      RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key →
      (world (r.state n)).currentArchitect key reader →
      ExecutableDuty r (project r input) n key ∨
        ∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none) :
    ∀ n key row, Working (r.state n) key → (world (r.state n)).dispatch.issues key.issue = some row →
      row.key key.issue = key → row.row.status ≠ .done →
      (∀ stop, row.stopped = some stop → stop.stopped ≠ key) →
      ExecutableDuty r (project r input) n key ∨ LiveRelease r n key ∨
        (∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none) ∨
        CutoverOwed r n key ∨ LegacyDeciderOwns r n key := by
  intro n key row working known same _ _
  rcases (show _ ∨ _ from Or.symm working) with pending | admitted
  · obtain ⟨res, held, belongs, needsGrant, canonical, unanswered⟩ := pending
    exact Or.inl (pendingGrantClassifies r (project r input) outboxes n key res held belongs needsGrant canonical unanswered)
  have current := admittedWorkingIsCurrent r boot n key row admitted known same
  cases phase : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase with
  | draining old target =>
    exact Or.inr (Or.inr (Or.inr (Or.inl (drains n key current admitted old target phase))))
  | active mode =>
    have reservation := admitted
    obtain ⟨res, held, belongs, _⟩ := reservation
    rcases admittedActiveDeciderClassifies r boot config n key row mode res
      ⟨⟨row, known, same, rfl⟩, held, belongs⟩ known phase with native | legacy
    · rcases nativeAdmittedArchitectCases r input boot causal service n key current admitted native with
        wait | owed | executable | ⟨reader, running⟩
      · exact Or.inr (Or.inr (Or.inl wait))
      · exact Or.inl (nativeArchitectDebtClassifies r input boot service config n key owed (fun j => drains j key))
      · exact Or.inl executable
      · rcases readerService n key reader current admitted native running with executable | wait
        · exact Or.inl executable
        · exact Or.inr (Or.inr (Or.inl wait))
    · exact Or.inr (Or.inr (Or.inr (Or.inr legacy)))

#print axioms workingCasesOfDrainAndReaderService

end Engine.V7.Contracts.Proofs.R9
