import Cores.Daemon.WorkflowDeliveryStop
import Cores.Daemon.WorkflowDeliveryProofs

/-!
# Acceptance defect D8: a route that binds a stop's notice and never readies it

The acceptance review (406e842f) found that `stop_only`'s statement, `BindInv` and the table's `Inv`
in every reachable state, asks that every delivery notice has a binding, never that every binding
has a delivery notice. `noReady` is `stepWorkflowDelivery`, except that on a routed workflow or table
event it keeps delivery's state, its publishes and its effects as they were before the step: it
opens and binds the stop's notice obligation exactly as the copy does, and never readies the notice.
It satisfied that statement (`noReady_keeps_bindInv`, the review's `noReady_stop_only`),
`NoticeCarryRequired` and `NoticeCarrySufficient`, and reaches a bound and held stop notice that
delivery never received (`no_ready_strands_notice`, `stranded_reached`).

`stop_only` now states `StopOnly`: every binding's notice is held by delivery (`BindingsHeld`), and a
step that binds a stop readies its notice in that step (`StepReadies`). `noReady_rejected` and
`noReady_step_rejected` refute it for `noReady`; `copy_readies_stop` is the control, the copy on the
same step. The two carry statements constrain where a bound notice's obligation ends, which `noReady`
leaves as the copy does, so they still hold for it.
-/

namespace AcceptDaemon.NoReady

open Daemon Core Daemon.WorkflowDeliveryWitness Daemon.WorkflowWitness

def routedWorkflow (e : WorkflowDeliveryEvent) : Prop :=
  (e.part = partWorkflow ∨ e.part = partTable) ∧
    ¬ (e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried")

instance (e : WorkflowDeliveryEvent) : Decidable (routedWorkflow e) := by
  unfold routedWorkflow; infer_instance

def noReady (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent) :
    WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  if routedWorkflow e then
    ({ (stepWorkflowDelivery l dl s e).1 with delivery := s.delivery, publishes := s.publishes },
     (stepWorkflowDelivery l dl s e).2.filter (·.part != partDelivery))
  else stepWorkflowDelivery l dl s e

theorem noReady_other (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (h : ¬ routedWorkflow e) :
    noReady l dl s e = stepWorkflowDelivery l dl s e := by
  simp only [noReady, h, ite_false]

theorem noReady_workflow (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (h : routedWorkflow e) :
    (noReady l dl s e).1.workflow = (stepWorkflowDelivery l dl s e).1.workflow ∧
    (noReady l dl s e).1.notices = (stepWorkflowDelivery l dl s e).1.notices ∧
    (noReady l dl s e).1.delivery = s.delivery := by
  simp only [noReady, h, ite_true, and_self]

/-- The copy's fold over a step's stops never drops a delivery notice's key. -/
theorem fold_keys (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) :
    ∀ (fs : List WorkflowEffect) (r : WorkflowDeliveryRouting),
      ∀ k ∈ r.s.delivery.notices.map noticeKey,
        k ∈ (fs.foldl (workflowDeliveryStop l dl at_) r).s.delivery.notices.map noticeKey
  | [], _, _, hk => hk
  | g :: rest, r, k, hk => by
    rw [List.foldl_cons]
    apply fold_keys l dl at_ rest
    rcases stop_cases l dl at_ r g with ⟨hs, -⟩ | ⟨-, -, ev, hk1, ht, -, -, -, -, -, hd⟩
    · rw [hs]; exact hk
    · rw [hd]
      rcases (ready_step dl r.s.delivery ev hk1 ht).1 with he | ⟨he, -⟩
      · rw [he]; exact hk
      · rw [he]; exact List.mem_append_left _ hk

section
attribute [local irreducible] stepWorkflow workflowDeliveryStop

theorem step_keys (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (h : routedWorkflow e) :
    ∀ k ∈ s.delivery.notices.map noticeKey,
      k ∈ (stepWorkflowDelivery l dl s e).1.delivery.notices.map noticeKey := by
  intro k hk
  simp only [stepWorkflowDelivery, h.1, h.2, ↓reduceIte]
  generalize stepWorkflow l s.workflow e.workflow = p
  rcases p with ⟨w, wfx⟩
  exact fold_keys l dl _ wfx _ k hk
end

theorem noReady_bindInv (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (h : routedWorkflow e) (hb : BindInv s)
    (hr : BindInv (stepWorkflowDelivery l dl s e).1) : BindInv (noReady l dl s e).1 := by
  obtain ⟨hw, hn, hd⟩ := noReady_workflow l dl s e h
  obtain ⟨-, hids, hbound, hshaped, hcorr, hrefs⟩ := hr
  refine ⟨by rw [hd]; exact hb.1, by rw [hn]; exact hids, ?_, ?_, ?_, by rw [hn]; exact hrefs⟩
  · intro n hnm
    rw [hd] at hnm
    obtain ⟨n', hn', hkey⟩ :=
      List.mem_map.mp (step_keys l dl s e h (noticeKey n) (List.mem_map_of_mem hnm))
    obtain ⟨b, hbm, hbind⟩ := hbound n' hn'
    refine ⟨b, by rw [hn]; exact hbm, ?_⟩
    obtain ⟨hid, hiss, htel⟩ := key_eq hkey
    unfold StopBinding at hbind ⊢
    rw [← hid, ← hiss, ← htel]
    exact hbind
  · intro b hbm
    rw [hn] at hbm
    exact hshaped b hbm
  · intro id hid
    rw [hn, hw]
    exact hcorr id hid

/-- `stop_only`'s statement before D8's fix, `BindInv` and the table's `Inv` in every reachable state,
holds for `noReady` (the review's `noReady_stop_only`). -/
theorem noReady_keeps_bindInv :
    ∀ l dl s, FreshReached noReady l dl s → BindInv s ∧ Inv s.workflow.table := by
  intro l dl s hr
  induction hr with
  | init ht hd hb _ =>
    exact ⟨bindInv_init _ ht hd hb, by rw [ht]; exact inv_empty⟩
  | step e hfresh _ ih =>
    obtain ⟨hb, ht⟩ := ih
    by_cases h : routedWorkflow e
    · have hreal := workflow_step_keeps l dl _ e hb ht h.1 h.2 hfresh
      refine ⟨noReady_bindInv l dl _ e h hb hreal, ?_⟩
      rw [(noReady_workflow l dl _ e h).1]
      exact route_keeps_tableInv l dl _ e ht
    · rw [noReady_other l dl _ e h]
      refine ⟨?_, route_keeps_tableInv l dl _ e ht⟩
      by_cases h1 : e.part = partWorkflow ∨ e.part = partTable
      · have h2 : e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried" :=
          Classical.byContradiction fun h2 => h ⟨h1, h2⟩
        rw [unrouted_unchanged l dl _ e (Or.inr ⟨h1, h2⟩)]
        exact hb
      · by_cases h3 : e.part = partDelivery
        · exact delivery_preserves l dl _ e h3 hb
        · rw [unrouted_unchanged l dl _ e (Or.inl ⟨h1, h3⟩)]
          exact hb

theorem noReady_required : NoticeCarryRequired noReady := by
  intro l dl s e b hb hgone
  by_cases h : routedWorkflow e
  · exfalso
    rw [(noReady_workflow l dl s e h).1] at hgone
    have := (notice_carry_required l dl s e b hb hgone).1
    rcases h.1 with hp | hp <;> rw [hp] at this <;> exact absurd this (by decide)
  · rw [noReady_other l dl s e h] at hgone ⊢
    exact notice_carry_required l dl s e b hb hgone

theorem noReady_sufficient : NoticeCarrySufficient noReady := by
  intro l dl s e b hn hk hheld hb hp hshow hcarry
  have h : ¬ routedWorkflow e := by
    rintro ⟨h1, -⟩
    rcases h1 with h1 | h1 <;> rw [hp] at h1 <;> exact absurd h1 (by decide)
  rw [noReady_other l dl s e h]
  exact notice_carry_sufficient l dl s e b hn hk hheld hb hp hshow hcarry

def stopEvent : WorkflowDeliveryEvent := workflowDeliveryWorkflowEvent stopped

def stranded : WorkflowDeliveryState := (noReady defaultLimits Delivery.Witness.defaults initial stopEvent).1

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem no_ready_strands_notice :
    stranded.notices = afterStop.notices ∧ afterStop.notices = [binding] ∧
    held stranded = true ∧
    stranded.delivery.notices = [] ∧ afterStop.delivery.notices ≠ [] ∧
    ((noReady defaultLimits Delivery.Witness.defaults initial stopEvent).2.any
      fun f => f.part == partDelivery) = false ∧
    (stoppedResult.2.any fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectPublish) = true ∧
    held (noReady defaultLimits Delivery.Witness.defaults stranded (shown binding.notice 1)).1 = true := by
  decide +kernel

theorem stop_fresh : StopsFresh defaultLimits initial stopEvent := by
  unfold StopsFresh; decide +kernel

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem initial_reached (route : DeliveryRoute) :
    FreshReached route defaultLimits Delivery.Witness.defaults initial :=
  .init rfl rfl rfl (by decide +kernel)

/-- The stranded state is one `FreshReached` admits for `noReady`. -/
theorem stranded_reached : FreshReached noReady defaultLimits Delivery.Witness.defaults stranded :=
  .step stopEvent stop_fresh (initial_reached noReady)

/-- `noReady` fails `StopOnly`: the stranded state it reaches holds the stop's binding and no
delivery notice for it. -/
theorem noReady_rejected : ¬ StopOnly noReady := by
  intro h
  obtain ⟨-, -, hheld, -⟩ := h _ _ _ stranded_reached
  obtain ⟨hs, hb, -, hd, -⟩ := no_ready_strands_notice
  obtain ⟨n, hn, -⟩ := hheld binding (by rw [hs, hb]; exact List.mem_singleton_self _)
  rw [hd] at hn
  simp at hn

/-- The step that binds the stop fails `StepReadies`: it readies no notice for the new binding. -/
theorem noReady_step_rejected : ¬ StepReadies defaultLimits initial stopEvent stranded := by
  rintro ⟨hnew, -, -⟩
  obtain ⟨hs, hb, -, hd, -⟩ := no_ready_strands_notice
  obtain ⟨-, -, -, -, -, n, hn, -⟩ :=
    hnew binding (by rw [hs, hb]; exact List.mem_singleton_self _) (by simp [initial])
  rw [hd] at hn
  simp at hn

/-- The control: on the same step from the same state, the copy binds the stop and readies its
notice, and holds it. -/
theorem copy_readies_stop :
    BindingsHeld afterStop ∧ StepReadies defaultLimits initial stopEvent afterStop ∧
    afterStop.notices = stranded.notices ∧ afterStop.delivery.notices ≠ stranded.delivery.notices := by
  obtain ⟨-, -, -, hstep⟩ :=
    stop_only defaultLimits Delivery.Witness.defaults initial (initial_reached stepWorkflowDelivery)
  obtain ⟨-, -, hheld, -⟩ :=
    stop_only defaultLimits Delivery.Witness.defaults afterStop
      (.step stopEvent stop_fresh (initial_reached stepWorkflowDelivery))
  obtain ⟨hs, -, -, hd, hne, -⟩ := no_ready_strands_notice
  exact ⟨hheld, hstep stopEvent stop_fresh, hs.symm, by rw [hd]; exact hne⟩

/--
info: 'AcceptDaemon.NoReady.noReady_keeps_bindInv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms noReady_keeps_bindInv
/--
info: 'AcceptDaemon.NoReady.noReady_required' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms noReady_required
/--
info: 'AcceptDaemon.NoReady.noReady_sufficient' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms noReady_sufficient
/--
info: 'AcceptDaemon.NoReady.no_ready_strands_notice' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_ready_strands_notice
/--
info: 'AcceptDaemon.NoReady.stranded_reached' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stranded_reached
/--
info: 'AcceptDaemon.NoReady.noReady_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms noReady_rejected
/--
info: 'AcceptDaemon.NoReady.noReady_step_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms noReady_step_rejected
/--
info: 'AcceptDaemon.NoReady.copy_readies_stop' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_readies_stop

end AcceptDaemon.NoReady
