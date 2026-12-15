import Cores.Daemon.WorkflowDeliveryStopRoute

/-!
# The stop-only invariant in every reachable state

`workflow_step_keeps` proves the workflow-event case of `stop_only_fresh`: across the route's fold
over a workflow step's effects, every notice obligation the step opens is bound by the step's own
stop before the step ends, and the delivery notice it readies is bound by that binding.
`stop_only` is then `BindInv` and the table's `Inv` in every state the route reaches from the
empty state with fresh stops (`StopsFresh`, the input hypothesis the README states).
-/
namespace Daemon.WorkflowDeliveryWitness

open Core

/-- A notice obligation outlives every routed workflow or table event but an outside carry. -/
theorem notice_kept (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (hnc : ¬ (e.part = partTable ∧ e.table.kind = "notice_carried"))
    (id : ID) (hid : id.kind = Workflow.ObligationNotice) (x : Entry)
    (hx : find? id s.table.entries = some x) :
    (find? id (stepWorkflow l s e).1.table.entries).isSome = true := by
  rcases workflow_notice_kept l s e id x hinv hid hx with ⟨x', hx', _⟩ | hc | ⟨f, hf, hk, hmid, _⟩
  · simp [hx']
  · exact absurd ⟨hc.1, hc.2.1⟩ hnc
  · have hkind := Workflow.workflow_moot_kind _ _ f (mem_coreAnswer hf).2 hk
    have : f.moot.kind = id.kind := by rw [← hmid]; rfl
    rw [hkind, hid] at this
    exact absurd this (by decide)

theorem ready_apply (st : Delivery.St) (e : Delivery.Event) (hk : e.kind = Delivery.EventNoticeReady) :
    st.apply e = st.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue
      e.noticeReady.cause e.noticeReady.telling := by
  unfold Delivery.St.apply
  simp +decide [hk, Delivery.EventNoticeReady]

theorem addNotice_telling (st : Delivery.St) (id to issue cause : String) :
    st.addNotice id to issue cause true = st ∨
      ((st.addNotice id to issue cause true).s.notices.map noticeKey =
          st.s.notices.map noticeKey ++ [(id, issue, true)] ∧
        id ∉ st.s.notices.map (·.id) ∧ (st.addNotice id to issue cause true).effects = st.effects) := by
  unfold Delivery.St.addNotice
  split
  · exact Or.inl rfl
  · rename_i hn
    right
    refine ⟨by simp [Delivery.St.setState, noticeKey], ?_, by simp [Delivery.St.setState]⟩
    intro hm
    apply hn
    obtain ⟨y, hy, hyid⟩ := List.mem_map.1 hm
    unfold Delivery.St.noticeOf
    exact List.find?_isSome.2 ⟨y, hy, by simpa using hyid⟩

section
attribute [local irreducible] Delivery.St.expire Delivery.St.apply Delivery.St.dispatch
  Delivery.St.tellWork Delivery.St.updateAlarm Delivery.St.addNotice

/-- A telling `notice_ready` step adds at most its own notice, new by id, and carries nothing. -/
theorem ready_step (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventNoticeReady) (ht : e.noticeReady.telling = true) :
    ((Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey ∨
      ((Delivery.step dl s e).1.notices.map noticeKey =
          s.notices.map noticeKey ++ [(e.noticeReady.notice, e.noticeReady.issue, true)] ∧
        e.noticeReady.notice ∉ s.notices.map (·.id))) ∧
    carriedEffects (Delivery.step dl s e).2 = [] := by
  let initial : Delivery.St := ⟨dl, { s with now := max s.now e.«at» }, []⟩
  let x := initial.expire
  have hx : NoticeFrame initial x := NoticeFrame.expire initial
  have hxe : EffectFrame initial x := EffectFrame.expire initial
  have happ : x.apply e = x.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue
      e.noticeReady.cause true := by
    rw [ready_apply x e hk, ht]
  change (((x.apply e).dispatch.tellWork.updateAlarm.s.notices.map noticeKey =
        initial.s.notices.map noticeKey) ∨
      ((x.apply e).dispatch.tellWork.updateAlarm.s.notices.map noticeKey =
          initial.s.notices.map noticeKey ++ [(e.noticeReady.notice, e.noticeReady.issue, true)] ∧
        e.noticeReady.notice ∉ initial.s.notices.map (·.id))) ∧
      EffectFrame initial (x.apply e).dispatch.tellWork.updateAlarm
  rw [happ]
  let y := x.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue e.noticeReady.cause true
  have hyz : NoticeFrame y ((y.dispatch.tellWork).updateAlarm) :=
    (NoticeFrame.dispatch _).trans ((NoticeFrame.tellWork _).trans (NoticeFrame.updateAlarm _))
  have hyze : EffectFrame y ((y.dispatch.tellWork).updateAlarm) :=
    (EffectFrame.dispatch _).trans ((EffectFrame.tellWork _).trans (EffectFrame.updateAlarm _))
  rcases addNotice_telling x e.noticeReady.notice e.noticeReady.to e.noticeReady.issue e.noticeReady.cause
    with h | ⟨hkeys, hnot, heff⟩
  · rw [h]
    exact ⟨Or.inl (hx.trans ((NoticeFrame.dispatch _).trans ((NoticeFrame.tellWork _).trans
        (NoticeFrame.updateAlarm _)))),
      hxe.trans ((EffectFrame.dispatch _).trans ((EffectFrame.tellWork _).trans (EffectFrame.updateAlarm _)))⟩
  · have hxy : EffectFrame x y := by
      change carriedEffects y.effects = carriedEffects x.effects
      rw [heff]
    refine ⟨Or.inr ⟨?_, ?_⟩, hxe.trans (hxy.trans hyze)⟩
    · rw [hyz]
      change y.s.notices.map noticeKey = _
      rw [hkeys, hx]
    · rw [← ids_of_keys, ← hx, ids_of_keys]
      exact hnot
end

theorem any_id_iff (es : List Entry) (ref : ID) :
    (es.any fun entry => entry.id == ref) = true ↔ (find? ref es).isSome = true := by
  constructor
  · intro h
    obtain ⟨x, hx, hxe⟩ := List.any_eq_true.1 h
    cases hf : find? ref es with
    | none =>
      exact absurd (List.mem_map.2 ⟨x, hx, by simpa using hxe⟩) (find?_none_iff.1 hf)
    | some _ => rfl
  · intro h
    obtain ⟨x, hx⟩ := Option.isSome_iff_exists.1 h
    exact List.any_eq_true.2 ⟨x, find?_mem hx, by simp [find?_id hx]⟩

section
attribute [local irreducible] workflowDeliveryDeliver Delivery.step

/-- A routed effect leaves the state as it was, unless it is a stop whose notice obligation the table
holds and whose binding id is unused: then the route binds it and readies its notice. -/
theorem stop_cases (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (g : WorkflowEffect) :
    ((workflowDeliveryStop l dl at_ r g).s = r.s ∧
      (isStop g = true → (find? (stopRef g) r.s.workflow.table.entries).isSome = true →
        ∃ b ∈ r.s.notices, b.notice = stopId g)) ∨
    (isStop g = true ∧ (find? (stopRef g) r.s.workflow.table.entries).isSome = true ∧
      ∃ ev : Delivery.Event, ev.kind = Delivery.EventNoticeReady ∧ ev.noticeReady.telling = true ∧
        ev.noticeReady.notice = stopId g ∧ ev.noticeReady.issue = g.issue ∧
        (workflowDeliveryStop l dl at_ r g).s.notices = r.s.notices ++ [⟨stopId g, stopRef g⟩] ∧
        (workflowDeliveryStop l dl at_ r g).s.workflow = r.s.workflow ∧
        (workflowDeliveryStop l dl at_ r g).s.delivery = (Delivery.step dl r.s.delivery ev).1) := by
  unfold workflowDeliveryStop
  dsimp only
  split
  · rename_i hst
    refine Or.inl ⟨rfl, fun hs => ?_⟩
    simp only [isStop, Bool.and_eq_true, beq_iff_eq] at hs
    simp [hs.1, hs.2] at hst
  · rename_i hst
    have hs : isStop g = true := by
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hst
      simp [isStop, hst.1, hst.2]
    split
    · rename_i hany
      refine Or.inl ⟨rfl, fun _ hheld => ?_⟩
      have : (r.s.workflow.table.entries.any fun entry => entry.id == stopRef g) = true :=
        (any_id_iff _ _).2 hheld
      exact absurd (by simpa [stopRef] using this) (by simpa using hany)
    · rename_i hany
      have hheld : (find? (stopRef g) r.s.workflow.table.entries).isSome = true := by
        apply (any_id_iff _ _).1
        simpa [stopRef] using hany
      split
      · rename_i hb
        refine Or.inl ⟨rfl, fun _ _ => ?_⟩
        obtain ⟨b, hbm, hbn⟩ := List.any_eq_true.1 hb
        exact ⟨b, hbm, by simpa [stopId, stopNoticeId] using hbn⟩
      · rename_i hb
        let ready : Delivery.NoticeReady :=
          { notice := stopId g, to := g.workflow.notice.to, issue := g.issue,
            cause := g.workflow.notice.kind, telling := true }
        let ev : Delivery.Event :=
          { (default : Delivery.Event) with kind := Delivery.EventNoticeReady, «at» := at_, noticeReady := ready }
        have hq := (ready_step dl r.s.delivery ev rfl rfl).2
        let r1 : WorkflowDeliveryRouting :=
          { s := { r.s with notices := r.s.notices ++ [⟨stopId g, stopRef g⟩] },
            effects := r.effects ++ [{ part := g.part, workflow := g, delivery := default }] }
        have hq1 : carriedEffects (Delivery.step dl r1.s.delivery ev).2 = [] := hq
        exact Or.inr ⟨hs, hheld, ev, rfl, rfl, rfl, rfl, (deliver_quiet_fields l dl r1 ev hq1).2,
          (deliver_quiet_fields l dl r1 ev hq1).1, deliver_delivery l dl r1 ev⟩
end

/-- The route's fold over a workflow step's effects, `pending` still to come, against the step's
table `T`: the bindings and delivery notices keep `BindInv`'s other parts, every binding's obligation
is open, and every open notice obligation is bound or a pending stop's, which is fresh. -/
structure StopFold (T : List Entry) (pending : List WorkflowEffect) (s : WorkflowDeliveryState) : Prop where
  table : s.workflow.table.entries = T
  dnodup : (s.delivery.notices.map (·.id)).Nodup
  bound : NoticesBound s
  ids : (s.notices.map (·.notice)).Nodup
  shaped : BindingsShaped s
  refs : (s.notices.map (·.ref)).Nodup
  held : ∀ b ∈ s.notices, (find? b.ref T).isSome = true
  opened : ∀ id : ID, id.kind = Workflow.ObligationNotice → (find? id T).isSome = true →
    (∃ b ∈ s.notices, b.ref = id) ∨ ∃ g ∈ pending, isStop g = true ∧ stopRef g = id
  fresh : ∀ g ∈ pending, isStop g = true → ∀ b ∈ s.notices, b.notice ≠ stopId g ∧ b.ref ≠ stopRef g
  pids : ((pending.filter isStop).map stopId).Nodup
  prefs : ((pending.filter isStop).map stopRef).Nodup

theorem nodup_filter_tail {β : Type} (f : WorkflowEffect → β) (g : WorkflowEffect) (rest : List WorkflowEffect)
    (h : (((g :: rest).filter isStop).map f).Nodup) :
    ((rest.filter isStop).map f).Nodup ∧ (isStop g = true → f g ∉ (rest.filter isStop).map f) := by
  rw [List.filter_cons] at h
  by_cases hs : isStop g = true
  · simp only [hs, ↓reduceIte, List.map_cons, List.nodup_cons] at h
    exact ⟨h.2, fun _ => h.1⟩
  · simp only [hs, Bool.false_eq_true, ↓reduceIte] at h
    exact ⟨h, fun h' => absurd h' hs⟩

theorem key_eq {m n : Delivery.Notice} (h : noticeKey m = noticeKey n) :
    m.id = n.id ∧ m.issue = n.issue ∧ m.telling = n.telling := by
  simpa [noticeKey] using h

theorem stop_fold_step (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) (T : List Entry)
    (g : WorkflowEffect) (rest : List WorkflowEffect) (r : WorkflowDeliveryRouting)
    (h : StopFold T (g :: rest) r.s) : StopFold T rest (workflowDeliveryStop l dl at_ r g).s := by
  obtain ⟨hp1, hg1⟩ := nodup_filter_tail stopId g rest h.pids
  obtain ⟨hp2, hg2⟩ := nodup_filter_tail stopRef g rest h.prefs
  rcases stop_cases l dl at_ r g with ⟨heq, hun⟩ | ⟨hs, hheld, ev, hk, ht, hid, hiss, hns, hws, hds⟩
  · rw [heq]
    refine ⟨h.table, h.dnodup, h.bound, h.ids, h.shaped, h.refs, h.held, ?_,
      fun g' hg' => h.fresh g' (List.mem_cons_of_mem _ hg'), hp1, hp2⟩
    intro id hidk hT
    rcases h.opened id hidk hT with hb | ⟨g', hg', hgs, hgr⟩
    · exact Or.inl hb
    · rcases List.mem_cons.1 hg' with rfl | hg''
      · exfalso
        have hT' : (find? (stopRef g') r.s.workflow.table.entries).isSome = true := by
          rw [h.table, hgr]; exact hT
        obtain ⟨b, hbm, hbn⟩ := hun hgs hT'
        exact (h.fresh g' (List.mem_cons_self ..) hgs b hbm).1 hbn
      · exact Or.inr ⟨g', hg'', hgs, hgr⟩
  · have hfr := h.fresh g (List.mem_cons_self ..) hs
    have hheldT : (find? (stopRef g) T).isSome = true := by rw [← h.table]; exact hheld
    have hrest : ∀ g' ∈ rest, isStop g' = true → stopId g' ≠ stopId g ∧ stopRef g' ≠ stopRef g := by
      intro g' hg' hgs
      have hm : g' ∈ rest.filter isStop := List.mem_filter.2 ⟨hg', hgs⟩
      exact ⟨fun he => hg1 hs (he ▸ List.mem_map_of_mem hm), fun he => hg2 hs (he ▸ List.mem_map_of_mem hm)⟩
    have hstep := ready_step dl r.s.delivery ev hk ht
    rw [hid, hiss] at hstep
    refine ⟨by rw [hws]; exact h.table, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, hp1, hp2⟩
    · rw [hds]
      rcases hstep.1 with hkeys | ⟨hkeys, hnotin⟩
      · rw [← ids_of_keys, hkeys, ids_of_keys]; exact h.dnodup
      · rw [← ids_of_keys, hkeys, List.map_append, ids_of_keys]
        exact List.nodup_append.2 ⟨h.dnodup, by simp, by simpa using hnotin⟩
    · intro n hn
      rw [hds] at hn
      rw [hns]
      have hkey : noticeKey n ∈ (Delivery.step dl r.s.delivery ev).1.notices.map noticeKey :=
        List.mem_map_of_mem hn
      have hold : noticeKey n ∈ r.s.delivery.notices.map noticeKey ∨
          noticeKey n = (stopId g, g.issue, true) := by
        rcases hstep.1 with hkeys | ⟨hkeys, -⟩
        · rw [hkeys] at hkey; exact Or.inl hkey
        · rw [hkeys] at hkey
          rcases List.mem_append.1 hkey with h1 | h1
          · exact Or.inl h1
          · exact Or.inr (by simpa using h1)
      rcases hold with hold | hnew
      · obtain ⟨m, hm, hmk⟩ := List.mem_map.1 hold
        obtain ⟨b, hbm, hbind⟩ := h.bound m hm
        obtain ⟨h1, h2, h3⟩ := key_eq hmk
        refine ⟨b, List.mem_append_left _ hbm, ?_⟩
        simpa [StopBinding, ← h1, ← h2, ← h3] using hbind
      · have hn3 : n.id = stopId g ∧ n.issue = g.issue ∧ n.telling = true := by
          simpa [noticeKey] using hnew
        refine ⟨⟨stopId g, stopRef g⟩, List.mem_append_right _ (List.mem_singleton_self _), ?_⟩
        refine ⟨hn3.1.symm, hn3.2.2, g.workflow.notice.task, g.workflow.id, ?_, ?_⟩
        · rw [hn3.2.1]; rfl
        · rw [hn3.1, hn3.2.1]; rfl
    · rw [hns, List.map_append]
      exact List.nodup_append.2 ⟨h.ids, by simp,
        by simpa using fun b hb => (hfr b hb).1⟩
    · intro b hb
      rw [hns] at hb
      rcases List.mem_append.1 hb with hb | hb
      · exact h.shaped b hb
      · simp only [List.mem_singleton] at hb
        subst hb
        exact ⟨g.issue, g.workflow.notice.task, g.workflow.id, rfl, rfl⟩
    · rw [hns, List.map_append]
      exact List.nodup_append.2 ⟨h.refs, by simp,
        by simpa using fun b hb => (hfr b hb).2⟩
    · intro b hb
      rw [hns] at hb
      rcases List.mem_append.1 hb with hb | hb
      · exact h.held b hb
      · simp only [List.mem_singleton] at hb
        subst hb
        exact hheldT
    · intro id hidk hT
      rw [hns]
      rcases h.opened id hidk hT with ⟨b, hb, hbr⟩ | ⟨g', hg', hgs, hgr⟩
      · exact Or.inl ⟨b, List.mem_append_left _ hb, hbr⟩
      · rcases List.mem_cons.1 hg' with rfl | hg''
        · exact Or.inl ⟨⟨stopId g', stopRef g'⟩, List.mem_append_right _ (List.mem_singleton_self _), hgr⟩
        · exact Or.inr ⟨g', hg'', hgs, hgr⟩
    · intro g' hg' hgs b hb
      rw [hns] at hb
      rcases List.mem_append.1 hb with hb | hb
      · exact h.fresh g' (List.mem_cons_of_mem _ hg') hgs b hb
      · simp only [List.mem_singleton] at hb
        subst hb
        obtain ⟨h1, h2⟩ := hrest g' hg' hgs
        exact ⟨fun he => h1 he.symm, fun he => h2 he.symm⟩

theorem stop_fold (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) (T : List Entry) :
    ∀ (pending : List WorkflowEffect) (r : WorkflowDeliveryRouting), StopFold T pending r.s →
      StopFold T [] (pending.foldl (workflowDeliveryStop l dl at_) r).s
  | [], _, h => h
  | g :: rest, r, h => by
    rw [List.foldl_cons]
    exact stop_fold l dl at_ T rest _ (stop_fold_step l dl at_ T g rest r h)

theorem bindInv_of_stopFold {T : List Entry} {s : WorkflowDeliveryState} (h : StopFold T [] s) :
    BindInv s := by
  refine ⟨h.dnodup, h.ids, h.bound, h.shaped, ?_, h.refs⟩
  intro id hid
  rw [h.table]
  constructor
  · rintro ⟨b, hb, rfl⟩
    exact h.held b hb
  · intro hT
    rcases h.opened id hid hT with hb | ⟨g, hg, -⟩
    · exact hb
    · simp at hg

theorem stopFold_init (l : Limits) (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent)
    (hb : BindInv s) (ht : Inv s.workflow.table)
    (hnc : ¬ (e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried"))
    (hfresh : StopsFresh l s e) :
    StopFold (stepWorkflow l s.workflow e.workflow).1.table.entries (stepWorkflow l s.workflow e.workflow).2
      { s with workflow := (stepWorkflow l s.workflow e.workflow).1 } := by
  obtain ⟨hpids, hprefs, hf⟩ := hfresh
  have hcorr := hb.2.2.2.2.1
  refine ⟨rfl, hb.1, hb.2.2.1, hb.2.1, hb.2.2.2.1, hb.2.2.2.2.2, ?_, ?_, ?_, hpids, hprefs⟩
  · intro b hbm
    obtain ⟨issue, task, ep, href, _⟩ := hb.2.2.2.1 b hbm
    have hkind : b.ref.kind = Workflow.ObligationNotice := by rw [href]
    obtain ⟨x, hx⟩ := Option.isSome_iff_exists.1 ((hcorr b.ref hkind).1 ⟨b, hbm, rfl⟩)
    exact notice_kept l s.workflow e.workflow ht hnc b.ref hkind x hx
  · intro id hid hT
    cases hpre : find? id s.workflow.table.entries with
    | some x =>
      exact Or.inl ((hcorr id hid).2 (by rw [hpre]; rfl))
    | none =>
      obtain ⟨x, hx⟩ := Option.isSome_iff_exists.1 hT
      exact Or.inr (new_notice_stop l s.workflow e.workflow ht id hid x hx hpre)
  · intro g hg hgs b hbm
    obtain ⟨hnone, hnot⟩ := hf g hg hgs
    refine ⟨hnot b hbm, fun he => ?_⟩
    obtain ⟨issue, task, ep, href, _⟩ := hb.2.2.2.1 b hbm
    have hkind : b.ref.kind = Workflow.ObligationNotice := by rw [href]
    have hsome := (hcorr b.ref hkind).1 ⟨b, hbm, rfl⟩
    rw [he, hnone] at hsome
    exact absurd hsome (by decide)

section
attribute [local irreducible] stepWorkflow workflowDeliveryStop

/-- The workflow-event case: a routed workflow or table event whose stops are fresh keeps
`BindInv`. -/
theorem workflow_step_keeps : WorkflowStepKeeps := by
  intro l dl s e hb ht h1 h2 hfresh
  have hinit := stopFold_init l s e hb ht h2 hfresh
  simp only [stepWorkflowDelivery, h1, h2, ↓reduceIte]
  generalize hp : stepWorkflow l s.workflow e.workflow = p at hinit
  rcases p with ⟨w, wfx⟩
  exact bindInv_of_stopFold (stop_fold l dl _ _ wfx _ hinit)
end

/-- The stop-only invariant and the table's `Inv` hold in every state the route reaches from the
empty state with fresh stops. -/
theorem stop_only :
    ∀ l dl s, FreshReached stepWorkflowDelivery l dl s → BindInv s ∧ Inv s.workflow.table :=
  stop_only_fresh workflow_step_keeps

/--
info: 'Daemon.WorkflowDeliveryWitness.notice_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms notice_kept
/--
info: 'Daemon.WorkflowDeliveryWitness.ready_step' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ready_step
/--
info: 'Daemon.WorkflowDeliveryWitness.stop_cases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stop_cases
/--
info: 'Daemon.WorkflowDeliveryWitness.stop_fold_step' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stop_fold_step
/--
info: 'Daemon.WorkflowDeliveryWitness.stopFold_init' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stopFold_init
/--
info: 'Daemon.WorkflowDeliveryWitness.workflow_step_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_step_keeps
/--
info: 'Daemon.WorkflowDeliveryWitness.stop_only' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stop_only
end Daemon.WorkflowDeliveryWitness
