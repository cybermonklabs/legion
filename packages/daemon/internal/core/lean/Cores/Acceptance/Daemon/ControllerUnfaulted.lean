import Cores.Daemon.Faults.RouteDropController
import Cores.Daemon.WorkflowOnce

/-! The acceptance review at 4426a10b6bae (F4, `ControllerUnfaulted.lean` on
`infra-6532/accept-core`): `workflow_controller_told` had no registered fault. `dropController`
(`Faults/RouteDropController.lean`, registered against it) drops every `controller_notice`. The
seven other per-step and run statements of that review hold of it (`drop_satisfies_others`), so of
those `workflow_controller_told` alone rejects it (`drop_rejected`). `WorkflowEffectIds`, added since,
rejects it too (`drop_rejected_ids`): at the controller point the table mints the notice's identity
and the step answers none. -/

namespace AcceptDaemon.ControllerUnfaulted

open Daemon Core Daemon.Faults.RouteDropController

theorem mem_drop {l : Limits} {s : WorkflowState} {e : WorkflowEvent} {f : WorkflowEffect}
    (h : f ∈ (dropController l s e).2) : f ∈ (stepWorkflow l s e).2 := (List.mem_filter.mp h).1

theorem mem_drop' {l : Limits} {s : WorkflowState} {e : WorkflowEvent} {f : WorkflowEffect}
    (h : f ∈ (stepWorkflow l s e).2) (hk : f.table.kind ≠ "controller_notice") :
    f ∈ (dropController l s e).2 :=
  List.mem_filter.mpr ⟨h, by simp [keep, hk]⟩

theorem drop_fst (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    (dropController l s e).1 = (stepWorkflow l s e).1 := rfl

theorem drop_created : WorkflowCreated dropController := by
  intro l s e
  obtain ⟨c1, c2, c3, c4, c5⟩ := workflow_obligation_created l s e
  rw [drop_fst]
  refine ⟨fun f hf => c1 f (mem_drop hf), c2, ?_, c4, fun f hf => c5 f (mem_drop hf)⟩
  intro hinv id x hx hn
  obtain ⟨hm, ha⟩ := c3 hinv id x hx hn
  refine ⟨hm, fun p hp => ?_⟩
  obtain ⟨g, hg, h1, h2, h3, h4, h5⟩ := ha p hp
  exact ⟨g, mem_drop' hg (by rw [h2]; decide), h1, h2, h3, h4, h5⟩

theorem drop_kept : WorkflowKept dropController := by
  intro l s e hinv id x hx
  rw [drop_fst]
  exact workflow_obligation_kept l s e hinv id x hx

theorem drop_owner_told : WorkflowOwnerTold dropController := by
  intro l s e hinv
  obtain ⟨o1, o2⟩ := workflow_owner_told_at_check l s e hinv
  refine ⟨fun x hp hk hpw hx hat hdue htold => ?_, fun f hf => o2 f (mem_drop hf)⟩
  rw [← o1 x hp hk hpw hx hat hdue htold]
  constructor
  · rintro ⟨f, hf, rest⟩
    exact ⟨f, mem_drop hf, rest⟩
  · rintro ⟨g, hg, h1, h2, h3, h4⟩
    exact ⟨g, mem_drop' hg (by rw [h2]; decide), h1, h2, h3, h4⟩

theorem drop_outage_holds : WorkflowOutageHolds dropController := by
  intro l s e hinv hoinv
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := workflow_outage_item_holds l s e hinv hoinv
  rw [drop_fst]
  refine ⟨h1, fun x hp hk hpo hx hat => ?_, fun f hf => h3 f (mem_drop hf), h4,
    fun f hf => h5 f (mem_drop hf), fun h0 hin hout => ?_, h7⟩
  · obtain ⟨hin, hjoin⟩ := h2 x hp hk hpo hx hat
    refine ⟨hin, fun h0 => ?_⟩
    obtain ⟨g, hg, g1, g2, g3, g4⟩ := hjoin h0
    exact ⟨g, mem_drop' hg (by rw [g2]; decide), g1, g2, g3, g4⟩
  · obtain ⟨g, hg, g1, g2, g3⟩ := h6 h0 hin hout
    exact ⟨g, mem_drop' hg (by rw [g2]; decide), g1, g2, g3⟩

theorem filter_keep : ∀ fs : List WorkflowEffect,
    (fs.filter keep).filter (·.part == partWorkflow) = fs.filter (·.part == partWorkflow)
  | [] => rfl
  | f :: fs => by
    by_cases hp : f.part = partTable
    · have hw : (f.part == partWorkflow) = false := by rw [hp]; decide
      by_cases hk : keep f = true
      · simp only [List.filter_cons, hk, ↓reduceIte, hw]
        exact filter_keep fs
      · simp only [List.filter_cons, hk, hw]
        simpa using filter_keep fs
    · have hk : keep f = true := by simp [keep, hp]
      simp only [List.filter_cons, hk, ↓reduceIte]
      rw [filter_keep fs]

theorem drop_forwards : WorkflowForwards dropController := by
  intro l s e
  show ((stepWorkflow l s e).2.filter keep).filter (·.part == partWorkflow) = _
  rw [filter_keep]
  exact workflow_forwards l s e

theorem drop_no_notice : WorkflowNoNotice dropController := by
  intro l s e
  rw [drop_fst]
  exact workflow_opens_no_notice l s e

theorem wfRunOf_drop (l : Limits) : ∀ (s : WorkflowState) (evs : List WorkflowEvent),
    wfRunOf dropController l s evs = wfRunOf stepWorkflow l s evs
  | _, [] => rfl
  | s, e :: es => wfRunOf_drop l (stepWorkflow l s e).1 es

theorem wfStateAt_drop (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (k : Nat) :
    wfStateAt dropController l s0 evs k = wfStateAt stepWorkflow l s0 evs k := wfRunOf_drop l _ _

theorem wfEffectsAt_drop (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (i : Nat)
    (a : WorkflowEffect) (ha : a ∈ wfEffectsAt dropController l s0 evs i) :
    a ∈ wfEffectsAt stepWorkflow l s0 evs i := by
  unfold wfEffectsAt at ha ⊢
  split at ha
  · rw [wfStateAt_drop] at ha
    exact mem_drop ha
  · simp at ha

theorem drop_deadline_met : WorkflowDeadlineMet dropController := by
  intro l s0 evs i j a ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt hlo hhi
  simp only [wfStateAt_drop]
  exact workflow_deadline_met l s0 evs i j a ev h0 (wfEffectsAt_drop l s0 evs i a ha) hp hk hpt hij hj
    hevp hevk hevref hevpt hlo hhi

theorem drop_satisfies_others :
    WorkflowCreated dropController ∧ WorkflowKept dropController ∧ WorkflowOwnerTold dropController ∧
      WorkflowOutageHolds dropController ∧ WorkflowForwards dropController ∧
      WorkflowNoNotice dropController ∧ WorkflowDeadlineMet dropController :=
  ⟨drop_created, drop_kept, drop_owner_told, drop_outage_holds, drop_forwards, drop_no_notice,
   drop_deadline_met⟩

theorem drop_rejected : ¬ WorkflowControllerTold dropController :=
  drop_controller_breaks_workflow_controller_told

open WorkflowWitness in
/-- At the implementer's obligation's controller point the table mints the notice's identity 4
and `dropController` answers nothing, so its counter is not the last identity it answers. -/
theorem drop_rejected_ids : ¬ WorkflowEffectIds dropController := by
  intro h
  have := h.1 defaultLimits delivering controllerPointDue
  revert this
  decide

/-- info: 'AcceptDaemon.ControllerUnfaulted.drop_created' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drop_created
/-- info: 'AcceptDaemon.ControllerUnfaulted.drop_satisfies_others' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drop_satisfies_others
/-- info: 'AcceptDaemon.ControllerUnfaulted.drop_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drop_rejected
/-- info: 'AcceptDaemon.ControllerUnfaulted.drop_rejected_ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drop_rejected_ids

end AcceptDaemon.ControllerUnfaulted
