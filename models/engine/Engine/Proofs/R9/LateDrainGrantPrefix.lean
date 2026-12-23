import Engine.Proofs.R9.LateDutyDrainCut
import Engine.Proofs.R9Wake.WakeReplaySender

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def appendGrantSender {rules : Rules} (p : FairContinuation.Prefix rules 8)
    (offered arrived received : RuleRunner.SenderState)
    (offer : ComposedStep rules (p.state 8) (p.sender 8) .dispatch
      (.sender (.offer (.grant 3))) (some (.offer (.grant 3))) (p.state 8) offered)
    (arrival : ComposedStep rules (p.state 8) offered .daemon
      (.sender (.arrive (.grant 3))) (some (.arrive (.grant 3))) (p.state 8) arrived)
    (accept : ComposedStep rules (p.state 8) arrived .daemon
      (.sender (.receive (.grant 3))) (some (.receive (.grant 3))) (p.state 8) received) :
    FairContinuation.Prefix rules 11 where
  state n := p.state (min n 8)
  owner n := if n < 8 then p.owner n else if n = 8 then .dispatch else .daemon
  event n := if n < 8 then p.event n else
    if n = 8 then .sender (.offer (.grant 3)) else
    if n = 9 then .sender (.arrive (.grant 3)) else .sender (.receive (.grant 3))
  sender n := if n ≤ 8 then p.sender n else if n = 9 then offered else if n = 10 then arrived else received
  senderEvent n := if n < 8 then p.senderEvent n else
    if n = 8 then some (.offer (.grant 3)) else
    if n = 9 then some (.arrive (.grant 3)) else some (.receive (.grant 3))
  valid n limit := by
    by_cases before : n < 8
    · have now : n ≤ 8 := by omega
      have next : n + 1 ≤ 8 := by omega
      simpa only [Nat.min_eq_left now, Nat.min_eq_left next, ite_eq_left before, ite_eq_left now, ite_eq_left next]
        using p.valid n before
    · have atSender : n = 8 ∨ n = 9 ∨ n = 10 := by omega
      rcases atSender with rfl | rfl | rfl
      · exact offer
      · exact arrival
      · exact accept

/-- The grant receipt occurs before the repeated late checks. Its actual
sender edges remain in the tape used for the Envoy service check. -/
theorem growingLateReceiptPrefix (merge : OpaqueMerge.State) :
    ∃ p : FairContinuation.Prefix growing 11, ∃ sender : RuleRunner.SenderState,
      p.state 11 = (growingLateTail merge sender).state 0 ∧ p.sender 11 = sender ∧
      p.state 0 = RuleRunner.grantLaunchState merge 0 ∧ p.sender 0 = {} ∧
      (∀ n, p.state n = (growingLatePrefix merge).state (min n 8)) ∧ (∀ n ≤ 8, p.sender n = {}) ∧
      (∀ n, p.owner n = if n < 8 then (growingLatePrefix merge).owner n else if n = 8 then .dispatch else .daemon) ∧
      (∀ n, p.event n = if n < 8 then (growingLatePrefix merge).event n else
        if n = 8 then .sender (.offer (.grant 3)) else
        if n = 9 then .sender (.arrive (.grant 3)) else .sender (.receive (.grant 3))) ∧
      (∀ n, p.senderEvent n = if n < 8 then none else
        if n = 8 then some (.offer (.grant 3)) else
        if n = 9 then some (.arrive (.grant 3)) else some (.receive (.grant 3))) ∧
      p.senderEvent 9 = some (.arrive (.grant 3)) ∧ RuleRunner.DurableReply (p.state 9) (.grant 3) ≠ none ∧
      sender.reply (.grant 3) ≠ none ∧
      ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none := by
  let p := growingLatePrefix merge
  have recorded : RuleRunner.RequestRecorded (p.state 8) (.grant 3) := by
    intro absent
    cases absent
  have durable : RuleRunner.DurableReply (p.state 8) (.grant 3) = some (.grant (.committed ⟨0, 2⟩)) := rfl
  obtain ⟨offered, arrived, received, offer, arrival, accept, stored, wires⟩ :=
    receiveCommittedGrant (p.state 8) 3 (.committed ⟨0, 2⟩) recorded durable rfl
  let boot := appendGrantSender p offered arrived received offer arrival accept
  refine ⟨boot, received, rfl, rfl, rfl, rfl, (fun _ => rfl), ?_, (fun _ => rfl), (fun _ => rfl), ?_, rfl, ?_, ?_, wires⟩
  · intro n before
    change (if n ≤ 8 then ({} : RuleRunner.SenderState) else _) = {}
    rw [ite_eq_left before]
  · intro n
    change (if n < 8 then (growingLatePrefix merge).senderEvent n else _) = _
    by_cases earlier : n < 8 <;> simp [earlier, growingLatePrefix]
  · change RuleRunner.DurableReply (p.state 8) (.grant 3) ≠ none
    rw [durable]
    intro absent
    cases absent
  · rw [stored]
    intro absent
    cases absent

#print axioms growingLateReceiptPrefix

theorem fixedLateReceiptPrefix (merge : OpaqueMerge.State) :
    ∃ p : FairContinuation.Prefix Original 11, ∃ sender : RuleRunner.SenderState,
      p.state 11 = (fixedLateTail merge sender).state 0 ∧ p.sender 11 = sender ∧
      p.state 0 = RuleRunner.grantLaunchState merge 0 ∧ p.sender 0 = {} ∧
      (∀ n, p.state n = (fixedLatePrefix merge).state (min n 8)) ∧ (∀ n ≤ 8, p.sender n = {}) ∧
      (∀ n, p.owner n = if n < 8 then growingPrefixOwner n else if n = 8 then .dispatch else .daemon) ∧
      (∀ n, p.event n = if n < 8 then growingPrefixEvent n else
        if n = 8 then .sender (.offer (.grant 3)) else
        if n = 9 then .sender (.arrive (.grant 3)) else .sender (.receive (.grant 3))) ∧
      (∀ n, p.senderEvent n = if n < 8 then none else
        if n = 8 then some (.offer (.grant 3)) else
        if n = 9 then some (.arrive (.grant 3)) else some (.receive (.grant 3))) ∧
      RuleRunner.DurableReply (p.state 9) (.grant 3) ≠ none ∧
      sender.reply (.grant 3) ≠ none ∧
      ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none := by
  let p := fixedLatePrefix merge
  have recorded : RuleRunner.RequestRecorded (p.state 8) (.grant 3) := by
    intro absent
    cases absent
  have durable : RuleRunner.DurableReply (p.state 8) (.grant 3) = some (.grant (.committed ⟨0, 2⟩)) := rfl
  obtain ⟨offered, arrived, received, offer, arrival, accept, stored, wires⟩ :=
    receiveCommittedGrant (p.state 8) 3 (.committed ⟨0, 2⟩) recorded durable rfl
  let boot := appendGrantSender p offered arrived received offer arrival accept
  refine ⟨boot, received, rfl, rfl, rfl, rfl, (fun _ => rfl), ?_, (fun _ => rfl), (fun _ => rfl), ?_, ?_, ?_, wires⟩
  · intro n before
    change (if n ≤ 8 then ({} : RuleRunner.SenderState) else _) = {}
    rw [ite_eq_left before]
  · intro n
    change (if n < 8 then none else _) = _
    rfl
  · change RuleRunner.DurableReply (p.state 8) (.grant 3) ≠ none
    rw [durable]
    intro absent
    cases absent
  · rw [stored]
    intro absent
    cases absent

#print axioms fixedLateReceiptPrefix

end Engine.V7.Contracts.Proofs.R9
