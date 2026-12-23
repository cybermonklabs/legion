import Engine.Proofs.R9A.AlternatingTimed

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

/-- The configured fair tape has a real unanswered reservation before its
Dispatch reply. Both service premises hold on this very tape. -/
theorem configuredOutboxPremises :
    ∃ (r : Runner Original) (input : InputTrace) (limits : Limits) (res : Admission.Reservation),
      Boots r ∧ CausalInputs r input ∧ DispatchService r ∧ DaemonService r ∧
      (r.state 0).native.limits = some limits ∧
      (fleet (r.state 3)).grants 3 = some res ∧ res.route = .needsGrant ∧
      (fleet (r.state 3)).grantReplies 3 = none ∧
      (fleet (r.state 4)).grantReplies 3 = some ((fleet (r.state 3)).admission.answer res).1 := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let beginning := R9A.alternatingPrefix merge
  let tail := R9A.alternatingSettledTail merge
  let run := beginning.join tail rfl rfl rfl
  have fair : Temporal run := R9A.alternatingTemporal merge
  have causal := R9A.alternatingCausalInputs merge
  have boot : Boots run := by
    refine ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
    · intro cursor tracked
      exact (Option.some.inj tracked).symm
    · intro cursor impossible
      cases impossible
  let res : Admission.Reservation := ⟨3, ⟨0, 0⟩, ⟨1, 0⟩, .needsGrant⟩
  refine ⟨run, _, {}, res, boot, causal, fair.2.1, fair.1, rfl, rfl, rfl, rfl, rfl⟩

#print axioms configuredOutboxPremises

end Engine.V7.Contracts.Proofs.Outbox
