import Cores.Daemon.WorkflowDeliveryProofs

namespace Daemon.Faults.WorkflowDeliveryNotice

open Daemon.WorkflowDeliveryWitness

def dropNoticeEntries (s : WorkflowDeliveryState) : WorkflowDeliveryState :=
  { s with workflow := { s.workflow with table := { s.workflow.table with
    entries := s.workflow.table.entries.filter fun entry => entry.id.kind != Workflow.ObligationNotice } } }

def onPublish (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  let r := stepWorkflowDelivery l dl s e
  if r.2.any (fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectPublish) then
    (dropNoticeEntries r.1, r.2)
  else r

def onAnyShown (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  let r := stepWorkflowDelivery l dl s e
  if e.part == partDelivery && e.delivery.kind == Delivery.EventNoticeShown then
    (dropNoticeEntries r.1, r.2)
  else r

def onAnyCarry (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  let r := stepWorkflowDelivery l dl s e
  if r.2.any (fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectNoticeCarried) then
    (dropNoticeEntries r.1, r.2)
  else r

def onRawTableCarry (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  if e.part == partTable && e.workflow.table.kind == "notice_carried" then
    let r := stepWorkflow l s.workflow e.workflow
    ({ s with workflow := r.1 }, r.2.map fun f =>
      { part := f.part, workflow := f, delivery := default })
  else stepWorkflowDelivery l dl s e

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem raw_table_carry_witness :
    held afterStop = true ∧
    held (onRawTableCarry defaultLimits Delivery.Witness.defaults afterStop rawCarry).1 = false ∧
    (onRawTableCarry defaultLimits Delivery.Witness.defaults afterStop rawCarry).1.notices =
      afterStop.notices ∧
    ((onRawTableCarry defaultLimits Delivery.Witness.defaults afterStop rawCarry).2.any
      fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectNoticeCarried) = false := by
  decide +kernel

#print axioms raw_table_carry_witness

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem raw_table_carry_refutes_contract : ¬ NoticeCarryRequired onRawTableCarry := by
  intro h
  have bound : WellBound afterStop binding := by decide +kernel
  have removed :
      (find? binding.ref
        (onRawTableCarry defaultLimits Delivery.Witness.defaults afterStop rawCarry).1.workflow.table.entries).isNone = true := by
    decide +kernel
  have source := (h defaultLimits Delivery.Witness.defaults afterStop rawCarry binding bound removed).1
  have wrong : rawCarry.part ≠ partDelivery := by decide
  exact wrong source

#print axioms raw_table_carry_refutes_contract

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem publish_fault_distinguished :
    held afterFailedPublish = true ∧
    (retryResult.2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectPublish &&
      f.delivery.publish.notice == binding.notice) = true ∧
    held retryResult.1 = true ∧
    held (onPublish defaultLimits Delivery.Witness.defaults afterFailedPublish retry).1 = false := by
  decide +kernel

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem wrong_attempt_fault_distinguished :
    held afterPublish = true ∧ held afterWrongAttempt = true ∧
    held (onAnyShown defaultLimits Delivery.Witness.defaults afterPublish
      (shown binding.notice 2)).1 = false := by
  decide +kernel

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem other_notice_fault_distinguished :
    binding.notice ≠ "another-notice" ∧ held afterOtherReady = true ∧
    (otherResult.2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == "another-notice") = true ∧
    held otherResult.1 = true ∧
    held (onAnyCarry defaultLimits Delivery.Witness.defaults afterOtherReady otherShown).1 = false := by
  decide +kernel

#print axioms publish_fault_distinguished
#print axioms wrong_attempt_fault_distinguished
#print axioms other_notice_fault_distinguished

end Daemon.Faults.WorkflowDeliveryNotice
