import Engine.Proofs.R12b.ReplayHistory

noncomputable section

namespace Engine.V7.Proofs.R12b.ReplayTrace

open Engine.V6 Contracts
open RuleRunner (DurableReply ReplyPayload RequestRef RequestRecorded SenderAction SenderState SenderStep)

private def grantReq : RequestRef := .grant 3
private def terminalReq : RequestRef := .terminal 4
private def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : ReplyPayload := .terminal .committed

private def offer (s : SenderState) (req : RequestRef) : SenderState :=
  { s with offered := put s.offered req (some ()) }
private def arrive (s : SenderState) (req : RequestRef) : SenderState :=
  { s with arrived := put s.arrived req (some ()) }
private def receive (s : SenderState) (req : RequestRef) (r : ReplyPayload) : SenderState :=
  { s with
    reply := put s.reply req (some r)
    offered := put s.offered req none
    arrived := put s.arrived req none
    expired := put s.expired req none }

private def grantOffered := offer {} grantReq
private def grantArrived := arrive grantOffered grantReq
private def grantReceived := receive grantArrived grantReq grantReply
private def terminalOffered := offer grantReceived terminalReq
private def terminalArrived := arrive terminalOffered terminalReq
def mailboxSettled := receive terminalArrived terminalReq stopReply

private def pendingSender : Nat → SenderState
  | 0 => {}
  | 1 => grantOffered
  | 2 => grantArrived
  | 3 => grantReceived
  | 4 => terminalOffered
  | 5 => terminalArrived
  | _ => mailboxSettled

private def senderOwner : Nat → Part
  | 0 | 3 => .dispatch
  | 1 | 2 => .daemon
  | _ => .agent
private def senderAction : Nat → SenderAction
  | 0 => .offer grantReq
  | 1 => .arrive grantReq
  | 2 => .receive grantReq
  | 3 => .offer terminalReq
  | 4 => .arrive terminalReq
  | _ => .receive terminalReq

private theorem mailboxStep (merge : OpaqueMerge.State) (n : Nat) (bound : n < 6) :
    SenderStep (commonSettlement merge) (pendingSender n) (senderOwner n) (senderAction n)
      (pendingSender (n + 1)) := by
  let s := commonSettlement merge
  rcases n with _ | _ | _ | _ | _ | _ | n
  · exact .offer (s := s) {} grantReq (by intro _ h; cases h) (by intro h; cases h)
      (by intro h; cases h) rfl rfl
  · exact .arrive (s := s) grantOffered grantReq (by intro _ h; cases h) rfl rfl rfl
  · exact .receive (s := s) grantArrived grantReq grantReply (by intro _ h; cases h)
      (by intro h; cases h) rfl rfl rfl rfl
  · exact .offer (s := s) grantReceived terminalReq (by intro _ h; cases h) (by intro h; cases h)
      (by intro h; cases h) rfl rfl
  · exact .arrive (s := s) terminalOffered terminalReq (by intro _ h; cases h) rfl rfl rfl
  · exact .receive (s := s) terminalArrived terminalReq stopReply (by intro _ h; cases h)
      (by intro h; cases h) rfl rfl rfl rfl
  · omega

/-- Both policies complete the same two durable request receipts using
real, separately recorded sender arrivals. -/
def receiptPrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    FairContinuation.Prefix (gapRules (selectedGap faulty)) 6 where
  state := fun _ => commonSettlement merge
  sender := pendingSender
  owner := senderOwner
  event := fun n => .sender (senderAction n)
  senderEvent := fun n => some (senderAction n)
  valid n earlier := ⟨rfl, ⟨rfl, mailboxStep merge n earlier⟩, Or.inr (Or.inl trivial)⟩

open FairContinuation (Prefix)

private def samples {α : Type} (cut : Nat) (first second : Nat → α) (n : Nat) : α :=
  if n < cut then first n else second (n - cut)

private theorem samplesAtOrBefore {α : Type} {cut n : Nat} (first second : Nat → α)
    (fits : second 0 = first cut) (early : n ≤ cut) : samples cut first second n = first n := by
  by_cases strict : n < cut
  · simp [samples, strict]
  · have equal : n = cut := by omega
    subst n
    simpa [samples] using fits

private def append {rules : Rules} {a b : Nat} (first : Prefix rules a) (second : Prefix rules b)
    (stateFits : second.state 0 = first.state a)
    (senderFits : second.sender 0 = first.sender a) : Prefix rules (a + b) where
  state := samples a first.state second.state
  sender := samples a first.sender second.sender
  owner := samples a first.owner second.owner
  event := samples a first.event second.event
  senderEvent := samples a first.senderEvent second.senderEvent
  valid n earlier := by
    by_cases left : n < a
    · have next : n + 1 ≤ a := by omega
      rw [samplesAtOrBefore _ _ stateFits (Nat.le_of_lt left),
        samplesAtOrBefore _ _ stateFits next,
        samplesAtOrBefore _ _ senderFits (Nat.le_of_lt left),
        samplesAtOrBefore _ _ senderFits next]
      simpa only [samples, ite_eq_left left] using first.valid n left
    · have right : n - a < b := by omega
      have next : ¬ n + 1 < a := by omega
      have index : n + 1 - a = n - a + 1 := by omega
      simpa only [samples, ite_eq_right left, ite_eq_right next, index] using second.valid (n - a) right

def reconnectWithReceipts (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (gapRules (selectedGap faulty)) 24 :=
  append (append (stopResumePrefix merge faulty) (settlementPrefix merge faulty) rfl rfl)
    (receiptPrefix merge faulty) rfl rfl

theorem reconnectPrefixEndpoints (merge : OpaqueMerge.State) (faulty : Bool) :
    let p := reconnectWithReceipts merge faulty
    p.state 0 = boot merge ∧ p.state 13 = resumed merge ∧
    p.event 13 = .gap (.reconnect 5) ∧ p.state 14 = afterReconnect merge faulty ∧
    p.state 24 = commonSettlement merge ∧ p.sender 24 = mailboxSettled := by
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

#print axioms reconnectPrefixEndpoints

#print axioms receiptPrefix

end Engine.V7.Proofs.R12b.ReplayTrace
