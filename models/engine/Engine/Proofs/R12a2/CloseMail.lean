import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2.CloseMail

open Engine.V6 RuleRunner

def offered (s : SenderState) (req : RequestRef) : SenderState :=
  { s with offered := put s.offered req (some ()) }

def arrived (s : SenderState) (req : RequestRef) : SenderState :=
  let f := offered s req
  { f with arrived := put f.arrived req (some ()) }

def received (s : SenderState) (req : RequestRef) (reply : ReplyPayload) : SenderState :=
  let f := arrived s req
  { f with
    reply := put f.reply req (some reply)
    offered := put f.offered req none
    arrived := put f.arrived req none
    expired := put f.expired req none }

def vacant (s : SenderState) (req : RequestRef) : Prop :=
  s.reply req = none ∧ s.offered req = none ∧ s.arrived req = none

theorem vacantEmpty (req : RequestRef) : vacant {} req := ⟨rfl, rfl, rfl⟩

theorem receivedKeepsVacant {s : SenderState} {req other : RequestRef} {reply : ReplyPayload}
    (different : other ≠ req) (before : vacant s other) : vacant (received s req reply) other := by
  simpa [vacant, received, arrived, offered, put, different] using before

theorem receiptRecorded (s : SenderState) (req : RequestRef) (reply : ReplyPayload) :
    (received s req reply).reply req = some reply := by simp [received, arrived, offered, put]

theorem receivedKeepsOtherReply {s : SenderState} {req other : RequestRef} {reply : ReplyPayload}
    (different : other ≠ req) : (received s req reply).reply other = s.reply other := by
  simp [received, arrived, offered, put, different]

theorem receivedClearsOffers {s : SenderState} {req : RequestRef} {reply : ReplyPayload}
    (empty : ∀ other, s.offered other = none) : ∀ other, (received s req reply).offered other = none := by
  intro other
  by_cases same : other = req <;> simp [received, arrived, offered, put, same, empty]

theorem receivedClearsExpirations {s : SenderState} {req : RequestRef} {reply : ReplyPayload}
    (empty : ∀ other, s.expired other = none) : ∀ other, (received s req reply).expired other = none := by
  intro other
  by_cases same : other = req <;> simp [received, arrived, offered, put, same, empty]

/-- Take the sender's actual offer, a correlated acceptance, and consumption
of Dispatch's durable reply. Request identity, not the reply value, selects
the shared outside input in a paired comparison. -/
theorem exchange {rules : Rules} {s : RuleRunner.State} {before : SenderState} {req : RequestRef} {reply : ReplyPayload}
    (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
    (durable : DurableReply s req = some reply) (fresh : vacant before req)
    (quiet : s.native.pendingInput = none) :
    ComposedStep rules s before .dispatch (.sender (.offer req)) (some (.offer req)) s (offered before req) ∧
    ComposedStep rules s (offered before req) (SenderOwner req) (.sender (.arrive req)) (some (.arrive req)) s
      (arrived before req) ∧
    ComposedStep rules s (arrived before req) (SenderOwner req) (.sender (.receive req)) (some (.receive req)) s
      (received before req reply) := by
  have urgent (act : SenderAction) : NativeUrgency.permits rules s (.sender act) := by
    unfold NativeUrgency.permits
    split <;> exact .inr (.inl (by simp [Rules.allowsNormal, quiet]))
  have present : DurableReply s req ≠ none := by rw [durable]; intro impossible; cases impossible
  have offered' : (offered before req).offered req = some () := by simp [offered, put]
  have arrived' : (arrived before req).arrived req = some () := by simp [arrived, put]
  exact ⟨⟨rfl, ⟨rfl, .offer _ _ nonWork recorded present fresh.1 fresh.2.1⟩, urgent _⟩,
    ⟨rfl, ⟨rfl, .arrive _ _ nonWork offered' fresh.2.2 fresh.1⟩, urgent _⟩,
    ⟨rfl, ⟨rfl, .receive _ _ _ nonWork recorded durable fresh.1 offered' arrived'⟩, urgent _⟩⟩
theorem normalLocalStep {rules : Rules} {s t : RuleRunner.State} {p e mail}
    (step : RuleRunner.Step rules s p e t) (normal : rules.allowsNormal s.native) :
    ComposedStep rules s mail p e none t mail := by
  refine ⟨step, rfl, ?_⟩
  unfold NativeUrgency.permits
  split
  · cases e <;> try exact .inr (.inl normal)
    case redeliverReady => cases step; assumption
  · exact .inr (.inl normal)

#print axioms normalLocalStep

theorem acceptReadyLocalStep {rules : Rules} {s t : RuleRunner.State} {id mail}
    (step : RuleRunner.Step rules s .daemon (.acceptReady id) t)
    (buffered : s.native.pendingInput = some (.ready id)) :
    ComposedStep rules s mail .daemon (.acceptReady id) none t mail := by
  refine ⟨step, rfl, ?_⟩
  unfold NativeUrgency.permits
  split <;> exact .inr (.inr ⟨.ready id, buffered, .inl rfl⟩)

#print axioms acceptReadyLocalStep


#print axioms offered
#print axioms arrived
#print axioms received
#print axioms vacant
#print axioms vacantEmpty
#print axioms receivedKeepsVacant
#print axioms receiptRecorded
#print axioms receivedKeepsOtherReply
#print axioms receivedClearsOffers
#print axioms receivedClearsExpirations
#print axioms exchange

end Engine.V7.Contracts.Proofs.R12a2.CloseMail
