import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Contracts.Proofs.R12a2.CloseReceiptTail

open Engine.V6 RuleRunner

/-- Real records at the post-release state. Both terminal replies can differ
between paired arms without changing the request identities on the wire. -/
structure Replies (s : RuleRunner.State) (closeId : Nat) where
  separate : closeId ≠ 8
  closed : TerminalReply
  stopped : TerminalReply
  grantRecorded : RequestRecorded s (.grant 3)
  closeRecorded : RequestRecorded s (.terminal closeId)
  stopRecorded : RequestRecorded s (.terminal 8)
  grantReply : DurableReply s (.grant 3) = some (.grant (.committed ⟨0, 2⟩))
  closeReply : DurableReply s (.terminal closeId) = some (.terminal closed)
  stopReply : DurableReply s (.terminal 8) = some (.terminal stopped)
  unbuffered : s.native.pendingInput = none

private def ReadGrant : SenderState := CloseMail.received {} (.grant 3) (.grant (.committed ⟨0, 2⟩))
private def ReadClose (closeId : Nat) (closed : TerminalReply) : SenderState :=
  CloseMail.received ReadGrant (.terminal closeId) (.terminal closed)

def done {s closeId} (replies : Replies s closeId) : SenderState :=
  CloseMail.received (ReadClose closeId replies.closed) (.terminal 8) (.terminal replies.stopped)

def mailbox {s closeId} (replies : Replies s closeId) : Nat → SenderState
  | 0 => {}
  | 1 => CloseMail.offered {} (.grant 3)
  | 2 => CloseMail.arrived {} (.grant 3)
  | 3 => ReadGrant
  | 4 => CloseMail.offered ReadGrant (.terminal closeId)
  | 5 => CloseMail.arrived ReadGrant (.terminal closeId)
  | 6 => ReadClose closeId replies.closed
  | 7 => CloseMail.offered (ReadClose closeId replies.closed) (.terminal 8)
  | 8 => CloseMail.arrived (ReadClose closeId replies.closed) (.terminal 8)
  | _ => done replies

def senderLabel (closeId : Nat) : Nat → SenderAction
  | 0 => .offer (.grant 3)
  | 1 => .arrive (.grant 3)
  | 2 => .receive (.grant 3)
  | 3 => .offer (.terminal closeId)
  | 4 => .arrive (.terminal closeId)
  | 5 => .receive (.terminal closeId)
  | 6 => .offer (.terminal 8)
  | 7 => .arrive (.terminal 8)
  | _ => .receive (.terminal 8)

def owner (closeId n : Nat) : Part :=
  match senderLabel closeId n with
  | .offer _ => .dispatch
  | .arrive req | .receive req | .silence req | .lose req | .retry req => SenderOwner req

private theorem mailboxStep {rules : Rules} {s closeId} (replies : Replies s closeId)
    (n : Nat) (within : n < 9) :
    ComposedStep rules s (mailbox replies n) (owner closeId n) (.sender (senderLabel closeId n))
      (some (senderLabel closeId n)) s (mailbox replies (n + 1)) := by
  have grantNotWork (id : Nat) : RequestRef.grant 3 ≠ .work id := by intro impossible; cases impossible
  have terminalNotWork (key id : Nat) : RequestRef.terminal key ≠ .work id := by
    intro impossible
    cases impossible
  have grantExchange := CloseMail.exchange (rules := rules) grantNotWork replies.grantRecorded
    replies.grantReply (CloseMail.vacantEmpty _) replies.unbuffered
  have closeFresh : CloseMail.vacant ReadGrant (.terminal closeId) :=
    CloseMail.receivedKeepsVacant (by intro impossible; cases impossible) (CloseMail.vacantEmpty _)
  have closeExchange := CloseMail.exchange (rules := rules) (terminalNotWork closeId) replies.closeRecorded
    replies.closeReply closeFresh replies.unbuffered
  have stopFresh : CloseMail.vacant (ReadClose closeId replies.closed) (.terminal 8) := by
    apply CloseMail.receivedKeepsVacant
    · intro same
      exact replies.separate (RequestRef.terminal.inj same).symm
    · exact CloseMail.receivedKeepsVacant (by intro impossible; cases impossible) (CloseMail.vacantEmpty _)
  have stopExchange := CloseMail.exchange (rules := rules) (terminalNotWork 8) replies.stopRecorded
    replies.stopReply stopFresh replies.unbuffered
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact grantExchange.1
  · exact grantExchange.2.1
  · exact grantExchange.2.2
  · exact closeExchange.1
  · exact closeExchange.2.1
  · exact closeExchange.2.2
  · exact stopExchange.1
  · exact stopExchange.2.1
  · exact stopExchange.2.2
  · omega

/-- Dispatch offers each durable reply; the same respective receiver records
its raw acceptance, then reads it. These nine edges never change the fleet. -/
def receiptPrefix {rules : Rules} {s closeId} (replies : Replies s closeId) :
    FairContinuation.Prefix rules 9 where
  state _ := s
  sender := mailbox replies
  owner := owner closeId
  event n := .sender (senderLabel closeId n)
  senderEvent n := some (senderLabel closeId n)
  valid := mailboxStep replies

theorem donePreservesGrant {s closeId} (replies : Replies s closeId) :
    (done replies).reply (.grant 3) = some (.grant (.committed ⟨0, 2⟩)) := by
  unfold done ReadClose ReadGrant
  rw [CloseMail.receivedKeepsOtherReply (by intro impossible; cases impossible),
    CloseMail.receivedKeepsOtherReply (by intro impossible; cases impossible)]
  exact CloseMail.receiptRecorded _ _ _

theorem doneRecordsClose {s closeId} (replies : Replies s closeId) :
    (done replies).reply (.terminal closeId) = some (.terminal replies.closed) := by
  unfold done ReadClose
  rw [CloseMail.receivedKeepsOtherReply (by intro same; exact replies.separate (RequestRef.terminal.inj same))]
  exact CloseMail.receiptRecorded _ _ _

theorem doneRecordsStop {s closeId} (replies : Replies s closeId) :
    (done replies).reply (.terminal 8) = some (.terminal replies.stopped) :=
  CloseMail.receiptRecorded _ _ _

theorem doneClearsOffers {s closeId} (replies : Replies s closeId) : ∀ req, (done replies).offered req = none :=
  CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)))

theorem doneClearsExpirations {s closeId} (replies : Replies s closeId) : ∀ req, (done replies).expired req = none :=
  CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)))

#print axioms done
#print axioms mailbox
#print axioms senderLabel
#print axioms owner
#print axioms receiptPrefix
#print axioms donePreservesGrant
#print axioms doneRecordsClose
#print axioms doneRecordsStop
#print axioms doneClearsOffers
#print axioms doneClearsExpirations

end Engine.V7.Contracts.Proofs.R12a2.CloseReceiptTail
