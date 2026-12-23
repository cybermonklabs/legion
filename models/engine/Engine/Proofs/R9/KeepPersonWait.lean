import Engine.Proofs.R9.HeldWorkingSlot
import Engine.Proofs.R9.WaitAnswerFrame
import Engine.Proofs.R9.WaitRetentionFrame
import Engine.Proofs.R9A.LaunchFrame

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- An unanswered registration keeps the exact admitted slot and cannot
launch a replacement or notify again. Only the correlated authoritative
answer can change its answer row at this cut. -/
theorem certifiedKeepPersonWait (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) : KeepPersonWait r (project r input) := by
  intro n key ask waiting unanswered held
  obtain ⟨payload, found, belongs, _, registered, _, current⟩ := waiting
  have config : (r.state n).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, initial⟩ := causal.1
    exact (r.configurationIsImmutable n).trans initial
  refine ⟨?_, ?_, ?_, ?_⟩
  · rintro ⟨id, seen⟩
    obtain ⟨_, _, _, _, _, _, _, forbids, _⟩ := (R9A.architectLaunchWrites r n id key seen).2.1
    exact forbids ⟨ask, payload, registered, found, belongs, unanswered⟩
  · rintro ⟨_, absent, _⟩
    rw [found] at absent
    cases absent
  · intro _
    exact ⟨currentAdmittedSlotStays r boot n key current held, unansweredRegistrationStays r n key.issue ask registered unanswered⟩
  · intro written
    obtain ⟨owed, answerTo, selected, exactAsk⟩ := configuredAnswerOrigin r n ask input.limits config unanswered written
    exact ⟨answerTo, exactAsk, owed, answerTo, selected, exactAsk, rfl, written⟩

#print axioms certifiedKeepPersonWait

end Engine.V7.Contracts.Proofs.R9
