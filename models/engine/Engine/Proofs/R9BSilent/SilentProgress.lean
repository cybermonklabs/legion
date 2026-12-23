import Engine.Proofs.R9.SilentReceipt
import Engine.Proofs.R9.SilentService
import Engine.Proofs.R9BSilent.WorkDrainResolution

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- A continuously current native reader with the exact open duty cannot
remain unread. The scheduled intake itself sets its receipt and clock. -/
theorem persistentUnreadWorkGetsReceipt (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (attempt : SessionId) (limits : Limits) (daemon : DaemonService r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state n).keepsMode (timed (r.state n)))
    (persists : ∀ k ≥ n, DutyOpen (r.state k) key (.work id) ∧
      (timed (r.state k)).current key ∧ NativeSilentArchitect (r.state k) key attempt)
    (receiptOrUnread : ∀ k ≥ n, (r.state k).native.duties.reads (.work id, attempt) = none ∨
      ((r.state k).native.duties.reads (.work id, attempt) = some key ∧
        ∃ clock, (r.state k).native.firstDeliveryAt (.work id, attempt) = some clock)) :
    ∃ k ≥ n, (r.state k).native.duties.reads (.work id, attempt) = some key ∧
      ∃ clock, (r.state k).native.firstDeliveryAt (.work id, attempt) = some clock := by
  classical
  by_contra missing
  obtain ⟨_, _, _, _, _, _, _, _, _, service, _⟩ := daemon
  have always : ∀ j ≥ n, ∃ k ≥ j, DutyDeliveryEnabled r k (.work id) attempt := by
    intro j lower
    obtain ⟨k, later, quiet⟩ := R9.nextQuietSample r limits j configured
    have after := Nat.le_trans lower later
    obtain ⟨opened, current, reader⟩ := persists k after
    have unread := (receiptOrUnread k after).resolve_right (fun receipt => missing ⟨k, after, receipt⟩)
    exact ⟨k, later, R9.workDutyDeliveryOffered r k id key attempt opened current reader unread quiet
      (R9.modeFramePersists r n mode k after)⟩
  obtain ⟨k, later, owner, selected, enabled⟩ := service id attempt n always
  exact missing ⟨k + 1, Nat.le_trans later (Nat.le_succ _),
    R9.selectedWorkDeliveryRecordsClock r k id key attempt owner selected enabled (persists k later).1⟩

#print axioms persistentUnreadWorkGetsReceipt

end Engine.V7.Contracts.Proofs.R9BSilent
