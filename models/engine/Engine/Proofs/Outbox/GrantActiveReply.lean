import Engine.Proofs.Outbox.GrantWindow
import Engine.Proofs.R9.OutboxEnable
import Engine.Proofs.R9.OutboxMode

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

theorem lastBefore (p : Nat → Prop) (first last : Nat) :
    (∀ j, first ≤ j → j < last → ¬ p j) ∨
      ∃ j, first ≤ j ∧ j < last ∧ p j ∧ ∀ k, j < k → k < last → ¬ p k := by
  classical
  induction last with
  | zero => exact Or.inl (fun j _ hi => (by omega : False).elim)
  | succ last ih =>
    by_cases new : first ≤ last ∧ p last
    · exact Or.inr ⟨last, new.1, Nat.lt_succ_self _, new.2, fun k lo hi => (by omega : False).elim⟩
    · rcases ih with none | ⟨j, lower, earlier, found, rest⟩
      · refine Or.inl (fun k lo hi selected => ?_)
        by_cases same : k = last
        · subst k
          exact new ⟨lo, selected⟩
        · exact none k lo (by omega) selected
      · refine Or.inr ⟨j, lower, by omega, found, fun k lo hi selected => ?_⟩
        by_cases same : k = last
        · subst k
          exact new ⟨by omega, selected⟩
        · exact rest k lo (by omega) selected

theorem exitHasInstalledEpoch {s : RuleRunner.State} {event : RuleRunner.Event} {issue : IssueId}
    (exit : DrainExitLabel s event issue) : ∃ generation, Ownership.Concludes s event issue generation := by
  rcases exit with ⟨epoch, target, label⟩ | ⟨epoch, label⟩ | ⟨attached, ⟨epoch, target, label⟩ | ⟨epoch, label⟩⟩
  · exact ⟨epoch, Or.inl ⟨epoch, target, label, rfl⟩⟩
  · exact ⟨epoch+1, Or.inr (Or.inl ⟨epoch, label, rfl⟩)⟩
  · exact ⟨epoch, Or.inr (Or.inr ⟨attached, Or.inl ⟨epoch, target, label, rfl⟩⟩)⟩
  · exact ⟨epoch+1, Or.inr (Or.inr ⟨attached, Or.inr ⟨epoch, label, rfl⟩⟩)⟩

theorem conclusionOpensGrantWindow (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (m issue id generation : Nat)
    (selected : Ownership.Concludes (r.state m) (r.event m) issue generation)
    (held : NativeDrain.HeldPendingGrant (timed (r.state m)) issue id) :
    ∃ mode row, (world (r.state (m+1))).dispatch.issues issue = some row ∧
      WorkWindowAt (r.state (m+1)) issue (.admissionGrant generation, id) row
        ⟨id, .admissionGrant generation, mode, generation⟩ := by
  have cfg : (r.state m).native.limits = some limits := (r.configurationIsImmutable m).trans config
  obtain ⟨mode, actual⟩ := Ownership.certifiedConclusionAt r m issue generation cfg selected
  have eligible := actual.cover.1 id held
  have unused := R9.nativeRowsHaveProvenance r boot m issue (.admissionGrant generation, id) eligible.2.2.2.2
  obtain ⟨recorded, _, undisposed, _⟩ := R9.handoverStartsUnanswered mode eligible unused.1 unused.2
  obtain ⟨row, found, stamp, exactMode⟩ := actual.reflection
  exact ⟨mode, row, found, by rw [actual.rows]; exact recorded, actual.installed.1, actual.installed.2.1,
    stamp, exactMode, by rw [actual.rows]; exact undisposed⟩

/-- A canonically successful pending grant at an active cut uses the stamp
from its reserve edge or the most recent same-issue generation handover. -/
theorem grantWindowFromHeldHistory (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n id : Nat) (res : Admission.Reservation)
    (source : Nat) (earlier : source < n) (first : Issue)
    (label : (r.event source).capturedFleet = some (.base (.admission (.reserve id))))
    (fresh : (fleet (r.state source)).grants id = none)
    (allocated : (fleet (r.state (source+1))).grants id = some res)
    (found : (world (r.state source)).dispatch.issues res.key.issue = some first)
    (held : ∀ j, source+1 ≤ j → j ≤ n → NativeDrain.HeldPendingGrant (timed (r.state j)) res.key.issue id)
    (active : ∃ mode, ((r.state n).native.drain.ledger (timed (r.state n)) res.key.issue).phase = .active mode) :
    ∃ row effect, (world (r.state n)).dispatch.issues res.key.issue = some row ∧
      WorkWindowAt (r.state n) res.key.issue (.admissionGrant row.modeEpoch, id) row effect := by
  rcases lastBefore (fun j => DrainExitLabel (r.state j) (r.event j) res.key.issue) (source+1) n with noExit | recent
  ·
    obtain ⟨opened, stored, initial⟩ := reserveOpensGrantWindow r boot limits config source res.key.issue id
      first res label found fresh allocated rfl
    obtain ⟨row, current, window⟩ := grantWindowThroughActive r boot limits config (source+1) n res.key.issue
      id first.modeEpoch (NativeDrain.issueMode first) (Nat.succ_le_of_lt earlier) opened stored initial held noExit active
    refine ⟨row, ⟨id, .admissionGrant first.modeEpoch, NativeDrain.issueMode first, first.modeEpoch⟩, current, ?_⟩
    rw [window.rowEpoch]
    exact window
  · obtain ⟨j, later, before, conclusion, noExit⟩ := recent
    obtain ⟨generation, actual⟩ := exitHasInstalledEpoch conclusion
    obtain ⟨mode, opened, stored, initial⟩ := conclusionOpensGrantWindow r boot limits config j res.key.issue id
      generation actual (held j later (Nat.le_of_lt before))
    obtain ⟨row, current, window⟩ := grantWindowThroughActive r boot limits config (j+1) n res.key.issue id
      generation mode (Nat.succ_le_of_lt before) opened stored initial (fun k lo hi => held k (by omega) hi)
      (fun k lo hi => noExit k (by omega) hi) active
    refine ⟨row, ⟨id, .admissionGrant generation, mode, generation⟩, current, ?_⟩
    rw [window.rowEpoch]
    exact window

theorem successfulGrantWindowAtActiveCut (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n id : Nat) (res : Admission.Reservation) (grant : V3.Grant)
    (sent : (fleet (r.state n)).grants id = some res) (route : res.route = .needsGrant)
    (unanswered : (fleet (r.state n)).grantReplies id = none)
    (success : ((fleet (r.state n)).admission.answer res).1 = .committed grant)
    (active : ∃ mode, ((r.state n).native.drain.ledger (timed (r.state n)) res.key.issue).phase = .active mode) :
    ∃ row effect, (world (r.state n)).dispatch.issues res.key.issue = some row ∧
      WorkWindowAt (r.state n) res.key.issue (.admissionGrant row.modeEpoch, id) row effect := by
  obtain ⟨source, earlier, first, label, fresh, allocated, found, held, _⟩ :=
    successfulPendingGrantHistory r boot n id res grant sent route unanswered success
  exact grantWindowFromHeldHistory r boot limits config n id res source earlier first label fresh allocated found held active

theorem successfulGrantEnabledAtActiveCut (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (m id : Nat) (res : Admission.Reservation) (grant : V3.Grant)
    (sent : (fleet (r.state m)).grants id = some res) (route : res.route = .needsGrant)
    (unanswered : (fleet (r.state m)).grantReplies id = none)
    (success : ((fleet (r.state m)).admission.answer res).1 = .committed grant)
    (quiet : (r.state m).native.pendingInput = none)
    (active : ∃ mode, ((r.state m).native.drain.ledger (timed (r.state m)) res.key.issue).phase = .active mode)
    (live : ((r.state m).native.drain.ledger (timed (r.state m)) res.key.issue).process ≠ .crashed) :
    ∃ event next, timedEvent event = some (.base (.admission (.reply id))) ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event := by
  obtain ⟨row, effect, seen, window⟩ := successfulGrantWindowAtActiveCut r boot limits config m id res grant
    sent route unanswered success active
  obtain ⟨event, next, selected, step, urgency, _⟩ := R9.activeGrantReplyEnabled (r.state m) id res sent route unanswered
    quiet (R9.bootedOutboxMode r boot (.grant id res) m sent) row effect seen window.queued
    ⟨live, window.active, window.epoch, window.rowEpoch, window.mode⟩
    (grantReceiptAbsent r boot limits config m res.key.issue id row.modeEpoch unanswered) window.undisposed
  have policy : r.policy m = Original := by simp [Runner.policy]
  exact ⟨event, next, selected, policy.symm ▸ step, policy.symm ▸ urgency⟩

#print axioms conclusionOpensGrantWindow
#print axioms exitHasInstalledEpoch
#print axioms grantWindowFromHeldHistory
#print axioms successfulGrantWindowAtActiveCut
#print axioms successfulGrantEnabledAtActiveCut

end Engine.V7.Contracts.Proofs.Outbox
