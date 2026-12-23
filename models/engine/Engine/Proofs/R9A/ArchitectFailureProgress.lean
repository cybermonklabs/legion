import Engine.Proofs.R9A.ArchitectUniqueness
import Engine.Proofs.R9A.FailureFrame
import Engine.Proofs.R9A.NativeNoExhaustion

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- A failed pending architect leaves its run eligible for a replacement
with a bounded retry, without recording a legacy exhausted-run notice. -/
theorem architectFailureProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) :
    ∀ n id key, (fleet (r.state n)).engine.failures id = none →
      (∃ cause, (fleet (r.state (n + 1))).engine.failures id = some cause) →
      (world (r.state n)).daemon.attempts id = some ⟨key, .architect, .pending⟩ →
      ((fleet (r.state (n + 1))).admission.wanted key →
        (RuleRunner.nativeDeciderOwns (r.state (n + 1)).native.drain (timed (r.state (n + 1))) key →
          ArchitectOwed (r.state (n + 1)) key) ∧ key ∉ (world (r.state (n + 1))).daemon.exhausted ∧
        ∃ retry, (fleet (r.state (n + 1))).engine.retries key = some retry ∧
          retry.nextAt ≤ (timed (r.state n)).now + (timed (r.state n)).backoffCap) := by
  intro n id key fresh recorded pending wanted
  obtain ⟨attempts, retry⟩ := architectFailureWritesRetry r n id key fresh recorded pending
  refine ⟨fun owner => ⟨wanted, ?_, owner⟩, ?_, retry⟩
  · rintro ⟨other, a, found, keyed, role, running | waiting⟩
    all_goals
      rw [attempts] at found
      by_cases same : other = id
      · subst other
        have exactRow : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj (by simpa [put] using found)
        subst a
        contradiction
      · have foundBefore : (world (r.state n)).daemon.attempts other = some a := by simpa [put, same] using found
        have neqPhase : a.phase ≠ .ended := by
          intro ended
          simp_all
        exact same ((liveArchitectUnique r input boot cfg n id other key ⟨key, .architect, .pending⟩ a
          pending foundBefore rfl keyed rfl role (by intro eq; cases eq) neqPhase).symm)
  · rw [runsNotExhausted r boot (n+1)]
    exact List.not_mem_nil

#print axioms architectFailureProgress

end Engine.V7.Contracts.Proofs.R9A
