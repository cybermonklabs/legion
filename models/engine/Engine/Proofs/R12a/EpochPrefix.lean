import Engine.Proofs.R12a.GrantReady

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

abbrev earlyEpochRules : Rules := { gap := .countsActBeforeRetirement }

private theorem relaxedNative {s : RuleRunner.State} {t : TimedFleet.State} {e : TimedFleet.Event}
    (guard : Original.permitsNativeFleet s e t) : earlyEpochRules.permitsNativeFleet s e t := by
  cases cfg : s.native.limits with
  | none => simp [RuleRunner.Rules.permitsNativeFleet, cfg]
  | some limits =>
    simp only [RuleRunner.Rules.permitsNativeFleet, cfg] at guard ⊢
    obtain ⟨normal, allowed⟩ := guard
    refine ⟨normal, ?_⟩
    cases e <;> try exact allowed
    case start => exact ⟨allowed.1, Or.inr rfl, allowed.2.2⟩
    case worker => exact ⟨allowed.1, Or.inr rfl, allowed.2.2⟩
    case send =>
      exact ⟨allowed.1, fun a found => ⟨(allowed.2 a found).1, Or.inr rfl⟩⟩
    case base action =>
      cases action <;> try exact allowed
      case admission action => cases action <;> exact allowed
      case work action => cases action <;> exact allowed
      case engine action =>
        cases action <;> try exact allowed
        case engine action => cases action <;> exact allowed

private def OnPrefix : RuleRunner.Event → Prop
  | .fleet _ | .eligibility _ | .ingress (.ready _) | .acceptReady _ => True
  | _ => False

private theorem sameStepsUnderEpochFault {s t : RuleRunner.State} {p e}
    (actual : RuleRunner.Step Original s p e t) (prefixEvent : OnPrefix e) :
    RuleRunner.Step earlyEpochRules s p e t := by
  cases actual <;> try exact prefixEvent.elim
  case fleet =>
    exact .fleet _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
      (relaxedNative (by assumption)) (by assumption)
  case admission =>
    exact .admission _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
      (relaxedNative (by assumption)) (by assumption)
  case parent =>
    exact .parent _ (by assumption) (by assumption) (by assumption) (by assumption)
      (relaxedNative (by assumption)) (by assumption)
  case dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case ingress => exact .ingress _ _ (by assumption)
  case acceptReady id ticket next buffered pending sent current timely receives mode drain =>
    exact .acceptReady _ id ticket next buffered pending sent ⟨current.1, .inr (.inr rfl)⟩ timely receives mode drain
  case eligibility =>
    exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption)

/-- The first stop and resume are not seeded at the fork. The same eleven
configured events run under the selected epoch fault and the original. -/
theorem earlyEpochStopResumePrefix (merge : OpaqueMerge.State) (n : Nat) (valid : n < 11) :
    ComposedStep earlyEpochRules (stopResumeState merge n) {} (stopResumeOwner n) (stopResumeEvent n)
      none (stopResumeState merge (n + 1)) {} := by
  obtain ⟨actual, sender, urgent⟩ := stopResumePrefixStep merge n valid
  have event : OnPrefix (stopResumeEvent n) := by
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))))))) <;>
      first | trivial | omega
  exact ⟨sameStepsUnderEpochFault actual event, sender, urgent⟩

#print axioms earlyEpochStopResumePrefix

end Engine.V7.Contracts.Proofs.R12a
