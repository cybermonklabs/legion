import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance helper: a step that is the copy except at one input that is not a report

`b` is `Workflow.step` at every input but `(s0, e0)`, where `e0` is an `AwaitAgent`, a `Delivered` or an
`AgentAvailable`. Then `ValidReportAdvances b` holds (`vra_of_point`: that statement reads reports only), and where
`b` emits the copy's effects at `(s0, e0)` and the copy emits something there, every statement of
`Transport.AllC5` holds of `b` but `DeliveredCloses` and `AwaitAgentAgainChangesNothing`, the two that read the state
`b` leaves at such an input (`c5_of_point`). `dc_of_point` and `again_of_point` reduce those two to the one input.
-/

namespace AccCoreWf.Await

open Workflow AwaitAgentRepeat

/-- The three kinds of input a planted step of this helper changes. -/
def PointKind (e0 : Event) : Prop :=
  e0.kind = EventAwaitAgent ∨ e0.kind = EventDelivered ∨ e0.kind = EventAgentAvailable

theorem pointKind_not_report {e0 : Event} (h : PointKind e0) : e0.kind ≠ EventReport := by
  rcases h with h | h | h <;> rw [h] <;> decide

theorem vra_of_point (b : State → Event → State × List Effect) (s0 : State) (e0 : Event)
    (hk : e0.kind ≠ EventReport) (H1 : ∀ s e, ¬ (s = s0 ∧ e = e0) → b s e = step s e) :
    ValidReportAdvances b := by
  intro s t r
  have heq : b s (NewReport t r) = step s (NewReport t r) := H1 s _ (fun h => hk (by rw [← h.2]; rfl))
  have hc := valid_report_advances s t r
  unfold ValidReportAdvancesAt at hc ⊢
  rw [heq]
  exact hc

/-- `DeliveredCloses b` from the one input, where `b` is the copy elsewhere. -/
theorem dc_of_point (b : State → Event → State × List Effect) (s0 : State) (e0 : Event)
    (H1 : ∀ s e, ¬ (s = s0 ∧ e = e0) → b s e = step s e)
    (hpt : e0.kind = EventDelivered →
      (∀ o ∈ s0.owed, o.effect = e0.effect →
        (∃ f ∈ (b s0 e0).2, f.kind = EffectClose ∧ f.close.kind = ObligationStep ∧ f.close.episode = o.effect ∧
          f.close.outcome = Core.Delivered ∧ f.close.subject = subjectOf s0.issue o.task o.place o.role o.entry) ∧
        ∀ o' ∈ (b s0 e0).1.owed, o'.effect ≠ e0.effect) ∧
      ((∀ o ∈ s0.owed, o.effect ≠ e0.effect) → b s0 e0 = (s0, []))) :
    DeliveredCloses b := by
  intro s e he
  by_cases h : s = s0 ∧ e = e0
  · obtain ⟨rfl, rfl⟩ := h
    exact hpt he
  · rw [H1 s e h]
    exact delivered_closes s e he

/-- `AwaitAgentAgainChangesNothing b` from the one input, where `b` is the copy elsewhere and the copy emits
something at `(s0, e0)`. -/
theorem again_of_point' (b : State → Event → State × List Effect) (s0 : State) (e0 : Event)
    (H1 : ∀ s e, ¬ (s = s0 ∧ e = e0) → b s e = step s e) (hne : e0.kind = EventAwaitAgent → (step s0 e0).2 ≠ [])
    (hpt : e0.kind = EventAwaitAgent →
      0 ≤ s0.lastEffect.toInt ∧ s0.lastEffect.toInt + s0.owed.length + s0.agentWaiters.length < 2 ^ 63 - 1 →
      b (b s0 e0).1 e0 = ((b s0 e0).1, [])) :
    AwaitAgentAgainChangesNothing b := by
  intro s e he hId
  by_cases h : s = s0 ∧ e = e0
  · obtain ⟨rfl, rfl⟩ := h
    exact hpt he hId
  · rw [H1 s e h]
    have hcopy := await_agent_again_changes_nothing s e he hId
    by_cases h' : (step s e).1 = s0 ∧ e = e0
    · obtain ⟨h1, rfl⟩ := h'
      rw [h1] at hcopy
      exact absurd (congrArg Prod.snd hcopy) (hne he)
    · rw [H1 _ e h']
      exact hcopy

theorem again_of_point (b : State → Event → State × List Effect) (s0 : State) (e0 : Event)
    (H1 : ∀ s e, ¬ (s = s0 ∧ e = e0) → b s e = step s e) (hne : (step s0 e0).2 ≠ [])
    (hpt : e0.kind = EventAwaitAgent →
      0 ≤ s0.lastEffect.toInt ∧ s0.lastEffect.toInt + s0.owed.length + s0.agentWaiters.length < 2 ^ 63 - 1 →
      b (b s0 e0).1 e0 = ((b s0 e0).1, [])) :
    AwaitAgentAgainChangesNothing b :=
  again_of_point' b s0 e0 H1 (fun _ => hne) hpt

/-- Every statement of `Transport.AllC5` of a step that is the copy except at one input of `PointKind`, where it
emits the copy's effects (its state may differ), the copy emitting something there where that input is an
`AwaitAgent`. -/
theorem c5_of_point' (b : State → Event → State × List Effect) (s0 : State) (e0 : Event) (hk0 : PointKind e0)
    (H1 : ∀ s e, ¬ (s = s0 ∧ e = e0) → b s e = step s e) (H2 : (b s0 e0).2 = (step s0 e0).2)
    (hne : e0.kind = EventAwaitAgent → (step s0 e0).2 ≠ []) (hdc : DeliveredCloses b)
    (hag : AwaitAgentAgainChangesNothing b) :
    AccWf.Transport.AllC5 b := by
  have hk := pointKind_not_report hk0
  have H2' : ∀ s e, (b s e).2 = (step s e).2 := by
    intro s e
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      exact H2
    · rw [H1 s e h]
  have hother : ∀ s e, e.kind ≠ e0.kind → b s e = step s e := fun s e hne' =>
    H1 s e fun h => hne' (by rw [h.2])
  have hwp : EventWorkPoint ≠ e0.kind := by rcases hk0 with h | h | h <;> rw [h] <;> decide
  have hrs : EventRestart ≠ e0.kind := by rcases hk0 with h | h | h <;> rw [h] <;> decide
  have hss : EventSettleStart ≠ e0.kind := by rcases hk0 with h | h | h <;> rw [h] <;> decide
  have hst : EventSettle ≠ e0.kind := by rcases hk0 with h | h | h <;> rw [h] <;> decide
  have hrp : EventReport ≠ e0.kind := fun h => hk h.symm
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, hag, ?_, ?_, hdc⟩
  · intro s e
    have h := open_once s e
    dsimp only at h ⊢
    rw [H2']
    refine ⟨h.1, h.2.1, h.2.2.1, fun he ht => ?_⟩
    have := h.2.2.2 he ht
    rw [hother s e (by rw [he]; exact hrp)]
    exact this
  · intro s e
    have h := resend_opens_nothing s e
    dsimp only at h ⊢
    rw [H2']
    exact h
  · intro s e f hf hkf
    rw [H2'] at hf ⊢
    exact close_only_at_outcome s e f hf hkf
  · intro s e f hf hkf
    rw [H2'] at hf ⊢
    exact moot_only_at_withdrawal s e f hf hkf
  · intro s e he
    rw [hother s e (by rw [he]; exact hwp)]
    exact work_point_closes_nothing s e he
  · intro s e he
    rw [hother s e (by rw [he]; exact hrs)]
    exact restart_changes_nothing s e he
  · intro s e he ha f hf
    have h1 := hother s e (by rw [he]; exact hrp)
    rw [h1] at ha hf
    rw [hother _ e (by rw [he]; exact hrp)] at hf
    exact refused_again_opens_nothing s e he ha f hf
  · intro s e he f hf
    rw [hother s e (by rw [he]; exact hss)] at hf
    exact settle_start_only_ends s e he f hf
  · intro s e he g hg hend hpos o ho
    rw [hother s e (by rw [he]; exact hss)] at hg ho
    exact settle_start_leaves_nothing_owed s e he g hg hend hpos o ho
  · intro s e he
    rw [H2']
    exact await_agent_opens_one_start s e he
  · intro s e he hw
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      exact absurd (congrArg Prod.snd (await_agent_held_changes_nothing s e he hw)) (hne he)
    · rw [H1 s e h]
      exact await_agent_held_changes_nothing s e he hw
  · intro s e he
    rw [hother s e (by rw [he]; exact hst)]
    exact settle_run_end_owes s e he
  · intro s e he
    simp only [H2' s e]
    exact await_agent_holds_start s e he

theorem c5_of_point (b : State → Event → State × List Effect) (s0 : State) (e0 : Event) (hk0 : PointKind e0)
    (H1 : ∀ s e, ¬ (s = s0 ∧ e = e0) → b s e = step s e) (H2 : (b s0 e0).2 = (step s0 e0).2)
    (hne : (step s0 e0).2 ≠ []) (hdc : DeliveredCloses b) (hag : AwaitAgentAgainChangesNothing b) :
    AccWf.Transport.AllC5 b :=
  c5_of_point' b s0 e0 hk0 H1 H2 (fun _ => hne) hdc hag

/-! ## The axioms check -/

/-- info: 'AccCoreWf.Await.vra_of_point' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms vra_of_point
/-- info: 'AccCoreWf.Await.dc_of_point' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms dc_of_point
/-- info: 'AccCoreWf.Await.again_of_point' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms again_of_point
/-- info: 'AccCoreWf.Await.again_of_point'' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms again_of_point'
/-- info: 'AccCoreWf.Await.c5_of_point' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms c5_of_point
/-- info: 'AccCoreWf.Await.c5_of_point'' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms c5_of_point'

end AccCoreWf.Await
