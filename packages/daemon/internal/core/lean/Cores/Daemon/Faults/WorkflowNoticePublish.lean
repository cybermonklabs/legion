import Cores.Daemon.WorkflowProofs

/-!
A publish request is an output, not an input, of this composed step. The current route has no
publish-result or listener-confirmation event, and no delivery core. This fault makes the actual
workflow `notice` output incorrectly close the open notice obligations as soon as it is emitted;
it does not model or invent an event for a publish result. The witness first opens the auditor's
notice, then applies a planner's pass that emits a separate workflow notice output. The real route
keeps the open notice; the fault removes it without a matching carried notice or withdrawal.
-/

namespace Daemon.Faults

open Daemon.WorkflowWitness

def emittedNotice (effects : List WorkflowEffect) : Bool :=
  effects.any fun f => f.part == partWorkflow && f.workflow.kind == Workflow.EffectNotice

/-- The erroneous route closes notices when a workflow notice is emitted for publication. -/
def stepNoticePublish (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  if emittedNotice r.2 then
    ({ r.1 with table := { r.1.table with
      entries := r.1.table.entries.filter fun x => x.id.kind != Workflow.ObligationNotice } }, r.2)
  else r

/-- The witness distinguishes publication intent from carrying the notice. -/
theorem notice_publish_witness :
    noticeRef.kind = Workflow.ObligationNotice ∧
    (find? noticeRef noticePublishState.table.entries).isSome = true ∧
    emittedNotice (stepWorkflow defaultLimits noticePublishState passed).2 = true ∧
    (find? noticeRef (stepWorkflow defaultLimits noticePublishState passed).1.table.entries).isSome = true ∧
    find? noticeRef (stepNoticePublish defaultLimits noticePublishState passed).1.table.entries = none := by
  decide

/-- Closing an open notice on publish violates the routed notice-retention contract. -/
theorem notice_publish_breaks_workflow_notice_kept : ¬ WorkflowNoticeKept stepNoticePublish := by
  intro h
  have hinv : Inv noticePublishState.table := by
    exact workflow_keeps_inv defaultLimits stopping stopped inv_empty
  have hn : noticeRef.kind = Workflow.ObligationNotice := by decide
  have hx : find? noticeRef noticePublishState.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  have hnone : find? noticeRef (stepNoticePublish defaultLimits noticePublishState passed).1.table.entries = none := by
    decide
  rcases h defaultLimits noticePublishState passed noticeRef x hinv hn hx with hstay | hcarried | hmoot
  · obtain ⟨x', hx', _⟩ := hstay
    rw [hnone] at hx'
    cases hx'
  · obtain ⟨hp, _, _⟩ := hcarried
    exact absurd hp (by decide)
  · obtain ⟨f, hf, hk, hid, _⟩ := hmoot
    exact workflow_no_notice_end noticePublishState passed noticeRef hn ⟨f, hf, Or.inr ⟨hk, hid⟩⟩

/-- info: 'Daemon.Faults.notice_publish_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notice_publish_witness
/--
info: 'Daemon.Faults.notice_publish_breaks_workflow_notice_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms notice_publish_breaks_workflow_notice_kept

end Daemon.Faults
