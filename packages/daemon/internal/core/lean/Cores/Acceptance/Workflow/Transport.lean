import Cores.Workflow.C5
import Cores.Workflow.AwaitAgentRepeat
import Cores.Workflow.C5Settle
import Cores.Workflow.C5Answers
import Cores.Workflow.C5Starts
import Cores.Workflow.C5Points
import Cores.Workflow.SettlePasses

/-!
# Acceptance helper: the step-function statements of `step-workflow` that a report-state-only change keeps

At a `Settle` of a state whose task ids are distinct, the obligation rules describe the join cause and release
entry without fixing the entire settle. Include `SettlePassesAt` so plants that meet the obligation rules must
still produce the exact settle. At a taken report, `ValidReportAdvances` reads the report's cases instead; it and
`PullRequestEventRule` are outside this bundle.

`c5_of_report_state` lets a plant change the state after a report that spends a key, as long as it keeps the copy's
effects, applied keys, and held starts. Such a plant can isolate what the report rule says about the task rather
than failing an obligation or settle rule first.
-/

namespace AccWf.Transport

open Workflow AwaitAgentRepeat

/-- The C5-side step-function statements of the entry, and the settle statement. -/
def AllC5 (b : State → Event → State × List Effect) : Prop :=
  OpenOnce b ∧ ResendOpensNothing b ∧ CloseOnlyAtOutcome b ∧ MootOnlyAtWithdrawal b ∧ WorkPointClosesNothing b ∧
    RefusedAgainOpensNothing b ∧ SettleStartOnlyEnds b ∧ SettleStartLeavesNothingOwed b ∧
    AwaitAgentOpensOneStart b ∧ AwaitAgentHeldChangesNothing b ∧ AwaitAgentAgainChangesNothing b ∧
    SettleRunEndOwes b ∧ AwaitAgentHoldsStart b ∧ DeliveredCloses b ∧ StaleAgentAvailableIsQuiet b ∧
    HeldStartsKept b ∧ StartPointRule b ∧ AgentAvailableRule b ∧ WaitersKeepOrder b ∧
    SettlePassesAt b ∧ AwaitAgentOpensAtGroupMembers b

theorem step_all : AllC5 step :=
  ⟨open_once, resend_opens_nothing, close_only_at_outcome, moot_only_at_withdrawal, work_point_closes_nothing,
    refused_again_opens_nothing, settle_start_only_ends, settle_start_leaves_nothing_owed,
    await_agent_opens_one_start, await_agent_held_changes_nothing, await_agent_again_changes_nothing,
    settle_run_end_owes, await_agent_holds_start, delivered_closes, stale_agent_available_is_quiet,
    held_starts_kept, start_point_rule, agent_available_rule, waiters_keep_order,
    settle_passes_step, await_agent_opens_at_group_members⟩

theorem c5_of_report_state (b : State → Event → State × List Effect)
    (H1 : ∀ s e, e.kind ≠ EventReport → b s e = step s e)
    (H2 : ∀ s e, (b s e).2 = (step s e).2)
    (H3 : ∀ s e, (b s e).1.applied = (step s e).1.applied)
    (H4 : ∀ s e, (step s e).1.applied = s.applied → b s e = step s e)
    (H5 : ∀ s e, (b s e).1.agentWaiters = (step s e).1.agentWaiters) : AllC5 b := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro s e
    have h := open_once s e
    dsimp only at h ⊢
    rw [H2]
    refine ⟨h.1, h.2.1, fun hk ht hA => ?_⟩
    have := h.2.2 hk ht hA
    rw [H3]
    exact this
  · intro s e
    have h := resend_opens_nothing s e
    dsimp only at h ⊢
    rw [H2]
    exact h
  · intro s e f hf hk
    rw [H2] at hf ⊢
    exact close_only_at_outcome s e f hf hk
  · intro s e f hf hk
    rw [H2] at hf ⊢
    exact moot_only_at_withdrawal s e f hf hk
  · intro s e hk
    rw [H1 s e (by rw [hk]; decide)]
    exact work_point_closes_nothing s e hk
  · intro s e hk hA ha f hf
    rw [H3] at ha
    rw [H4 s e ha, H2] at hf
    exact refused_again_opens_nothing s e hk hA ha f hf
  · intro s e hk f hf
    rw [H1 s e (by rw [hk]; decide)] at hf
    exact settle_start_only_ends s e hk f hf
  · intro s e hk g hg hend hpos hnr o ho
    rw [H1 s e (by rw [hk]; decide)] at hg ho
    exact settle_start_leaves_nothing_owed s e hk g hg hend hpos hnr o ho
  · intro s e hk
    rw [H1 s e (by rw [hk]; decide)]
    exact await_agent_opens_one_start s e hk
  · intro s e hk hw
    rw [H1 s e (by rw [hk]; decide)]
    exact await_agent_held_changes_nothing s e hk hw
  · intro s e hk hid
    rw [H1 s e (by rw [hk]; decide), H1 _ e (by rw [hk]; decide)]
    exact await_agent_again_changes_nothing s e hk hid
  · intro s e hk
    rw [H1 s e (by rw [hk]; decide)]
    exact settle_run_end_owes s e hk
  · intro s e hk
    rw [H1 s e (by rw [hk]; decide)]
    exact await_agent_holds_start s e hk
  · intro s e hk
    rw [H1 s e (by rw [hk]; decide)]
    exact delivered_closes s e hk
  · intro s e hk hg
    rw [H1 s e (by rw [hk]; decide)]
    exact stale_agent_available_is_quiet s e hk hg
  · intro s e hmint hfresh w hw hep hmiss
    rw [H2]
    refine held_starts_kept s e hmint (by rw [← H2]; exact hfresh) w hw hep ?_
    rw [← H5, ← H2]
    exact hmiss
  · intro s e hk hp
    rw [H1 s e (by rw [hk]; decide)]
    exact start_point_rule s e hk hp
  · intro s e hk hg
    rw [H1 s e (by rw [hk]; decide)]
    exact agent_available_rule s e hk hg
  · intro s e ho
    rw [H5]
    exact waiters_keep_order s e ho
  · intro s e he hN
    rw [H1 s e (by rw [he]; decide)]
    exact settle_passes_step s e he hN
  · intro s e he
    rw [H1 s e (by rw [he]; decide)]
    exact await_agent_opens_at_group_members s e he

#print axioms step_all
#print axioms c5_of_report_state

end AccWf.Transport
