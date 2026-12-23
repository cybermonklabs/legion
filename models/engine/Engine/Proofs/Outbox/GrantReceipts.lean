import Engine.Proofs.Outbox.GrantHeld
import Engine.Proofs.Outbox.WorkReceipts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem noGrantCaptureWithoutReply {f t : TimedFleet.State} {event : TimedFleet.Event} {issue id epoch : Nat}
    (missing : t.fleet.grantReplies id = none) :
    NativeDrain.captureCommit f t event issue (.admissionGrant epoch, id) = false := by
  cases event <;> try rfl
  case base action =>
    cases action <;> try rfl
    case engine action =>
      cases action <;> try rfl
      all_goals cases ‹Engine.V6.Event› <;> rfl
    case admission action =>
      cases action <;> try rfl
      case reply => simp [NativeDrain.captureCommit, missing]
    case work action => cases action <;> rfl
    case terminal action => cases action <;> rfl

/-- No generation can acquire a commit receipt from a reserved slot alone or
from a handover. Only the exact successful reply can write such a receipt. -/
theorem grantReceiptAbsent (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id generation : Nat)
    (pending : (fleet (r.state n)).grantReplies id = none) :
    ((r.state n).native.drain.rows issue).receipts (.admissionGrant generation, id) = none := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
  | succ k ih =>
    have earlier := ih (unansweredGrantEarlier r (Nat.le_succ k) pending)
    cases sender : r.senderEvent k with
    | some action => rwa [((r.senderMoveAt k action).mp sender).2.1]
    | none =>
      have valid := r.valid k
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      cases label : (r.event k).capturedFleet with
      | none => rwa [uncapturedKeepsReceipts step label issue]
      | some event =>
        have enabled : (r.state k).native.limits.isSome = true := by rw [r.configurationIsImmutable, configured]; rfl
        have capture := (step.captureEdge enabled label).2.1
        have noCommit : NativeDrain.captureCommit (timed (r.state k)) (timed (r.state (k+1)))
            event issue (.admissionGrant generation, id) = false := noGrantCaptureWithoutReply pending
        rw [capture]
        simpa [NativeDrain.State.afterFleet, noCommit] using earlier

#print axioms grantReceiptAbsent

end Engine.V7.Contracts.Proofs.Outbox
