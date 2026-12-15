import Cores.AcceptCore.Workflow.AwaitTransport

/-!
# An `AgentAvailable` that starts a held start whose agent is still busy: C5 lets it, `agent_available` refuses it

doc.go:382-387: "eligible core-owned waiters start in Since/task order. A running step or an earlier eligible legacy
or core waiter sharing either the logical agent or claim agent blocks it". C5's start arm (`StartCloseOK`,
`C5.lean:137-139`) lets a start close `started` at any `AgentAvailable` of the state's generation (`StartsAt`,
`C5.lean:132-134`): it does not read whether the start's agent is free or the start is first in the queue. The rule
is stated by `agent_available` (`Proofs.lean:8230-8234`), a theorem of `Workflow.step` itself through `StartPass`,
`StartReady` and `WaitReady` (`AgentWaitRules.lean:109-118`), not a `def` over a step function.

`C5Witness.waiting`: task `a` holds its implementer start (episode 1) on agent `x`, which task `b`'s running step
holds. At an `AgentAvailable` of generation 3 the copy starts nothing. `busyStart` is `Workflow.step` except at that
input, where it starts `a`'s start as the copy does once `b` has passed (`C5Witness.freed`): `close` started, then
`owe_task` and its `Open`. It satisfies `ValidReportAdvances` and all fifteen statements of `Transport.AllC5`
(`satisfies_all`), and fails `agent_available`'s statement put over it (`agent_available_refutes`).
-/

namespace AccCoreWf.AwaitBusyStart

open Workflow AwaitAgentRepeat AccCoreWf.Await

def s0 : State := C5Witness.waiting

def e0 : Event := NewAgentAvailable 300 3

/-- The copy's effects once agent `x` is free. -/
def effs : List Effect := (step C5Witness.freed e0).2

/-- The copy, but at `(s0, e0)` it starts `a`'s held start while `b` still runs under agent `x`. -/
def busyStart (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ((step C5Witness.freed e0).1, effs) else step s e

theorem other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : busyStart s e = step s e := by
  simp only [busyStart, h, ↓reduceIte]

theorem at_point : busyStart s0 e0 = ((step C5Witness.freed e0).1, effs) := by
  simp only [busyStart, and_self, ↓reduceIte]

/-- The case: `a`'s held start is not ready in `s0` (`b` runs under agent `x`), and the copy emits nothing there;
`busyStart` closes episode 1 `started` and owes `a`'s implementer. -/
theorem case_facts :
    s0.agentWaiters.map (·.episode) = [1] ∧ ¬ WaitReady s0 0 ∧ (step s0 e0) = (s0, []) ∧
    effs.map (·.kind) = [EffectClose, EffectOweTask, EffectOpen] ∧
    (effs.getD 0 default).close.episode = 1 ∧ (effs.getD 0 default).close.outcome = Core.Started := by
  decide +kernel

theorem satisfies_all : ValidReportAdvances busyStart ∧ AccWf.Transport.AllC5 busyStart := by
  have hk0 : PointKind e0 := Or.inr (Or.inr rfl)
  have H1 : ∀ s e, ¬ (s = s0 ∧ e = e0) → busyStart s e = step s e := fun s e h => other h
  have hother : ∀ s e, e.kind ≠ EventAgentAvailable → busyStart s e = step s e := fun s e hk =>
    H1 s e fun h => hk (by rw [h.2]; rfl)
  have hp : Paired s0 effs := by
    have h3 : effs = [effs.getD 0 default, effs.getD 1 default, effs.getD 2 default] := by decide +kernel
    rw [h3]
    exact paired_cons_plain (by decide +kernel) (by decide +kernel)
      (paired_pair (by decide +kernel) (o := (effs.getD 2 default).open) (by decide +kernel) (by decide +kernel)
        rfl trivial)
  have hnm : ∀ f ∈ effs, f.kind ≠ EffectMoot := by decide +kernel
  have hres : ∀ f ∈ effs, f.owe.resent = false := by decide +kernel
  refine ⟨vra_of_point busyStart s0 e0 (pointKind_not_report hk0) H1, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_⟩
  · -- OpenOnce
    intro s e
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      dsimp only
      rw [at_point]
      exact ⟨paired_next _ _ hp, paired_prev _ _ hp, fun hk => absurd hk (by decide),
        fun hk => absurd hk (by decide)⟩
    · have hc := open_once s e
      dsimp only at hc ⊢
      rw [H1 s e h]
      exact hc
  · -- ResendOpensNothing
    intro s e
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      dsimp only
      rw [at_point]
      intro i hi _ hr
      rw [hres _ (List.getElem_mem hi)] at hr
      exact absurd hr (by decide)
    · have hc := resend_opens_nothing s e
      dsimp only at hc ⊢
      rw [H1 s e h]
      exact hc
  · -- CloseOnlyAtOutcome: the one close is a start's, at an agent-available fact of the generation
    intro s e f hf hk
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [at_point] at hf ⊢
      have hf0 : f = effs.getD 0 default := by
        have hcl : ∀ g ∈ effs, g.kind = EffectClose → g = effs.getD 0 default := by decide +kernel
        exact hcl f hf hk
      subst hf0
      refine Or.inr ⟨by decide +kernel, by decide +kernel, s0.agentWaiters.getD 0 default,
        ⟨by decide +kernel, Or.inl (by decide +kernel), by decide +kernel, by decide +kernel⟩,
        Or.inl ⟨rfl, by decide +kernel⟩⟩
    · rw [H1 s e h] at hf ⊢
      exact close_only_at_outcome s e f hf hk
  · -- MootOnlyAtWithdrawal
    intro s e f hf hk
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [at_point] at hf
      exact absurd hk (hnm f hf)
    · rw [H1 s e h] at hf ⊢
      exact moot_only_at_withdrawal s e f hf hk
  · intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact work_point_closes_nothing s e he
  · intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact restart_changes_nothing s e he
  · intro s e he ha f hf
    rw [hother s e (by rw [he]; decide)] at ha hf
    rw [hother _ e (by rw [he]; decide)] at hf
    exact refused_again_opens_nothing s e he ha f hf
  · intro s e he f hf
    rw [hother s e (by rw [he]; decide)] at hf
    exact settle_start_only_ends s e he f hf
  · intro s e he g hg hend hpos o ho
    rw [hother s e (by rw [he]; decide)] at hg ho
    exact settle_start_leaves_nothing_owed s e he g hg hend hpos o ho
  · intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact await_agent_opens_one_start s e he
  · intro s e he hw
    rw [hother s e (by rw [he]; decide)]
    exact await_agent_held_changes_nothing s e he hw
  · intro s e he hId
    rw [hother s e (by rw [he]; decide), hother _ e (by rw [he]; decide)]
    exact await_agent_again_changes_nothing s e he hId
  · intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact settle_run_end_owes s e he
  · intro s e he
    simp only [hother s e (by rw [he]; decide)]
    exact await_agent_holds_start s e he
  · intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact delivered_closes s e he

/-- `agent_available`'s statement, over a step function. -/
def AgentAvailableRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAgentAvailable → e.agentGeneration = s.generation →
    (s.lingers = true → stepFn s e = ((reconciled s e.«at»).s, (reconciled s e.«at»).effects)) ∧
    (s.lingers = false → StartPass none (reconciled s e.«at»).s.agentWaiters.length 0 (reconciled s e.«at»)
      { s := (stepFn s e).1, effects := (stepFn s e).2, «at» := e.«at» })

/-- The copy meets it: `agent_available`, restated. -/
theorem copy_meets_rule : AgentAvailableRule step := fun s e hk hg => agent_available s e hk hg

/-- `busyStart` fails it: in `s0` the one held start is not ready, so the starting pass leaves the reconciled
stepping as it is, which emits nothing. -/
theorem agent_available_refutes : ¬ AgentAvailableRule busyStart := by
  intro h
  have h2 := (h s0 e0 rfl (by decide +kernel)).2 (by decide +kernel)
  have hl : (reconciled s0 e0.«at»).s.agentWaiters.length = 1 := by decide +kernel
  rw [hl, at_point] at h2
  unfold StartPass at h2
  have hnr : ¬ StartReady (reconciled s0 e0.«at»).s 0 := by decide +kernel
  have h0 := h2.2 fun hc => hnr hc.1
  unfold StartPass at h0
  have he := congrArg Stepping.effects h0
  dsimp only at he
  exact absurd he (by decide +kernel)

/-! ## The axioms check -/

/-- info: 'AccCoreWf.AwaitBusyStart.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccCoreWf.AwaitBusyStart.satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_all
/-- info: 'AccCoreWf.AwaitBusyStart.copy_meets_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets_rule
/-- info: 'AccCoreWf.AwaitBusyStart.agent_available_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_available_refutes

end AccCoreWf.AwaitBusyStart
