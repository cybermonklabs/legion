import Cores.AcceptCore.Workflow.AwaitTransport

/-!
# The withdrawal and the stale agent-available fact: no statement says what they must do

doc.go:386-387: "AgentWaitsWithdrawn moots the named generation's core-owned starts on an actual run end, backlog or
project pause"; doc.go:235: of an `AgentAvailable`, "a stale generation does nothing". C5's start arm of
`MootOnlyAtWithdrawal` (`StartMootOK`, `StartWithdrawn`, `C5.lean:207-222`) ties each start moot to the named
generation and word, but asks none; `good_agentWaitsWithdrawn` (`C5.lean:3012`) is that same permission over the
copy. `agent_available` (`Proofs.lean:8230-8234`) states only an `AgentAvailable` of the state's generation. No
statement asks the withdrawal's moots, and none states the stale fact.

1. `silentWithdrawal` is `Workflow.step` except that every `AgentWaitsWithdrawn` changes nothing and emits nothing. It
   satisfies `ValidReportAdvances` and all fifteen statements of `Transport.AllC5` (`silent_satisfies_all`). In
   `C5Witness.waiting` (task `a` holds its start, episode 1, on agent `x`, which task `b`'s running step holds), the
   generation's backlog withdrawal moots episode 1 in the copy; after `silentWithdrawal` the start stays held, and
   once `b` has passed an `AgentAvailable` starts it (`close` started, `owe_task`) for an issue whose generation went
   to the backlog; after the copy nothing starts (`withdrawn_start_starts`).
2. `staleDrops` is `Workflow.step` except at one input: an `AgentAvailable` of generation 2 in `C5Witness.waiting`
   (generation 3), where it emits nothing, as the copy does, and drops the held starts. It satisfies the same
   statements (`stale_satisfies_all`). Once `b` has passed, an `AgentAvailable` of generation 3 starts `a`'s start
   in the copy, and nothing after `staleDrops`: the start obligation opened for episode 1 never closes
   (`stale_start_lost`).
-/

namespace AccCoreWf.AwaitWithdrawSilent

open Workflow AwaitAgentRepeat AccCoreWf.Await

/-- `b` has passed, so agent `x` is free. -/
def freeB (s : State) : State :=
  { s with tasks := s.tasks.map fun t => if t.id == "b" then { t with state := TaskPassed } else t }

def available : Event := NewAgentAvailable 400 3

/-! ## 1. A silent withdrawal -/

def silentWithdrawal (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAgentWaitsWithdrawn then (s, []) else step s e

theorem silent_other {s : State} {e : Event} (h : e.kind ≠ EventAgentWaitsWithdrawn) :
    silentWithdrawal s e = step s e := by
  simp only [silentWithdrawal, h, ↓reduceIte]

theorem silent_at {s : State} {e : Event} (h : e.kind = EventAgentWaitsWithdrawn) : silentWithdrawal s e = (s, []) := by
  simp only [silentWithdrawal, h, ↓reduceIte]

theorem silent_satisfies_all : ValidReportAdvances silentWithdrawal ∧ AccWf.Transport.AllC5 silentWithdrawal := by
  have hne : ∀ k : EventKind, k ≠ EventAgentWaitsWithdrawn →
      ∀ s e, e.kind = k → silentWithdrawal s e = step s e := fun k hk s e he => silent_other (by rw [he]; exact hk)
  refine ⟨fun s t r => ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · have heq : silentWithdrawal s (NewReport t r) = step s (NewReport t r) :=
      silent_other (show EventReport ≠ EventAgentWaitsWithdrawn by decide)
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc
  · intro s e
    by_cases h : e.kind = EventAgentWaitsWithdrawn
    · dsimp only
      rw [silent_at h]
      refine ⟨fun i hi => absurd hi (Nat.not_lt_zero _), fun i hi => absurd hi (Nat.not_lt_zero _),
        fun hk _ => absurd (hk.symm.trans h) (by decide), fun hk _ => absurd (hk.symm.trans h) (by decide)⟩
    · have hc := open_once s e
      dsimp only at hc ⊢
      rw [silent_other h]
      exact hc
  · intro s e
    by_cases h : e.kind = EventAgentWaitsWithdrawn
    · dsimp only; rw [silent_at h]; intro i hi; exact absurd hi (Nat.not_lt_zero _)
    · have hc := resend_opens_nothing s e
      dsimp only at hc ⊢
      rw [silent_other h]
      exact hc
  · intro s e f hf
    by_cases h : e.kind = EventAgentWaitsWithdrawn
    · rw [silent_at h] at hf; exact absurd hf List.not_mem_nil
    · rw [silent_other h] at hf ⊢; exact close_only_at_outcome s e f hf
  · intro s e f hf
    by_cases h : e.kind = EventAgentWaitsWithdrawn
    · rw [silent_at h] at hf; exact absurd hf List.not_mem_nil
    · rw [silent_other h] at hf ⊢; exact moot_only_at_withdrawal s e f hf
  · intro s e hk
    rw [hne _ (by decide) s e hk]; exact work_point_closes_nothing s e hk
  · intro s e hk
    rw [hne _ (by decide) s e hk]; exact restart_changes_nothing s e hk
  · intro s e hk ha f hf
    rw [hne _ (by decide) s e hk] at ha hf
    rw [hne _ (by decide) _ e hk] at hf
    exact refused_again_opens_nothing s e hk ha f hf
  · intro s e hk f hf
    rw [hne _ (by decide) s e hk] at hf; exact settle_start_only_ends s e hk f hf
  · intro s e hk g hg hend hpos o ho
    rw [hne _ (by decide) s e hk] at hg ho
    exact settle_start_leaves_nothing_owed s e hk g hg hend hpos o ho
  · intro s e hk
    rw [hne _ (by decide) s e hk]; exact await_agent_opens_one_start s e hk
  · intro s e hk hw
    rw [hne _ (by decide) s e hk]; exact await_agent_held_changes_nothing s e hk hw
  · intro s e hk hId
    rw [hne _ (by decide) s e hk, hne _ (by decide) _ e hk]; exact await_agent_again_changes_nothing s e hk hId
  · intro s e hk
    rw [hne _ (by decide) s e hk]; exact settle_run_end_owes s e hk
  · intro s e hk
    rw [hne _ (by decide) s e hk]; exact await_agent_holds_start s e hk
  · intro s e hk
    rw [hne _ (by decide) s e hk]; exact delivered_closes s e hk

def backlog : Event := NewAgentWaitsWithdrawn 300 3 Core.Backlog

/-- The copy moots episode 1 at the backlog withdrawal of generation 3, and then starts nothing once agent `x` is
free; after `silentWithdrawal` nothing is mooted and the withdrawn start starts. -/
theorem withdrawn_start_starts :
    (step C5Witness.waiting backlog).2.any
      (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 1) = true ∧
    (silentWithdrawal C5Witness.waiting backlog).2 = [] ∧
    (step (freeB (step C5Witness.waiting backlog).1) available).2 = [] ∧
    (step (freeB (silentWithdrawal C5Witness.waiting backlog).1) available).2.map (·.kind) =
      [EffectClose, EffectOweTask, EffectOpen] := by
  rw [silent_at rfl]
  decide +kernel

/-! ## 2. A stale agent-available fact that drops the held starts -/

def s0 : State := C5Witness.waiting

def stale : Event := NewAgentAvailable 300 2

def staleDrops (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = stale then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

theorem stale_other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = stale)) : staleDrops s e = step s e := by
  simp only [staleDrops, h, ↓reduceIte]

theorem stale_at : staleDrops s0 stale = ({ (step s0 stale).1 with agentWaiters := [] }, (step s0 stale).2) := by
  simp only [staleDrops, and_self, ↓reduceIte]

/-- The case: the fact is of generation 2 in a state of generation 3; the copy changes nothing and emits nothing;
`staleDrops` emits nothing and holds no start. -/
theorem stale_facts :
    s0.generation = 3 ∧ step s0 stale = (s0, []) ∧ s0.agentWaiters.map (·.episode) = [1] ∧
    (staleDrops s0 stale).2 = [] ∧ (staleDrops s0 stale).1.agentWaiters = [] := by
  rw [stale_at]
  decide +kernel

theorem stale_satisfies_all : ValidReportAdvances staleDrops ∧ AccWf.Transport.AllC5 staleDrops := by
  have hk0 : PointKind stale := Or.inr (Or.inr rfl)
  have H1 : ∀ s e, ¬ (s = s0 ∧ e = stale) → staleDrops s e = step s e := fun s e h => stale_other h
  have hnaw : stale.kind ≠ EventAwaitAgent := by decide
  refine ⟨vra_of_point staleDrops s0 stale (pointKind_not_report hk0) H1, ?_⟩
  exact c5_of_point' staleDrops s0 stale hk0 H1 (by rw [stale_at]) (fun h => absurd h hnaw)
    (dc_of_point staleDrops s0 stale H1 fun h => absurd h (by decide))
    (again_of_point' staleDrops s0 stale H1 (fun h => absurd h hnaw) fun h => absurd h hnaw)

/-- Once agent `x` is free, an agent-available fact of generation 3 starts `a`'s start (episode 1) after the copy's
step; after `staleDrops` it does nothing. -/
theorem stale_start_lost :
    (step (freeB (step s0 stale).1) available).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == 1) = true ∧
    step (freeB (staleDrops s0 stale).1) available = (freeB (staleDrops s0 stale).1, []) := by
  rw [stale_at]
  decide +kernel

/-! ## The axioms check -/

/--
info: 'AccCoreWf.AwaitWithdrawSilent.silent_satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms silent_satisfies_all
/--
info: 'AccCoreWf.AwaitWithdrawSilent.withdrawn_start_starts' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms withdrawn_start_starts
/-- info: 'AccCoreWf.AwaitWithdrawSilent.stale_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_facts
/--
info: 'AccCoreWf.AwaitWithdrawSilent.stale_satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stale_satisfies_all
/--
info: 'AccCoreWf.AwaitWithdrawSilent.stale_start_lost' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stale_start_lost

end AccCoreWf.AwaitWithdrawSilent
