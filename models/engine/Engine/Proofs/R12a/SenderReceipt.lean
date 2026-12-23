import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 RuleRunner

/-- The three real transport edges preserve the fleet sample, including
its clock and selected cutoff. The caller supplies the corresponding
raw arrival in the input script at the middle edge. -/
theorem settleNativeReply (rules : Rules) (s : RuleRunner.State) (before : SenderState)
    (req : RequestRef) (reply : ReplyPayload) (unbuffered : s.native.pendingInput = none)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
    (durable : DurableReply s req = some reply) (fresh : before.reply req = none)
    (notOffered : before.offered req = none) (notArrived : before.arrived req = none) :
    ∃ offered arrived settled : SenderState,
      ComposedStep rules s before .dispatch (.sender (.offer req)) (some (.offer req)) s offered ∧
      ComposedStep rules s offered (SenderOwner req) (.sender (.arrive req)) (some (.arrive req)) s arrived ∧
      ComposedStep rules s arrived (SenderOwner req) (.sender (.receive req)) (some (.receive req)) s settled ∧
      settled.reply req = some reply ∧ settled.offered req = none ∧ settled.arrived req = none := by
  let offered := { before with offered := put before.offered req (some ()) }
  let arrived := { offered with arrived := put offered.arrived req (some ()) }
  have existsReply : DurableReply s req ≠ none := by intro missing; rw [durable] at missing; cases missing
  have offer : SenderStep s before .dispatch (.offer req) offered :=
    .offer _ _ nonWork recorded existsReply fresh notOffered
  have emitted : offered.offered req = some () := by simp [offered, put]
  have arrival : SenderStep s offered (SenderOwner req) (.arrive req) arrived :=
    .arrive _ _ nonWork emitted notArrived fresh
  have seen : arrived.arrived req = some () := by simp [arrived, put]
  have receipt := SenderStep.receive (s := s) arrived req reply nonWork recorded durable fresh emitted seen
  have urgent (action : SenderAction) : NativeUrgency.permits rules s (.sender action) :=
    Or.inr (Or.inl (by simp [Rules.allowsNormal, unbuffered]))
  have final := receipt.receivesDurable
  exact ⟨offered, arrived, _, ⟨rfl, ⟨rfl, offer⟩, urgent _⟩,
    ⟨rfl, ⟨rfl, arrival⟩, urgent _⟩, ⟨rfl, ⟨rfl, receipt⟩, urgent _⟩,
    final.2.2.1.trans durable, final.2.2.2⟩

#print axioms settleNativeReply

end Engine.V7.Contracts.Proofs.R12a
