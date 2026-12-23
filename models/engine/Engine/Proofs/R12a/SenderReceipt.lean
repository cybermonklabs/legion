import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 RuleRunner

def replyOffered (before : SenderState) (req : RequestRef) : SenderState :=
  { before with offered := put before.offered req (some ()) }

def replyArrived (before : SenderState) (req : RequestRef) : SenderState :=
  { replyOffered before req with arrived := put before.arrived req (some ()) }

def replySettled (before : SenderState) (req : RequestRef) (reply : ReplyPayload) : SenderState :=
  let taken := replyArrived before req
  { taken with
    reply := put taken.reply req (some reply)
    offered := put taken.offered req none
    arrived := put taken.arrived req none
    expired := put taken.expired req none }

/-- The three real transport edges preserve the fleet sample, including
its clock and selected cutoff. The caller supplies the corresponding
raw arrival in the input script at the middle edge. -/
theorem settleNativeReplyEdges (rules : Rules) (s : RuleRunner.State) (before : SenderState)
    (req : RequestRef) (reply : ReplyPayload) (unbuffered : s.native.pendingInput = none)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
    (durable : DurableReply s req = some reply) (fresh : before.reply req = none)
    (notOffered : before.offered req = none) (notArrived : before.arrived req = none) :
    ComposedStep rules s before .dispatch (.sender (.offer req)) (some (.offer req)) s (replyOffered before req) ∧
      ComposedStep rules s (replyOffered before req) (SenderOwner req) (.sender (.arrive req)) (some (.arrive req))
        s (replyArrived before req) ∧
      ComposedStep rules s (replyArrived before req) (SenderOwner req) (.sender (.receive req)) (some (.receive req))
        s (replySettled before req reply) := by
  let offered := replyOffered before req
  let arrived := replyArrived before req
  have existsReply : DurableReply s req ≠ none := by intro missing; rw [durable] at missing; cases missing
  have offer : SenderStep s before .dispatch (.offer req) offered :=
    .offer _ _ nonWork recorded existsReply fresh notOffered
  have emitted : offered.offered req = some () := by simp [offered, replyOffered, put]
  have arrival : SenderStep s offered (SenderOwner req) (.arrive req) arrived :=
    .arrive _ _ nonWork emitted notArrived fresh
  have seen : arrived.arrived req = some () := by simp [arrived, replyArrived, put]
  have receipt := SenderStep.receive (s := s) arrived req reply nonWork recorded durable fresh emitted seen
  have urgent (action : SenderAction) : NativeUrgency.permits rules s (.sender action) := by
    unfold NativeUrgency.permits
    split <;> exact Or.inr (Or.inl (by simp [Rules.allowsNormal, unbuffered]))
  have composedReceive : ComposedStep rules s arrived (SenderOwner req) (.sender (.receive req))
      (some (.receive req)) s (replySettled before req reply) := by
    exact ⟨rfl, ⟨rfl, receipt⟩, urgent _⟩
  exact ⟨⟨rfl, ⟨rfl, offer⟩, urgent _⟩, ⟨rfl, ⟨rfl, arrival⟩, urgent _⟩, composedReceive⟩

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
  obtain ⟨offer, arrive, receive⟩ :=
    settleNativeReplyEdges rules s before req reply unbuffered nonWork recorded durable fresh notOffered notArrived
  exact ⟨_, _, _, offer, arrive, receive, by simp [replySettled, put]⟩

#print axioms replyOffered
#print axioms replyArrived
#print axioms replySettled
#print axioms settleNativeReplyEdges

#print axioms settleNativeReply

end Engine.V7.Contracts.Proofs.R12a
