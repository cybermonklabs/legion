import Cores.Daemon.WorkflowDeliveryProofs

/-!
Planted faults of the stop-notice route. Each ends a bound stop notice's obligation where
`NoticeCarryRequired` forbids it, and each refutation states, at the same state and event, that the
unchanged route keeps that obligation.
-/

namespace Daemon.Faults.WorkflowDeliveryNotice

open Daemon.WorkflowDeliveryWitness

def dropNoticeEntries (s : WorkflowDeliveryState) : WorkflowDeliveryState :=
  { s with workflow := { s.workflow with table := { s.workflow.table with
    entries := s.workflow.table.entries.filter fun entry => entry.id.kind != Workflow.ObligationNotice } } }

/-- Ends every notice obligation in a step that publishes. -/
def onPublish (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  let r := stepWorkflowDelivery l dl s e
  if r.2.any (fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectPublish) then
    (dropNoticeEntries r.1, r.2)
  else r

/-- Ends every notice obligation at any `notice_shown`, whatever its attempt. -/
def onAnyShown (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  let r := stepWorkflowDelivery l dl s e
  if e.part == partDelivery && e.delivery.kind == Delivery.EventNoticeShown then
    (dropNoticeEntries r.1, r.2)
  else r

/-- Ends every notice obligation at any notice's carry. -/
def onAnyCarry (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  let r := stepWorkflowDelivery l dl s e
  if r.2.any (fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectNoticeCarried) then
    (dropNoticeEntries r.1, r.2)
  else r

/-- Applies a runner's table `notice_carried`, which the route refuses. -/
def onRawTableCarry (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  if e.part == partTable && e.workflow.table.kind == "notice_carried" then
    let r := stepWorkflow l s.workflow e.workflow
    ({ s with workflow := r.1 }, r.2.map fun f =>
      { part := f.part, workflow := f, delivery := default })
  else stepWorkflowDelivery l dl s e

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- The route refuses the runner's carry and keeps the obligation; the fault ends it with no
delivery carry and keeps the binding. -/
theorem raw_table_carry_witness :
    WellBound afterStop binding ∧
    held (runEvent afterStop rawCarry) = true ∧
    ((stepWorkflowDelivery defaultLimits Delivery.Witness.defaults afterStop rawCarry).2.any fun f =>
      f.part == partRoute && f.route.kind == refuseExternalNoticeCarried) = true ∧
    (find? binding.ref
      (onRawTableCarry defaultLimits Delivery.Witness.defaults afterStop rawCarry).1.workflow.table.entries).isNone =
        true ∧
    (onRawTableCarry defaultLimits Delivery.Witness.defaults afterStop rawCarry).1.notices =
      afterStop.notices ∧
    ((onRawTableCarry defaultLimits Delivery.Witness.defaults afterStop rawCarry).2.any
      fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectNoticeCarried) = false := by
  decide +kernel

theorem raw_table_carry_refutes_contract : ¬ NoticeCarryRequired onRawTableCarry := by
  intro h
  obtain ⟨bound, -, -, removed, -, -⟩ := raw_table_carry_witness
  exact (by decide : rawCarry.part ≠ partDelivery)
    (h defaultLimits Delivery.Witness.defaults afterStop rawCarry binding bound removed).1

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- After a failed publish, the retry publishes the bound notice again: the route keeps the
obligation, the fault ends it. -/
theorem publish_fault_case :
    WellBound afterFailedPublish binding ∧
    (retryResult.2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectPublish &&
      f.delivery.publish.notice == binding.notice) = true ∧
    held retryResult.1 = true ∧
    (find? binding.ref
      (onPublish defaultLimits Delivery.Witness.defaults afterFailedPublish retry).1.workflow.table.entries).isNone =
        true := by
  decide +kernel

theorem publish_fault_distinguished : held retryResult.1 = true ∧ ¬ NoticeCarryRequired onPublish := by
  obtain ⟨bound, -, kept, removed⟩ := publish_fault_case
  refine ⟨kept, fun h => ?_⟩
  exact (by decide : retry.delivery.kind ≠ Delivery.EventNoticeShown)
    (h defaultLimits Delivery.Witness.defaults afterFailedPublish retry binding bound removed).2.1

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- The bound notice went out as attempt 1; a show of attempt 2 is stale: the route keeps the
obligation, the fault ends it. -/
theorem wrong_attempt_fault_case :
    WellBound afterPublish binding ∧
    held afterWrongAttempt = true ∧
    (∀ n ∈ afterPublish.delivery.notices, n.id = binding.notice → n.attempt.n ≠ 2) ∧
    (find? binding.ref (onAnyShown defaultLimits Delivery.Witness.defaults afterPublish
      (shown binding.notice 2)).1.workflow.table.entries).isNone = true := by
  decide +kernel

theorem wrong_attempt_fault_distinguished :
    held afterWrongAttempt = true ∧ ¬ NoticeCarryRequired onAnyShown := by
  obtain ⟨bound, kept, stale, removed⟩ := wrong_attempt_fault_case
  refine ⟨kept, fun h => ?_⟩
  obtain ⟨-, -, -, ⟨n, hn, hid, -, hat, -⟩, -⟩ :=
    h defaultLimits Delivery.Witness.defaults afterPublish (shown binding.notice 2) binding bound removed
  exact stale n hn hid hat

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- The carry of L-8's stop notice: the route keeps L-7's obligation, the fault ends it. -/
theorem other_notice_fault_case :
    WellBound bothBound stopBinding ∧
    heldRef stopBinding.ref otherResult.1 = true ∧
    otherShown.delivery.noticeShown.notice ≠ stopBinding.notice ∧
    (find? stopBinding.ref
      (onAnyCarry defaultLimits Delivery.Witness.defaults bothBound otherShown).1.workflow.table.entries).isNone =
        true := by
  decide +kernel

theorem other_notice_fault_distinguished :
    heldRef stopBinding.ref otherResult.1 = true ∧ ¬ NoticeCarryRequired onAnyCarry := by
  obtain ⟨bound, kept, other, removed⟩ := other_notice_fault_case
  refine ⟨kept, fun h => ?_⟩
  exact other
    (h defaultLimits Delivery.Witness.defaults bothBound otherShown stopBinding bound removed).2.2.1

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.raw_table_carry_witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms raw_table_carry_witness

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.raw_table_carry_refutes_contract' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms raw_table_carry_refutes_contract

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.publish_fault_distinguished' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms publish_fault_distinguished

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.wrong_attempt_fault_distinguished' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms wrong_attempt_fault_distinguished

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.other_notice_fault_distinguished' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms other_notice_fault_distinguished

end Daemon.Faults.WorkflowDeliveryNotice
