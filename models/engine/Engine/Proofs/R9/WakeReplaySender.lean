import Engine.Proofs.FairContinuation.ModelSchedule

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open RuleRunner (SenderState SenderAction SenderStep SenderOwner RequestRef ReplyPayload DurableReply RequestRecorded)
open FairContinuation (SenderNeed SenderOffer Cut)

/-- The bootstrap grant's reply is received through all three composed
sender edges; none modifies the tracked native state. -/
theorem receiveCommittedGrant (s : RuleRunner.State) (id : Nat) (reply : Admission.Reply)
    (recorded : RequestRecorded s (.grant id)) (durable : DurableReply s (.grant id) = some (.grant reply))
    (quiet : s.native.pendingInput = none) :
    ∃ offered arrived received : SenderState,
      ComposedStep Original s {} .dispatch (.sender (.offer (.grant id))) (some (.offer (.grant id))) s offered ∧
      ComposedStep Original s offered .daemon (.sender (.arrive (.grant id))) (some (.arrive (.grant id))) s arrived ∧
      ComposedStep Original s arrived .daemon (.sender (.receive (.grant id))) (some (.receive (.grant id))) s received ∧
      received.reply (.grant id) = some (.grant reply) ∧
      (∀ req, received.offered req = none ∧ received.arrived req = none ∧ received.expired req = none) := by
  let req := RequestRef.grant id
  let offered : SenderState := { offered := put (fun _ => none) req (some ()) }
  let arrived : SenderState := { offered with arrived := put offered.arrived req (some ()) }
  let received : SenderState := { arrived with reply := put arrived.reply req (some (.grant reply)),
    offered := put arrived.offered req none, arrived := put arrived.arrived req none,
    expired := put arrived.expired req none }
  have priority (action : SenderAction) : RuleRunner.NativeUrgency.permits Original s (.sender action) :=
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
  have noWork : ∀ work, req ≠ .work work := by intro _ different; cases different
  have nonempty : DurableReply s req ≠ none := by rw [durable]; intro absent; cases absent
  have offeredMove : SenderStep s {} .dispatch (.offer req) offered :=
    .offer _ _ noWork recorded nonempty rfl rfl
  have arrivedMove : SenderStep s offered .daemon (.arrive req) arrived :=
    .arrive _ _ noWork (by simp [offered, put]) rfl rfl
  have recvMove : SenderStep s arrived .daemon (.receive req) received :=
    .receive _ _ _ noWork recorded durable rfl (by simp [arrived, offered, put]) (by simp [arrived, put])
  refine ⟨offered, arrived, received, ⟨rfl, ⟨rfl, offeredMove⟩, priority _⟩,
    ⟨rfl, ⟨rfl, arrivedMove⟩, priority _⟩, ⟨rfl, ⟨rfl, recvMove⟩, priority _⟩, ?_, ?_⟩
  · simp [received, put, req]
  · intro other
    by_cases same : other = req <;> simp [received, arrived, offered, put, same]

/-- No sender service is continuously enabled once the sole recorded request
has a durable receipt, and every wire and expiry row is empty. -/
theorem settledGrantDisablesSenderService (s : RuleRunner.State) (sender : SenderState) (id : Nat)
    (onlyGrant : ∀ req, RequestRecorded s req → req = .grant id)
    (settled : sender.reply (.grant id) ≠ none)
    (wireEmpty : ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none)
    {owner : Part} {action : SenderAction} (service : SenderNeed owner action) :
    ¬ SenderOffer Original (⟨s, sender⟩ : Cut) owner action := by
  intro ⟨next, edge, _⟩
  cases service with
  | offer req =>
    cases edge with
    | offer _ _ _ recorded _ fresh _ => exact settled (onlyGrant req recorded ▸ fresh)
  | arrive req =>
    cases edge with
    | arrive _ _ _ offered _ _ => rw [(wireEmpty req).1] at offered; cases offered
  | receive req =>
    cases edge with
    | receive _ _ _ _ _ _ _ offered _ => rw [(wireEmpty req).1] at offered; cases offered
  | retry req =>
    cases edge with
    | retry _ _ _ _ _ expired => rw [(wireEmpty req).2.2] at expired; cases expired

#print axioms receiveCommittedGrant
#print axioms settledGrantDisablesSenderService

end Engine.V7.Contracts.Proofs.R9
