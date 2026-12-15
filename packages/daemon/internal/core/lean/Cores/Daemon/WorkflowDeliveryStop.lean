import Cores.Daemon.WorkflowDeliveryStopRoute

/-!
# The stop-only invariant in every reachable state

`workflow_step_keeps` proves the workflow-event case of `stop_only_fresh`: across the route's fold
over a workflow step's effects, every notice obligation the step opens is bound by the step's own
stop before the step ends, and the delivery notice it readies is bound by that binding.
`workflow_step_readies` proves, across the same fold, that each stop the step binds has its notice
readied in delivery, under the stop's id, to its recipient, and that every other notice stays.
`stop_only` is `StopOnly` for the copy: `BindInv`, the table's `Inv` and `BindingsHeld` in every
state the route reaches from the empty state with fresh stops (`StopsFresh`, the input hypothesis
the README states), and `StepReadies` for every step from it.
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
  · have hstep := (mem_answer hf).2
    have : f.moot.kind = id.kind := by rw [← hmid]; rfl
    exact absurd (this.trans hid) ((Workflow.step_good _ _).2.2 f hstep hk).not_notice

theorem ready_apply (st : Delivery.St) (e : Delivery.Event) (hk : e.kind = Delivery.EventNoticeReady) :
    st.apply e = st.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue
      e.noticeReady.cause e.noticeReady.telling := by
  unfold Delivery.St.apply
  simp +decide [hk, Delivery.EventNoticeReady]

theorem addNotice_telling (st : Delivery.St) (id to issue cause : String) :
    st.addNotice id to issue cause true = st ∨
      ((st.addNotice id to issue cause true).s.notices.map noticeKey =
          st.s.notices.map noticeKey ++ [(id, issue, true, to)] ∧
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

/-- A telling notice whose id delivery does not hold is added, with its id, issue and recipient. -/
theorem addNotice_new (st : Delivery.St) (id to issue cause : String)
    (hnew : id ∉ st.s.notices.map (·.id)) :
    (st.addNotice id to issue cause true).s.notices.map noticeKey =
      st.s.notices.map noticeKey ++ [(id, issue, true, to)] := by
  unfold Delivery.St.addNotice
  split
  · rename_i hs
    exfalso
    apply hnew
    unfold Delivery.St.noticeOf at hs
    obtain ⟨y, hy, hyid⟩ := List.find?_isSome.1 hs
    exact List.mem_map.2 ⟨y, hy, by simpa using hyid⟩
  · simp [Delivery.St.setState, noticeKey]

section
attribute [local irreducible] Delivery.St.expire Delivery.St.apply Delivery.St.dispatch
  Delivery.St.tellWork Delivery.St.updateAlarm Delivery.St.addNotice

/-- A telling `notice_ready` step adds at most its own notice, new by id, and carries nothing. -/
theorem ready_step (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventNoticeReady) (ht : e.noticeReady.telling = true) :
    ((Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey ∨
      ((Delivery.step dl s e).1.notices.map noticeKey =
          s.notices.map noticeKey ++ [(e.noticeReady.notice, e.noticeReady.issue, true, e.noticeReady.to)] ∧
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
          initial.s.notices.map noticeKey ++
            [(e.noticeReady.notice, e.noticeReady.issue, true, e.noticeReady.to)] ∧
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

/-- A telling `notice_ready` of an id delivery does not hold adds that notice, with the event's id,
issue and recipient. -/
theorem ready_new (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventNoticeReady) (ht : e.noticeReady.telling = true)
    (hnew : e.noticeReady.notice ∉ s.notices.map (·.id)) :
    (Delivery.step dl s e).1.notices.map noticeKey =
      s.notices.map noticeKey ++ [(e.noticeReady.notice, e.noticeReady.issue, true, e.noticeReady.to)] := by
  let initial : Delivery.St := ⟨dl, { s with now := max s.now e.«at» }, []⟩
  let x := initial.expire
  have hx : NoticeFrame initial x := NoticeFrame.expire initial
  have happ : x.apply e = x.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue
      e.noticeReady.cause true := by
    rw [ready_apply x e hk, ht]
  change (x.apply e).dispatch.tellWork.updateAlarm.s.notices.map noticeKey =
    initial.s.notices.map noticeKey ++ [(e.noticeReady.notice, e.noticeReady.issue, true, e.noticeReady.to)]
  rw [happ]
  let y := x.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue e.noticeReady.cause true
  have hyz : NoticeFrame y ((y.dispatch.tellWork).updateAlarm) :=
    (NoticeFrame.dispatch _).trans ((NoticeFrame.tellWork _).trans (NoticeFrame.updateAlarm _))
  rw [hyz]
  change y.s.notices.map noticeKey = _
  rw [addNotice_new x _ _ _ _ (by rw [← ids_of_keys, hx, ids_of_keys]; exact hnew), hx]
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
        ev.noticeReady.to = g.workflow.notice.to ∧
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
        exact Or.inr ⟨hs, hheld, ev, rfl, rfl, rfl, rfl, rfl, (deliver_quiet_fields l dl r1 ev hq1).2,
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
  obtain ⟨h1, h2, h3, -⟩ := noticeKey_eq h
  exact ⟨h1, h2, h3⟩

theorem stop_fold_step (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) (T : List Entry)
    (g : WorkflowEffect) (rest : List WorkflowEffect) (r : WorkflowDeliveryRouting)
    (h : StopFold T (g :: rest) r.s) : StopFold T rest (workflowDeliveryStop l dl at_ r g).s := by
  obtain ⟨hp1, hg1⟩ := nodup_filter_tail stopId g rest h.pids
  obtain ⟨hp2, hg2⟩ := nodup_filter_tail stopRef g rest h.prefs
  rcases stop_cases l dl at_ r g with ⟨heq, hun⟩ | ⟨hs, hheld, ev, hk, ht, hid, hiss, hto, hns, hws, hds⟩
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
    rw [hid, hiss, hto] at hstep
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
          noticeKey n = (stopId g, g.issue, true, g.workflow.notice.to) := by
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
      · have hn3 : n.id = stopId g ∧ n.issue = g.issue ∧ n.telling = true ∧ n.to = g.workflow.notice.to := by
          simpa [noticeKey] using hnew
        refine ⟨⟨stopId g, stopRef g⟩, List.mem_append_right _ (List.mem_singleton_self _), ?_⟩
        refine ⟨hn3.1.symm, hn3.2.2.1, g.workflow.notice.task, g.workflow.id, ?_, ?_⟩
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

/-- The route's fold over the workflow step's effects `E` from `s0`, `pending` still to come: every
binding's notice is held; a binding `s0` did not have is a stop of `E` whose notice, new to delivery,
the fold readied; every notice `s0`'s delivery held is held still, by key. -/
structure ReadyFold (s0 : WorkflowDeliveryState) (E pending : List WorkflowEffect)
    (s : WorkflowDeliveryState) : Prop where
  held : BindingsHeld s
  readied : ∀ b ∈ s.notices, b ∉ s0.notices → ∃ g ∈ E, isStop g = true ∧ b = ⟨stopId g, stopRef g⟩ ∧
    stopId g ∉ s0.delivery.notices.map (·.id) ∧ ∃ n ∈ s.delivery.notices, ReadiedFor g n
  kept : ∀ n ∈ s0.delivery.notices, noticeKey n ∈ s.delivery.notices.map noticeKey
  pending : ∀ g ∈ pending, g ∈ E

/-- One routed effect keeps `ReadyFold`: a stop it binds has a fresh id (`StopFold`), so its
`notice_ready` adds the notice with the stop's id, issue and recipient (`ready_new`). -/
theorem ready_fold_step (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) (T : List Entry)
    (s0 : WorkflowDeliveryState) (E : List WorkflowEffect)
    (hs0 : ∀ g ∈ E, isStop g = true → stopId g ∉ s0.delivery.notices.map (·.id))
    (g : WorkflowEffect) (rest : List WorkflowEffect) (r : WorkflowDeliveryRouting)
    (hf : StopFold T (g :: rest) r.s) (h : ReadyFold s0 E (g :: rest) r.s) :
    ReadyFold s0 E rest (workflowDeliveryStop l dl at_ r g).s := by
  have hpend : ∀ g' ∈ rest, g' ∈ E := fun g' hg' => h.pending g' (List.mem_cons_of_mem _ hg')
  rcases stop_cases l dl at_ r g with ⟨heq, -⟩ | ⟨hs, -, ev, hk, ht, hid, hiss, hto, hns, -, hds⟩
  · rw [heq]
    exact ⟨h.held, h.readied, h.kept, hpend⟩
  · have hnew : stopId g ∉ r.s.delivery.notices.map (·.id) := by
      intro hm
      obtain ⟨n, hn, hnid⟩ := List.mem_map.1 hm
      obtain ⟨b, hb, hbind⟩ := hf.bound n hn
      exact (hf.fresh g (List.mem_cons_self ..) hs b hb).1 (hbind.1.trans hnid)
    have hkeys : (Delivery.step dl r.s.delivery ev).1.notices.map noticeKey =
        r.s.delivery.notices.map noticeKey ++ [(stopId g, g.issue, true, g.workflow.notice.to)] := by
      have h' := ready_new dl r.s.delivery ev hk ht (by rw [hid]; exact hnew)
      rw [hid, hiss, hto] at h'
      exact h'
    have hold : ∀ n ∈ r.s.delivery.notices, ∃ n' ∈ (Delivery.step dl r.s.delivery ev).1.notices,
        noticeKey n' = noticeKey n := by
      intro n hn
      apply List.mem_map.1
      rw [hkeys]
      exact List.mem_append_left _ (List.mem_map_of_mem hn)
    obtain ⟨ng, hng, hngk⟩ : ∃ n ∈ (Delivery.step dl r.s.delivery ev).1.notices,
        noticeKey n = (stopId g, g.issue, true, g.workflow.notice.to) := by
      apply List.mem_map.1
      rw [hkeys]
      simp
    have hngf : ReadiedFor g ng := by
      have h4 : ng.id = stopId g ∧ ng.issue = g.issue ∧ ng.telling = true ∧ ng.to = g.workflow.notice.to := by
        simpa [noticeKey] using hngk
      exact ⟨h4.1, h4.2.2.2, h4.2.1, h4.2.2.1⟩
    have hgE : g ∈ E := h.pending g (List.mem_cons_self ..)
    refine ⟨?_, ?_, ?_, hpend⟩
    · intro b hb
      rw [hns] at hb
      rw [hds]
      rcases List.mem_append.1 hb with hb | hb
      · obtain ⟨n, hn, hbn⟩ := h.held b hb
        obtain ⟨n', hn', hk'⟩ := hold n hn
        exact ⟨n', hn', stopBinding_of_key hk'.symm hbn⟩
      · simp only [List.mem_singleton] at hb
        subst hb
        refine ⟨ng, hng, hngf.1.symm, hngf.2.2.2, g.workflow.notice.task, g.workflow.id, ?_, ?_⟩
        · rw [hngf.2.2.1]; rfl
        · rw [hngf.1, hngf.2.2.1]; rfl
    · intro b hb hb0
      rw [hns] at hb
      rw [hds]
      rcases List.mem_append.1 hb with hb | hb
      · obtain ⟨g', hg', hs', hbeq, hnot, n, hn, hrf⟩ := h.readied b hb hb0
        obtain ⟨n', hn', hk'⟩ := hold n hn
        exact ⟨g', hg', hs', hbeq, hnot, n', hn', readiedFor_of_key hk'.symm hrf⟩
      · simp only [List.mem_singleton] at hb
        exact ⟨g, hgE, hs, hb, hs0 g hgE hs, ng, hng, hngf⟩
    · intro n hn
      rw [hds, hkeys]
      exact List.mem_append_left _ (h.kept n hn)

theorem ready_fold (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) (T : List Entry)
    (s0 : WorkflowDeliveryState) (E : List WorkflowEffect)
    (hs0 : ∀ g ∈ E, isStop g = true → stopId g ∉ s0.delivery.notices.map (·.id)) :
    ∀ (pending : List WorkflowEffect) (r : WorkflowDeliveryRouting), StopFold T pending r.s →
      ReadyFold s0 E pending r.s → ReadyFold s0 E [] (pending.foldl (workflowDeliveryStop l dl at_) r).s
  | [], _, _, h => h
  | g :: rest, r, hf, h => by
    rw [List.foldl_cons]
    exact ready_fold l dl at_ T s0 E hs0 rest _ (stop_fold_step l dl at_ T g rest r hf)
      (ready_fold_step l dl at_ T s0 E hs0 g rest r hf h)

section
attribute [local irreducible] stepWorkflow workflowDeliveryStop

/-- The workflow-event case of `StopOnly`'s step clause: a routed workflow or table event whose
stops are fresh is the workflow core's step, binds each stop whose obligation that step opens with
its notice readied, binds nothing else, and keeps every other notice. -/
theorem workflow_step_readies (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (hb : BindInv s) (ht : Inv s.workflow.table) (hh : BindingsHeld s)
    (h1 : e.part = partWorkflow ∨ e.part = partTable)
    (h2 : ¬ (e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried"))
    (hfresh : StopsFresh l s e) :
    BindingsHeld (stepWorkflowDelivery l dl s e).1 ∧ StepReadies l s e (stepWorkflowDelivery l dl s e).1 := by
  have hinit := stopFold_init l s e hb ht h2 hfresh
  have hs0 : ∀ g ∈ (stepWorkflow l s.workflow e.workflow).2, isStop g = true →
      stopId g ∉ s.delivery.notices.map (·.id) := by
    intro g hg hgs hm
    obtain ⟨n, hn, hnid⟩ := List.mem_map.1 hm
    obtain ⟨b, hbm, hbind⟩ := hb.2.2.1 n hn
    exact (hfresh.2.2 g hg hgs).2 b hbm (hbind.1.trans hnid)
  obtain ⟨-, hpref, hnew⟩ := hfresh
  unfold StepReadies
  simp only [stepWorkflowDelivery, h1, h2, ↓reduceIte]
  generalize hp : stepWorkflow l s.workflow e.workflow = p at hinit hs0 hpref hnew ⊢
  rcases p with ⟨w, wfx⟩
  have hfin : ∀ at_, ReadyFold s wfx []
      (wfx.foldl (workflowDeliveryStop l dl at_) ⟨{ s with workflow := w }, []⟩).s := fun at_ =>
    ready_fold l dl at_ _ s wfx hs0 wfx _ hinit
      ⟨hh, fun b hb hb0 => absurd hb hb0, fun n hn => List.mem_map_of_mem hn, fun g hg => hg⟩
  have hst : ∀ at_, StopFold w.table.entries []
      (wfx.foldl (workflowDeliveryStop l dl at_) ⟨{ s with workflow := w }, []⟩).s := fun at_ =>
    stop_fold l dl at_ _ wfx _ hinit
  refine ⟨(hfin _).held, (hfin _).readied, fun b _ _ n hn _ => ?_,
    fun _ => ⟨stops_workflow l dl _ wfx _, fun g hg hgs hT => ?_⟩⟩
  · obtain ⟨n', hn', hk⟩ := List.mem_map.1 ((hfin _).kept n hn)
    obtain ⟨e1, e2, e3, e4⟩ := noticeKey_eq hk
    exact ⟨n', hn', e1, e4, e2, e3⟩
  · rcases (hst _).opened (stopRef g) rfl hT with ⟨b, hbm, hbr⟩ | ⟨g', hg', -⟩
    · have hbs : b ∉ s.notices := by
        intro hbs
        obtain ⟨issue, task, ep, href, -⟩ := hb.2.2.2.1 b hbs
        have hkind : b.ref.kind = Workflow.ObligationNotice := by rw [href]
        have hsome := (hb.2.2.2.2.1 b.ref hkind).1 ⟨b, hbs, rfl⟩
        rw [hbr, (hnew g hg hgs).1] at hsome
        exact absurd hsome (by decide)
      obtain ⟨g', hg', hgs', hbeq, -, n, hn, hrf⟩ := (hfin _).readied b hbm hbs
      have hgg : g' = g :=
        eq_of_nodup_map stopRef hpref g' (List.mem_filter.2 ⟨hg', hgs'⟩) g (List.mem_filter.2 ⟨hg, hgs⟩)
          ((congrArg WorkflowDeliveryNotice.ref hbeq).symm.trans hbr)
      subst hgg
      refine ⟨?_, n, hn, hrf⟩
      rw [← hbeq]
      exact hbm
    · simp at hg'
end

/-- Every route step from a state with `BindInv`, the table's `Inv` and `BindingsHeld`, on an event
whose stops are fresh, keeps `BindingsHeld` and readies as `StepReadies` asks. -/
theorem route_step_readies (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (hb : BindInv s) (ht : Inv s.workflow.table) (hh : BindingsHeld s)
    (hfresh : StopsFresh l s e) :
    BindingsHeld (stepWorkflowDelivery l dl s e).1 ∧ StepReadies l s e (stepWorkflowDelivery l dl s e).1 := by
  by_cases h1 : e.part = partWorkflow ∨ e.part = partTable
  · by_cases h2 : e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried"
    · rw [unrouted_unchanged l dl s e (Or.inr ⟨h1, h2⟩)]
      exact ⟨hh, stepReadies_of_keeps l e (fun h => h.2 h2) (KeepsHeld.refl s)⟩
    · exact workflow_step_readies l dl s e hb ht hh h1 h2 hfresh
  · by_cases h3 : e.part = partDelivery
    · have hk := delivery_keeps l dl s e h3 hb
      exact ⟨bindingsHeld_of_keeps hh hk, stepReadies_of_keeps l e (fun h => h1 h.1) hk⟩
    · rw [unrouted_unchanged l dl s e (Or.inl ⟨h1, h3⟩)]
      exact ⟨hh, stepReadies_of_keeps l e (fun h => h1 h.1) (KeepsHeld.refl s)⟩

/-- The copy satisfies `StopOnly`: in every state it reaches from the empty state with fresh stops,
`BindInv`, the table's `Inv` and `BindingsHeld` hold, and every step from it with fresh stops binds a
stop only while it readies that stop's notice, keeps every kept binding's notice, and at a routed
event is the workflow core's step and binds and readies every stop whose obligation it opens. -/
theorem stop_only : StopOnly stepWorkflowDelivery := by
  intro l dl s hr
  have hinv : BindInv s ∧ Inv s.workflow.table ∧ BindingsHeld s := by
    induction hr with
    | init ht hd hb _ =>
      refine ⟨bindInv_init _ ht hd hb, by rw [ht]; exact inv_empty, fun b hbm => ?_⟩
      rw [hb] at hbm
      simp at hbm
    | step e hfresh hr' ih =>
      obtain ⟨hb, ht, hh⟩ := ih
      exact ⟨(stop_only_fresh workflow_step_keeps l dl _ (.step e hfresh hr')).1,
        route_keeps_tableInv l dl _ e ht, (route_step_readies l dl _ e hb ht hh hfresh).1⟩
  obtain ⟨hb, ht, hh⟩ := hinv
  exact ⟨hb, ht, hh, fun e hfresh => (route_step_readies l dl s e hb ht hh hfresh).2⟩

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
/--
info: 'Daemon.WorkflowDeliveryWitness.addNotice_new' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms addNotice_new
/--
info: 'Daemon.WorkflowDeliveryWitness.ready_new' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ready_new
/--
info: 'Daemon.WorkflowDeliveryWitness.ready_fold_step' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ready_fold_step
/--
info: 'Daemon.WorkflowDeliveryWitness.ready_fold' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ready_fold
/--
info: 'Daemon.WorkflowDeliveryWitness.workflow_step_readies' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_step_readies
/--
info: 'Daemon.WorkflowDeliveryWitness.route_step_readies' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms route_step_readies
end Daemon.WorkflowDeliveryWitness
