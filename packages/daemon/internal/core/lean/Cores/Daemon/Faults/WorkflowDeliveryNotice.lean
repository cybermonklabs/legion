import Cores.Daemon.WorkflowDeliveryProofs

/-!
Planted faults of the stop-notice route. Four end a bound stop notice's obligation where
`NoticeCarryRequired` forbids it, and one keeps it where `NoticeCarrySufficient` ends it. Each
refutation states, at the same state and event, what the unchanged route does instead.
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

/-- Passes no delivery `notice_carried` to the table. In an admitted delivery step only those
carries change the route's workflow and bindings, and only they add effects of another part, so
keeping the step's starting workflow and bindings and its delivery effects drops exactly them. -/
def dropTableCarry (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  let r := stepWorkflowDelivery l dl s e
  if e.part == partDelivery && allowsWorkflowDelivery s e.delivery then
    ({ r.1 with workflow := s.workflow, notices := s.notices }, r.2.filter (·.part == partDelivery))
  else r

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- The route refuses the runner's carry and keeps the obligation; the fault ends it with no
delivery carry and keeps the binding. -/
theorem raw_table_carry_witness :
    WellBound afterStop binding ∧
    rawCarry.part ≠ partDelivery ∧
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

theorem raw_table_carry_refutes_contract :
    held (runEvent afterStop rawCarry) = true ∧ ¬ NoticeCarryRequired onRawTableCarry := by
  obtain ⟨bound, outside, kept, -, removed, -, -⟩ := raw_table_carry_witness
  refine ⟨kept, fun h => ?_⟩
  exact outside
    (h defaultLimits Delivery.Witness.defaults afterStop rawCarry binding bound removed).1

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- After a failed publish, the retry publishes the bound notice again: the route keeps the
obligation, the fault ends it. -/
theorem publish_fault_case :
    WellBound afterFailedPublish binding ∧
    retry.delivery.kind ≠ Delivery.EventNoticeShown ∧
    (retryResult.2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectPublish &&
      f.delivery.publish.notice == binding.notice) = true ∧
    held retryResult.1 = true ∧
    (find? binding.ref
      (onPublish defaultLimits Delivery.Witness.defaults afterFailedPublish retry).1.workflow.table.entries).isNone =
        true := by
  decide +kernel

theorem publish_fault_distinguished : held retryResult.1 = true ∧ ¬ NoticeCarryRequired onPublish := by
  obtain ⟨bound, notShown, -, kept, removed⟩ := publish_fault_case
  refine ⟨kept, fun h => ?_⟩
  exact notShown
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

def ownShown : WorkflowDeliveryEvent := shown binding.notice 1

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- Delivery carries attempt 1 of the bound notice: the route ends the obligation, the fault keeps
it. -/
theorem dropped_carry_case :
    binding.ref.kind = Workflow.ObligationNotice ∧
    (find? binding.ref afterPublish.workflow.table.entries).isSome = true ∧
    binding ∈ afterPublish.notices ∧
    ownShown.part = partDelivery ∧
    ownShown.delivery.kind = Delivery.EventNoticeShown ∧
    (∃ f ∈ (Delivery.step Delivery.Witness.defaults afterPublish.delivery ownShown.delivery).2,
      f.kind = Delivery.EffectNoticeCarried ∧ f.noticeCarried.notice = binding.notice) ∧
    (find? binding.ref (runEvent afterPublish ownShown).workflow.table.entries).isNone = true ∧
    (find? binding.ref
      (dropTableCarry defaultLimits Delivery.Witness.defaults afterPublish ownShown).1.workflow.table.entries).isNone =
        false := by
  decide +kernel

theorem dropped_carry_refutes_sufficient :
    (find? binding.ref (runEvent afterPublish ownShown).workflow.table.entries).isNone = true ∧
    ¬ NoticeCarrySufficient dropTableCarry := by
  obtain ⟨hkind, hheld, hmem, hpart, hshow, hcarry, ended, kept⟩ := dropped_carry_case
  refine ⟨ended, fun h => ?_⟩
  have h0 : Reached stepWorkflowDelivery defaultLimits Delivery.Witness.defaults
      WorkflowDeliveryWitness.initial := Reached.init rfl rfl
  have h1 : Reached stepWorkflowDelivery defaultLimits Delivery.Witness.defaults afterStop :=
    Reached.step (workflowDeliveryWorkflowEvent WorkflowWitness.stopped) h0
  have h2 : Reached stepWorkflowDelivery defaultLimits Delivery.Witness.defaults afterPublish :=
    Reached.step WorkflowDeliveryWitness.published h1
  have gone := h defaultLimits Delivery.Witness.defaults afterPublish ownShown binding
    (stop_only defaultLimits Delivery.Witness.defaults afterPublish h2) hkind hheld hmem hpart hshow hcarry
  exact Bool.false_ne_true (kept.symm.trans gone)

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.raw_table_carry_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms raw_table_carry_witness

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.raw_table_carry_refutes_contract' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms raw_table_carry_refutes_contract

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.publish_fault_case' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms publish_fault_case

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.publish_fault_distinguished' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms publish_fault_distinguished

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.wrong_attempt_fault_case' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms wrong_attempt_fault_case

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.wrong_attempt_fault_distinguished' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms wrong_attempt_fault_distinguished

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.other_notice_fault_case' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms other_notice_fault_case

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.other_notice_fault_distinguished' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms other_notice_fault_distinguished

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.dropped_carry_case' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms dropped_carry_case

/--
info: 'Daemon.Faults.WorkflowDeliveryNotice.dropped_carry_refutes_sufficient' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms dropped_carry_refutes_sufficient

end Daemon.Faults.WorkflowDeliveryNotice
