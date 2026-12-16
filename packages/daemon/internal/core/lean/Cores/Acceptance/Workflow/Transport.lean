import Cores.Workflow.C5
import Cores.Workflow.AwaitAgentRepeat
import Cores.Workflow.C5Settle
import Cores.Workflow.C5Answers
import Cores.Workflow.C5Starts
import Cores.Workflow.C5Points
import Cores.Workflow.SettlePasses

/-!
# Acceptance helper: the step-function statements of `step-workflow` that a report-state-only change keeps

The twenty-one C5-side statements over a step function, of `C5.lean`, `AwaitAgentRepeat.lean`, `C5Settle.lean`,
`C5Answers.lean`, `C5Starts.lean`, `C5Points.lean` and `C5Queue.lean`, and beside them the settle statement
`SettlePassesAt` (`SettlePasses.lean`): at a `Settle` of a state whose task ids are distinct, C5's join cause and its
release entry are exact only together with it, so every module that checks a planted step against C5 checks it against
the settle too. At a taken report the join cause and the input-return entry are exact only together with the report
statement `ValidReportAdvances`, which is not in this list and states a taken report's cases rather than fixing its
answer whole. Both statements read every event of their kind. The entry's
other statements over a step function (the report rule, `PullRequestEventRule`) are not in the list.
`c5_of_report_state` shows that a step `b` which (H1) is the copy at every event that is not a report, (H2) emits the
copy's effects at every event, (H3) leaves the copy's applied keys, (H4) is the copy wherever the copy spends no key,
and (H5) leaves the copy's held starts, satisfies all twenty-two. So any planted step that only rewrites a field of the
state the copy leaves after a taken report, other than its held starts, meets every one of them, and only the report
rule can reject it.
-/

namespace AccWf.Transport

open Workflow AwaitAgentRepeat

/-- The twenty-one C5-side step-function statements of the entry, and the settle statement. -/
def AllC5 (b : State → Event → State × List Effect) : Prop :=
  OpenOnce b ∧ ResendOpensNothing b ∧ CloseOnlyAtOutcome b ∧ MootOnlyAtWithdrawal b ∧ WorkPointClosesNothing b ∧
    RestartChangesNothing b ∧ RefusedAgainOpensNothing b ∧ SettleStartOnlyEnds b ∧ SettleStartLeavesNothingOwed b ∧
    AwaitAgentOpensOneStart b ∧ AwaitAgentHeldChangesNothing b ∧ AwaitAgentAgainChangesNothing b ∧
    SettleRunEndOwes b ∧ AwaitAgentHoldsStart b ∧ DeliveredCloses b ∧ WithdrawalMootsStarts b ∧
    StaleAgentAvailableIsQuiet b ∧ HeldStartsKept b ∧ StartPointRule b ∧ AgentAvailableRule b ∧ WaitersKeepOrder b ∧
    SettlePassesAt b

theorem step_all : AllC5 step :=
  ⟨open_once, resend_opens_nothing, close_only_at_outcome, moot_only_at_withdrawal, work_point_closes_nothing,
    restart_changes_nothing, refused_again_opens_nothing, settle_start_only_ends, settle_start_leaves_nothing_owed,
    await_agent_opens_one_start, await_agent_held_changes_nothing, await_agent_again_changes_nothing,
    settle_run_end_owes, await_agent_holds_start, delivered_closes, withdrawal_moots_starts,
    stale_agent_available_is_quiet, held_starts_kept, start_point_rule, agent_available_rule, waiters_keep_order,
    settle_passes_step⟩

theorem c5_of_report_state (b : State → Event → State × List Effect)
    (H1 : ∀ s e, e.kind ≠ EventReport → b s e = step s e)
    (H2 : ∀ s e, (b s e).2 = (step s e).2)
    (H3 : ∀ s e, (b s e).1.applied = (step s e).1.applied)
    (H4 : ∀ s e, (step s e).1.applied = s.applied → b s e = step s e)
    (H5 : ∀ s e, (b s e).1.agentWaiters = (step s e).1.agentWaiters) : AllC5 b := by
  have hr : ∀ k : EventKind,
      k = EventWorkPoint ∨ k = EventRestart ∨ k = EventSettleStart ∨ k = EventAwaitAgent ∨ k = EventSettle →
      k ≠ EventReport := by
    intro k hk
    rcases hk with h | h | h | h | h <;> rw [h] <;> decide
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro s e
    have h := open_once s e
    dsimp only at h ⊢
    rw [H2]
    refine ⟨h.1, h.2.1, h.2.2.1, fun hk ht => ?_⟩
    have := h.2.2.2 hk ht
    unfold AppliedSame at this ⊢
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
    rw [H1 s e (hr _ (Or.inl hk))]
    exact work_point_closes_nothing s e hk
  · intro s e hk
    rw [H1 s e (hr _ (Or.inr (Or.inl hk)))]
    exact restart_changes_nothing s e hk
  · intro s e hk ha f hf
    rw [H3] at ha
    rw [H4 s e ha, H2] at hf
    exact refused_again_opens_nothing s e hk ha f hf
  · intro s e hk f hf
    rw [H1 s e (hr _ (Or.inr (Or.inr (Or.inl hk))))] at hf
    exact settle_start_only_ends s e hk f hf
  · intro s e hk g hg hend hpos o ho
    rw [H1 s e (hr _ (Or.inr (Or.inr (Or.inl hk))))] at hg ho
    exact settle_start_leaves_nothing_owed s e hk g hg hend hpos o ho
  · intro s e hk
    rw [H1 s e (hr _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))]
    exact await_agent_opens_one_start s e hk
  · intro s e hk hw
    rw [H1 s e (hr _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))]
    exact await_agent_held_changes_nothing s e hk hw
  · intro s e hk hid
    rw [H1 s e (hr _ (Or.inr (Or.inr (Or.inr (Or.inl hk))))),
      H1 _ e (hr _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))]
    exact await_agent_again_changes_nothing s e hk hid
  · intro s e hk
    rw [H1 s e (hr _ (Or.inr (Or.inr (Or.inr (Or.inr hk)))))]
    exact settle_run_end_owes s e hk
  · intro s e hk
    rw [H1 s e (hr _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))]
    exact await_agent_holds_start s e hk
  · intro s e hk
    rw [H1 s e (by rw [hk]; decide)]
    exact delivered_closes s e hk
  · intro s e hk hw w hm hep hg
    rw [H2]
    exact withdrawal_moots_starts s e hk hw w hm hep hg
  · intro s e hk hg
    rw [H1 s e (by rw [hk]; decide)]
    exact stale_agent_available_is_quiet s e hk hg
  · intro s e hids hroom w hw hep hmiss
    rw [H2] at hroom ⊢
    refine held_starts_kept s e hids hroom w hw hep ?_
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

#print axioms step_all
#print axioms c5_of_report_state

end AccWf.Transport
