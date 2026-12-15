import Cores.Daemon.WorkflowDeliveryProofs

/-!
# The binding invariant across the route's carry

`BindInv` across a `notice_shown`: the delivery copy drops only the shown notice (`shown_step`), and
the route ends that notice's obligation and its binding together, in the same step. This needs the
table's carry, so it imports the workflow route's proofs and through them workflow C5.
-/

namespace Daemon.WorkflowDeliveryWitness

open Core

/-- The part of `BindInv` that names the bindings and the table alone. -/
def RouteInvOf (ns : List WorkflowDeliveryNotice) (es : List Entry) : Prop :=
  (ns.map (·.notice)).Nodup ∧ (ns.map (·.ref)).Nodup ∧
  (∀ b ∈ ns, ∃ issue task ep,
    b.ref = ⟨Workflow.ObligationNotice, Core.workflowNoticeSubject issue task, ep⟩ ∧
    b.notice = stopNoticeId issue ep) ∧
  (∀ id : ID, id.kind = Workflow.ObligationNotice →
    ((∃ b ∈ ns, b.ref = id) ↔ (find? id es).isSome = true))

theorem routeInv_of (s : WorkflowDeliveryState) (hi : BindInv s) :
    RouteInvOf s.notices s.workflow.table.entries :=
  ⟨hi.2.1, hi.2.2.2.2.2, hi.2.2.2.1, hi.2.2.2.2.1⟩

/-- The table's carry of `ref` leaves every other entry as it was. -/
theorem carried_event_other (l : Limits) (w : WorkflowState) (at_ : Core.Time)
    (ref id : ID) (h : id ≠ ref) :
    find? id (stepWorkflow l w (workflowTableEvent (noticeCarriedEvent at_ ref))).1.table.entries =
      find? id w.table.entries := by
  rw [route_table l w _ rfl]
  change find? id (table l ⟨w, []⟩ (noticeCarriedEvent at_ ref)).s.table.entries = _
  rcases table_cases l ⟨w, []⟩ (noticeCarriedEvent at_ ref) with
    ⟨hnot, _⟩ | ⟨_, _, hroute⟩ | ⟨_, hk, _⟩
  · exact False.elim (hnot (Or.inr (Or.inl rfl)))
  · rw [hroute]
    change find? id (stepCarried w.table ref).1.entries = _
    unfold stepCarried
    split
    · split
      · rw [prune_entries]
        exact find?_removeAll_other (Ne.symm h) _
      · rfl
    · rfl
  · simp [noticeCarriedEvent] at hk

/-- The carry of a bound notice whose obligation the table holds: the table takes the carry, the
obligation leaves, and so does the binding. -/
theorem carried_bound_result (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (f : Delivery.Effect) (b : WorkflowDeliveryNotice)
    (hn : (r.s.notices.map (·.notice)).Nodup) (hb : b ∈ r.s.notices)
    (hk : f.kind = Delivery.EffectNoticeCarried) (hid : f.noticeCarried.notice = b.notice)
    (hkind : b.ref.kind = Workflow.ObligationNotice)
    (x : Entry) (hx : find? b.ref r.s.workflow.table.entries = some x) :
    (workflowDeliveryCarried l at_ r f).s.workflow =
        (stepWorkflow l r.s.workflow (workflowTableEvent (noticeCarriedEvent at_ b.ref))).1 ∧
      (workflowDeliveryCarried l at_ r f).s.notices =
        Delivery.removeFirst (fun m => m.notice == f.noticeCarried.notice) r.s.notices := by
  have hfind : (appended r f).s.notices.find? (fun n => n.notice == f.noticeCarried.notice) = some b := by
    rw [hid, (appended_fields r f).2.1]
    exact find_binding hn hb
  have hx' : find? b.ref (appended r f).s.workflow.table.entries = some x := by
    rw [(appended_fields r f).1]
    exact hx
  have htable : ((appended r f).s.workflow.table.entries.any (fun entry => entry.id == b.ref)) = true :=
    List.any_eq_true.2 ⟨x, find?_mem hx', by simp [find?_id hx']⟩
  have hended := workflow_notice_carried l (appended r f).s.workflow at_ b.ref x hkind hx'
  have hgone : ((workflowDeliveryTable l at_ b.ref (appended r f)).s.workflow.table.entries.any
      (fun entry => entry.id == b.ref)) = false := by
    rw [(table_fields l at_ b.ref (appended r f)).1]
    have hnm := find?_none_iff.1 hended
    rw [List.any_eq_false]
    intro y hy hyb
    exact hnm (List.mem_map.2 ⟨y, hy, by simpa using hyb⟩)
  rw [carried_split]
  unfold carriedTail
  simp only [hk, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, hfind, htable, Bool.not_true, hgone]
  constructor
  · change (workflowDeliveryTable l at_ b.ref (appended r f)).s.workflow = _
    rw [(table_fields l at_ b.ref (appended r f)).1, (appended_fields r f).1]
  · change Delivery.removeFirst _ (workflowDeliveryTable l at_ b.ref (appended r f)).s.notices = _
    rw [(table_fields l at_ b.ref (appended r f)).2.1, (appended_fields r f).2.1]

/-- One delivery effect keeps `RouteInvOf`; a binding leaves only at a `notice_carried` of its own
notice. -/
theorem carried_route_inv (l : Limits) (at_ : Core.Time) (N : String) (r : WorkflowDeliveryRouting)
    (f : Delivery.Effect) (hN : f.kind = Delivery.EffectNoticeCarried → f.noticeCarried.notice = N)
    (h : RouteInvOf r.s.notices r.s.workflow.table.entries) :
    RouteInvOf (workflowDeliveryCarried l at_ r f).s.notices
        (workflowDeliveryCarried l at_ r f).s.workflow.table.entries ∧
      (∀ b ∈ (workflowDeliveryCarried l at_ r f).s.notices, b ∈ r.s.notices) ∧
      (∀ b ∈ r.s.notices, b ∉ (workflowDeliveryCarried l at_ r f).s.notices →
        b.notice = N ∧ f.kind = Delivery.EffectNoticeCarried) := by
  obtain ⟨hids, hrefs, hshape, hcorr⟩ := h
  by_cases hb : f.kind = Delivery.EffectNoticeCarried ∧ ∃ b ∈ r.s.notices, b.notice = f.noticeCarried.notice
  · obtain ⟨hk, b, hbm, hbn⟩ := hb
    obtain ⟨issue, task, ep, href, _⟩ := hshape b hbm
    have hkind : b.ref.kind = Workflow.ObligationNotice := by rw [href]
    obtain ⟨x, hx⟩ := Option.isSome_iff_exists.1 ((hcorr b.ref hkind).1 ⟨b, hbm, rfl⟩)
    have hgone := carried_ends_bound l at_ r f b hids hbm hk hbn.symm hkind x hx
    obtain ⟨hw, hns⟩ := carried_bound_result l at_ r f b hids hbm hk hbn.symm hkind x hx
    rw [hns]
    rw [hw] at hgone ⊢
    let p : WorkflowDeliveryNotice → Bool := fun m => m.notice == f.noticeCarried.notice
    have hsub : ∀ c ∈ Delivery.removeFirst p r.s.notices, c ∈ r.s.notices :=
      fun c hc => Delivery.mem_removeFirst_subset p r.s.notices c hc
    have hnotb : ∀ c ∈ Delivery.removeFirst p r.s.notices, c.notice ≠ f.noticeCarried.notice :=
      removeFirst_drops_key (·.notice) f.noticeCarried.notice r.s.notices hids
    refine ⟨⟨?_, ?_, fun c hc => hshape c (hsub c hc), ?_⟩, hsub, ?_⟩
    · exact hids.sublist ((removeFirst_sublist p r.s.notices).map _)
    · exact hrefs.sublist ((removeFirst_sublist p r.s.notices).map _)
    · intro id hid
      by_cases heq : id = b.ref
      · subst heq
        rw [hgone]
        simp only [Option.isSome_none, Bool.false_eq_true, iff_false]
        rintro ⟨c, hc, hcr⟩
        have hcb : c = b := eq_of_nodup_map (·.ref) hrefs c (hsub c hc) b hbm hcr
        exact hnotb c hc (hcb ▸ hbn)
      · rw [carried_event_other l r.s.workflow at_ b.ref id heq, ← hcorr id hid]
        constructor
        · rintro ⟨c, hc, hcr⟩
          exact ⟨c, hsub c hc, hcr⟩
        · rintro ⟨c, hc, hcr⟩
          refine ⟨c, ?_, hcr⟩
          rcases Delivery.mem_removeFirst_or_match p r.s.notices c hc with hc' | hm
          · exact hc'
          · have hcn : c.notice = b.notice := (by simpa [p] using hm : c.notice = _).trans hbn.symm
            have hcb : c = b := eq_of_nodup_map (·.notice) hids c hc b hbm hcn
            exact absurd (hcb ▸ hcr).symm heq
    · intro c hc hnc
      rcases Delivery.mem_removeFirst_or_match p r.s.notices c hc with hc' | hm
      · exact absurd hc' hnc
      · exact ⟨(by simpa [p] using hm : c.notice = _).trans (hN hk), hk⟩
  · have hu : (workflowDeliveryCarried l at_ r f).s.workflow = r.s.workflow ∧
        (workflowDeliveryCarried l at_ r f).s.notices = r.s.notices := by
      rw [carried_split]
      rcases carriedTail_cases l at_ f (appended r f) with ⟨hw, hn⟩ | ⟨n, hn, hnote, hk, _⟩
      · rw [hw, hn]
        exact ⟨(appended_fields r f).1, (appended_fields r f).2.1⟩
      · rw [(appended_fields r f).2.1] at hn
        exact absurd ⟨hk, n, hn, hnote⟩ hb
    rw [hu.1, hu.2]
    exact ⟨⟨hids, hrefs, hshape, hcorr⟩, fun c hc => hc, fun c hc hnc => absurd hc hnc⟩

theorem fold_route_inv (l : Limits) (at_ : Core.Time) (N : String) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting),
      (∀ f ∈ fs, f.kind = Delivery.EffectNoticeCarried → f.noticeCarried.notice = N) →
      RouteInvOf r.s.notices r.s.workflow.table.entries →
      RouteInvOf (fs.foldl (workflowDeliveryCarried l at_) r).s.notices
          (fs.foldl (workflowDeliveryCarried l at_) r).s.workflow.table.entries ∧
        (∀ b ∈ (fs.foldl (workflowDeliveryCarried l at_) r).s.notices, b ∈ r.s.notices) ∧
        (∀ b ∈ r.s.notices, b ∉ (fs.foldl (workflowDeliveryCarried l at_) r).s.notices →
          b.notice = N ∧ ∃ f ∈ fs, f.kind = Delivery.EffectNoticeCarried)
  | [], _, _, h => ⟨h, fun _ hb => hb, fun _ hb hnb => absurd hb hnb⟩
  | f :: fs, r, hN, h => by
    rw [List.foldl_cons]
    obtain ⟨h1, hsub1, hrem1⟩ := carried_route_inv l at_ N r f (hN f (List.mem_cons_self ..)) h
    obtain ⟨h2, hsub2, hrem2⟩ :=
      fold_route_inv l at_ N fs _ (fun g hg => hN g (List.mem_cons_of_mem _ hg)) h1
    refine ⟨h2, fun b hb => hsub1 b (hsub2 b hb), ?_⟩
    intro b hb hnb
    by_cases hb1 : b ∈ (workflowDeliveryCarried l at_ r f).s.notices
    · obtain ⟨hbn, g, hg, hgk⟩ := hrem2 b hb1 hnb
      exact ⟨hbn, g, List.mem_cons_of_mem _ hg, hgk⟩
    · obtain ⟨hbn, hk⟩ := hrem1 b hb hb1
      exact ⟨hbn, f, List.mem_cons_self .., hk⟩

theorem deliver_parts (l : Limits) (dl : Delivery.Limits) (r : WorkflowDeliveryRouting) (e : Delivery.Event) :
    (workflowDeliveryDeliver l dl r e).s.notices =
        ((Delivery.step dl r.s.delivery e).2.foldl (workflowDeliveryCarried l e.«at»)
          { r with s := { r.s with delivery := (Delivery.step dl r.s.delivery e).1 } }).s.notices ∧
      (workflowDeliveryDeliver l dl r e).s.workflow =
        ((Delivery.step dl r.s.delivery e).2.foldl (workflowDeliveryCarried l e.«at»)
          { r with s := { r.s with delivery := (Delivery.step dl r.s.delivery e).1 } }).s.workflow := by
  unfold workflowDeliveryDeliver
  generalize Delivery.step dl r.s.delivery e = p
  rcases p with ⟨ds, dfx⟩
  exact ⟨rfl, rfl⟩

section
attribute [local irreducible] Delivery.step workflowDeliveryDeliver

/-- A `notice_shown` keeps `BindInv`: the shown notice, its obligation and its binding leave together,
and every other notice keeps its binding. -/
theorem shown_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventNoticeShown) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 := by
  rcases shown_step dl s.delivery e hk hi.1 with ⟨hn, hq⟩ | ⟨hsub, hnot⟩
  · exact quiet_delivery_preserves l dl s e hi hn hq
  by_cases ha : allowsWorkflowDelivery s e = true
  · have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 =
        (workflowDeliveryDeliver l dl ⟨s, []⟩ e).s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, ha]
    rw [hroute]
    have hN : ∀ f ∈ (Delivery.step dl s.delivery e).2, f.kind = Delivery.EffectNoticeCarried →
        f.noticeCarried.notice = e.noticeShown.notice := fun f hf hfk =>
      (Delivery.delivery_carried_matches_attempt dl s.delivery e f hf hfk).2.2.1
    obtain ⟨hR, hsubb, hrem⟩ := fold_route_inv l e.«at» e.noticeShown.notice
      (Delivery.step dl s.delivery e).2
      { (⟨s, []⟩ : WorkflowDeliveryRouting) with
        s := { s with delivery := (Delivery.step dl s.delivery e).1 } } hN (routeInv_of s hi)
    obtain ⟨hns, hws⟩ := deliver_parts l dl ⟨s, []⟩ e
    have hds := deliver_delivery l dl ⟨s, []⟩ e
    obtain ⟨hids, hrefs, hshape, hcorr⟩ := hR
    have hdids : ((Delivery.step dl s.delivery e).1.notices.map (·.id)).Sublist
        (s.delivery.notices.map (·.id)) := by
      rw [← ids_of_keys, ← ids_of_keys]
      exact hsub.map _
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
    · rw [hds]
      exact hi.1.sublist hdids
    · rw [hns]; exact hids
    · intro n hn
      rw [hds] at hn
      have hkey : noticeKey n ∈ s.delivery.notices.map noticeKey :=
        hsub.subset (List.mem_map_of_mem hn)
      obtain ⟨m, hm, heq⟩ := List.mem_map.1 hkey
      have heq' := noticeKey_eq heq
      obtain ⟨b, hbm, hbind⟩ := hi.2.2.1 m hm
      refine ⟨b, ?_, ?_⟩
      · rw [hns]
        refine Classical.byContradiction fun hnb => ?_
        obtain ⟨hbn, _⟩ := hrem b hbm hnb
        apply hnot
        rw [← hbn, hbind.1, heq'.1]
        exact List.mem_map_of_mem hn
      · exact stopBinding_of_key heq hbind
    · intro b hb
      rw [hns] at hb
      exact hshape b hb
    · intro id hid
      rw [hns, hws]
      exact hcorr id hid
    · rw [hns]; exact hrefs
  · have hfalse : allowsWorkflowDelivery s e = false := Bool.eq_false_iff.mpr ha
    have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 = s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, hfalse]
    rw [hroute]
    exact hi
end

theorem NoticeFrame.applyBegin (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventBegin) : NoticeFrame st (st.apply e) := by
  have h : st.apply e = st.begin e.effect := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventBegin]
  rw [h]
  rfl

theorem EffectFrame.applyBegin (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventBegin) : EffectFrame st (st.apply e) := by
  have h : st.apply e = st.begin e.effect := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventBegin]
  rw [h]
  rfl

theorem begin_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventBegin) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 :=
  quiet_delivery_preserves l dl s e hi
    (NoticeFrame.step dl s.delivery e (fun st => NoticeFrame.applyBegin st e hk))
    (EffectFrame.step dl s.delivery e (fun st => EffectFrame.applyBegin st e hk))

theorem delivery_event_route (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (hp : e.part = partDelivery) :
    stepWorkflowDelivery l dl s e = stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e.delivery) := by
  have hw : ¬ (partDelivery = partWorkflow ∨ partDelivery = partTable) := by decide
  simp only [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, hp, hw, ↓reduceIte]
  rfl

section
attribute [local irreducible] Delivery.step workflowDeliveryDeliver

/-- Every delivery event keeps `BindInv`. -/
theorem delivery_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (hp : e.part = partDelivery) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s e).1 := by
  rw [delivery_event_route l dl s e hp]
  generalize e.delivery = d
  by_cases ha : allowsWorkflowDelivery s d = true
  · by_cases k1 : d.kind = Delivery.EventFacts
    · exact facts_preserves l dl s d k1 hi
    by_cases k2 : d.kind = Delivery.EventUp
    · exact up_preserves l dl s d k2 hi
    by_cases k3 : d.kind = Delivery.EventDown
    · exact down_preserves l dl s d k3 hi
    by_cases k4 : d.kind = Delivery.EventTick
    · exact tick_preserves l dl s d k4 hi
    by_cases k5 : d.kind = Delivery.EventRestart
    · exact restart_preserves l dl s d k5 hi
    by_cases k6 : d.kind = Delivery.EventNoticeShown
    · exact shown_preserves l dl s d k6 hi
    by_cases k7 : d.kind = Delivery.EventBegin
    · exact begin_preserves l dl s d k7 hi
    by_cases k8 : d.kind = Delivery.EventPublished
    · exact published_preserves l dl s d k8 hi
    exfalso
    simp [allowsWorkflowDelivery, k1, k2, k3, k4, k5, k6, k7, k8] at ha
  · have hfalse : allowsWorkflowDelivery s d = false := Bool.eq_false_iff.mpr ha
    have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent d)).1 = s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, hfalse]
    rw [hroute]
    exact hi
end

section
attribute [local irreducible] Delivery.step workflowDeliveryDeliver

/-- A `notice_shown` keeps every binding it does not end, with its notice. Delivery drops the shown
notice only with its `notice_carried` (`shown_step_carry`), and that carry ends the notice's
obligation and so its binding. -/
theorem shown_keeps (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventNoticeShown) (hi : BindInv s) :
    KeepsHeld s (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 := by
  rcases shown_step_carry dl s.delivery e hk with ⟨hn, hq⟩ | ⟨hkeys, hc⟩
  · exact quiet_keeps l dl s e hn hq
  by_cases ha : allowsWorkflowDelivery s e = true
  · have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 =
        (workflowDeliveryDeliver l dl ⟨s, []⟩ e).s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, ha]
    rw [hroute]
    have hN : ∀ f ∈ (Delivery.step dl s.delivery e).2, f.kind = Delivery.EffectNoticeCarried →
        f.noticeCarried.notice = e.noticeShown.notice := fun f hf hfk =>
      (Delivery.delivery_carried_matches_attempt dl s.delivery e f hf hfk).2.2.1
    let r0 : WorkflowDeliveryRouting :=
      { (⟨s, []⟩ : WorkflowDeliveryRouting) with s := { s with delivery := (Delivery.step dl s.delivery e).1 } }
    obtain ⟨hR, hsubb, -⟩ := fold_route_inv l e.«at» e.noticeShown.notice
      (Delivery.step dl s.delivery e).2 r0 hN (routeInv_of s hi)
    obtain ⟨hns, -⟩ := deliver_parts l dl ⟨s, []⟩ e
    have hds := deliver_delivery l dl ⟨s, []⟩ e
    obtain ⟨f, hf, hfk⟩ : ∃ f ∈ (Delivery.step dl s.delivery e).2, f.kind = Delivery.EffectNoticeCarried := by
      obtain ⟨f, hf⟩ := List.exists_mem_of_ne_nil _ hc
      obtain ⟨hf, hfk⟩ := List.mem_filter.1 hf
      exact ⟨f, hf, by simpa using hfk⟩
    have hsub : ∀ b ∈ (workflowDeliveryDeliver l dl ⟨s, []⟩ e).s.notices, b ∈ s.notices := by
      intro b hb
      rw [hns] at hb
      exact hsubb b hb
    refine ⟨hsub, fun b hb n hn hnb => ?_⟩
    have hbN : b.notice ≠ e.noticeShown.notice := by
      intro heq
      have hbs := hsub b hb
      obtain ⟨issue, task, ep, href, -⟩ := hi.2.2.2.1 b hbs
      have hkind : b.ref.kind = Workflow.ObligationNotice := by rw [href]
      have hheld := (hi.2.2.2.2.1 b.ref hkind).1 ⟨b, hbs, rfl⟩
      have hgone := fold_ends_bound l e.«at» b hkind (Delivery.step dl s.delivery e).2 r0
        hi.2.1 hbs (Option.isSome_iff_exists.1 hheld) (fun g hg hgk => (hN g hg hgk).trans heq.symm)
        ⟨f, hf, hfk⟩
      rw [hns] at hb
      have hstill := (hR.2.2.2 b.ref hkind).1 ⟨b, hb, rfl⟩
      rw [hgone] at hstill
      exact absurd hstill (by decide)
    rw [hds]
    change noticeKey n ∈ (Delivery.step dl s.delivery e).1.notices.map noticeKey
    rw [hkeys]
    rcases Delivery.mem_removeFirst_or_match _ _ _ (List.mem_map_of_mem (f := noticeKey) hn) with h | h
    · exact h
    · have hid : n.id = e.noticeShown.notice := by simpa [noticeKey] using h
      exact absurd (hnb.symm.trans hid) hbN
  · have hfalse : allowsWorkflowDelivery s e = false := Bool.eq_false_iff.mpr ha
    have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 = s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, hfalse]
    rw [hroute]
    exact KeepsHeld.refl s

/-- Every delivery event makes no binding and keeps every binding it does not end, with its notice. -/
theorem delivery_keeps (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (hp : e.part = partDelivery) (hi : BindInv s) :
    KeepsHeld s (stepWorkflowDelivery l dl s e).1 := by
  rw [delivery_event_route l dl s e hp]
  generalize e.delivery = d
  by_cases ha : allowsWorkflowDelivery s d = true
  · by_cases k1 : d.kind = Delivery.EventFacts
    · exact quiet_keeps l dl s d (facts_notice_frame dl s.delivery d k1)
        (EffectFrame.step dl s.delivery d (fun st => EffectFrame.applyFacts st d k1))
    by_cases k2 : d.kind = Delivery.EventUp
    · exact quiet_keeps l dl s d (up_notice_frame dl s.delivery d k2)
        (EffectFrame.step dl s.delivery d (fun st => EffectFrame.applyUp st d k2))
    by_cases k3 : d.kind = Delivery.EventDown
    · exact quiet_keeps l dl s d (down_notice_frame dl s.delivery d k3)
        (EffectFrame.step dl s.delivery d (fun st => EffectFrame.applyDown st d k3))
    by_cases k4 : d.kind = Delivery.EventTick
    · exact quiet_keeps l dl s d (tick_notice_frame dl s.delivery d k4)
        (EffectFrame.step dl s.delivery d (fun st => EffectFrame.applyTick st d k4))
    by_cases k5 : d.kind = Delivery.EventRestart
    · exact quiet_keeps l dl s d (restart_notice_frame dl s.delivery d k5)
        (EffectFrame.step dl s.delivery d (fun st => EffectFrame.applyRestart st d k5))
    by_cases k6 : d.kind = Delivery.EventNoticeShown
    · exact shown_keeps l dl s d k6 hi
    by_cases k7 : d.kind = Delivery.EventBegin
    · exact quiet_keeps l dl s d (NoticeFrame.step dl s.delivery d (fun st => NoticeFrame.applyBegin st d k7))
        (EffectFrame.step dl s.delivery d (fun st => EffectFrame.applyBegin st d k7))
    by_cases k8 : d.kind = Delivery.EventPublished
    · exact quiet_keeps l dl s d (published_notice_frame dl s.delivery d k8)
        (EffectFrame.step dl s.delivery d (fun st => EffectFrame.applyPublished st d k8))
    exfalso
    simp [allowsWorkflowDelivery, k1, k2, k3, k4, k5, k6, k7, k8] at ha
  · have hfalse : allowsWorkflowDelivery s d = false := Bool.eq_false_iff.mpr ha
    have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent d)).1 = s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, hfalse]
    rw [hroute]
    exact KeepsHeld.refl s
end

/-- An event of no part the route knows, and an outside `notice_carried`, change nothing. -/
theorem unrouted_unchanged (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent)
    (h : (¬ (e.part = partWorkflow ∨ e.part = partTable) ∧ e.part ≠ partDelivery) ∨
      ((e.part = partWorkflow ∨ e.part = partTable) ∧
        (e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried"))) :
    (stepWorkflowDelivery l dl s e).1 = s := by
  rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩
  · simp only [stepWorkflowDelivery, h1, h2, ↓reduceIte]
  · simp only [stepWorkflowDelivery, h1, h2, ↓reduceIte, and_self]

/-! ## The table's `Inv` across every route event -/

theorem carried_keeps_tableInv (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (f : Delivery.Effect) (h : Inv r.s.workflow.table) :
    Inv (workflowDeliveryCarried l at_ r f).s.workflow.table := by
  rw [carried_split]
  rcases carriedTail_cases l at_ f (appended r f) with ⟨hw, -⟩ | ⟨n, -, -, -, hw, -⟩
  · rw [hw, (appended_fields r f).1]
    exact h
  · rw [hw, (appended_fields r f).1]
    exact workflow_keeps_inv l _ _ h

theorem fold_keeps_tableInv (l : Limits) (at_ : Core.Time) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting), Inv r.s.workflow.table →
      Inv (fs.foldl (workflowDeliveryCarried l at_) r).s.workflow.table
  | [], _, h => h
  | f :: fs, r, h => by
    rw [List.foldl_cons]
    exact fold_keeps_tableInv l at_ fs _ (carried_keeps_tableInv l at_ r f h)

theorem deliver_keeps_tableInv (l : Limits) (dl : Delivery.Limits) (r : WorkflowDeliveryRouting)
    (e : Delivery.Event) (h : Inv r.s.workflow.table) :
    Inv (workflowDeliveryDeliver l dl r e).s.workflow.table := by
  rw [(deliver_parts l dl r e).2]
  exact fold_keeps_tableInv l e.«at» _ _ h

section
attribute [local irreducible] workflowDeliveryDeliver

theorem stop_keeps_tableInv (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time)
    (r : WorkflowDeliveryRouting) (f : WorkflowEffect) (h : Inv r.s.workflow.table) :
    Inv (workflowDeliveryStop l dl at_ r f).s.workflow.table := by
  unfold workflowDeliveryStop
  dsimp only
  split
  · exact h
  · split
    · exact h
    · split
      · exact h
      · exact deliver_keeps_tableInv l dl _ _ h
end

theorem stops_keep_tableInv (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) :
    ∀ (fs : List WorkflowEffect) (r : WorkflowDeliveryRouting), Inv r.s.workflow.table →
      Inv (fs.foldl (workflowDeliveryStop l dl at_) r).s.workflow.table
  | [], _, h => h
  | f :: fs, r, h => by
    rw [List.foldl_cons]
    exact stops_keep_tableInv l dl at_ fs _ (stop_keeps_tableInv l dl at_ r f h)

section
attribute [local irreducible] stepWorkflow workflowDeliveryDeliver workflowDeliveryStop

/-- Every route step keeps the table's `Inv`. -/
theorem route_keeps_tableInv (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) (h : Inv s.workflow.table) :
    Inv (stepWorkflowDelivery l dl s e).1.workflow.table := by
  by_cases h1 : e.part = partWorkflow ∨ e.part = partTable
  · by_cases h2 : e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried"
    · rw [unrouted_unchanged l dl s e (Or.inr ⟨h1, h2⟩)]
      exact h
    · simp only [stepWorkflowDelivery, h1, h2, ↓reduceIte]
      generalize hp : stepWorkflow l s.workflow e.workflow = p
      rcases p with ⟨w, wfx⟩
      have hw : Inv w.table := by
        have := workflow_keeps_inv l s.workflow e.workflow h
        rw [hp] at this
        exact this
      exact stops_keep_tableInv l dl _ wfx _ hw
  · by_cases h3 : e.part = partDelivery
    · rw [delivery_event_route l dl s e h3]
      by_cases ha : allowsWorkflowDelivery s e.delivery = true
      · have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e.delivery)).1 =
            (workflowDeliveryDeliver l dl ⟨s, []⟩ e.delivery).s := by
          simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, ha]
        rw [hroute]
        exact deliver_keeps_tableInv l dl _ _ h
      · have hfalse : allowsWorkflowDelivery s e.delivery = false := Bool.eq_false_iff.mpr ha
        have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e.delivery)).1 = s := by
          simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, hfalse]
        rw [hroute]
        exact h
    · rw [unrouted_unchanged l dl s e (Or.inl ⟨h1, h3⟩)]
      exact h
end

/-! ## Reachability under fresh stops -/

/-- A stop the workflow emits as the route steps `e`. -/
def isStop (f : WorkflowEffect) : Bool := f.part == partWorkflow && f.workflow.kind == Workflow.EffectStop

/-- The notice obligation the route binds for a stop. -/
def stopRef (f : WorkflowEffect) : ID :=
  ⟨Workflow.ObligationNotice, Core.workflowNoticeSubject f.issue f.workflow.notice.task, f.workflow.id⟩

/-- The binding id the route gives a stop's notice. -/
def stopId (f : WorkflowEffect) : String := stopNoticeId f.issue f.workflow.id

/-- Stop-notice freshness, the input hypothesis the README states with the runner contract behind it:
each issue's workflow allocator never gives an identity it gave before, so the stops of `e` have
distinct binding ids and notice obligations, and none of them was used before. -/
def StopsFresh (l : Limits) (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent) : Prop :=
  (((stepWorkflow l s.workflow e.workflow).2.filter isStop).map stopId).Nodup ∧
  (((stepWorkflow l s.workflow e.workflow).2.filter isStop).map stopRef).Nodup ∧
  ∀ f ∈ (stepWorkflow l s.workflow e.workflow).2, isStop f = true →
    find? (stopRef f) s.workflow.table.entries = none ∧ ∀ b ∈ s.notices, b.notice ≠ stopId f

/-- The workflow-event case of the stop-only invariant: a routed workflow or table event, other than
an outside `notice_carried`, whose stops are fresh, keeps `BindInv`. -/
def WorkflowStepKeeps : Prop :=
  ∀ l dl s e, BindInv s → Inv s.workflow.table → (e.part = partWorkflow ∨ e.part = partTable) →
    ¬ (e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried") →
    StopsFresh l s e → BindInv (stepWorkflowDelivery l dl s e).1

/-- The states `route` reaches from the empty state, every step's stops fresh. -/
inductive FreshReached (route : DeliveryRoute) (l : Limits) (dl : Delivery.Limits) :
    WorkflowDeliveryState → Prop
  | init {s} : s.workflow.table = Table.empty → s.delivery.notices = [] → s.notices = [] →
      (∀ issue ∈ s.workflow.issues, issue.owed = []) → FreshReached route l dl s
  | step {s} (e : WorkflowDeliveryEvent) : StopsFresh l s e → FreshReached route l dl s →
      FreshReached route l dl (route l dl s e).1

/-- The notice the route readies for stop `g`: under the stop's binding id, to the stop's recipient,
for the stop's issue, telling (Go `route_workflow_delivery.go:150-152`). -/
def ReadiedFor (g : WorkflowEffect) (n : Delivery.Notice) : Prop :=
  n.id = stopId g ∧ n.to = g.workflow.notice.to ∧ n.issue = g.issue ∧ n.telling = true

theorem readiedFor_of_key {g : WorkflowEffect} {m n : Delivery.Notice} (h : noticeKey m = noticeKey n)
    (hr : ReadiedFor g m) : ReadiedFor g n := by
  obtain ⟨h1, h2, h3, h4⟩ := noticeKey_eq h
  exact ⟨h1.symm.trans hr.1, h4.symm.trans hr.2.1, h2.symm.trans hr.2.2.1, h3.symm.trans hr.2.2.2⟩

/-- A workflow or table event the route gives the workflow step: not an outside `notice_carried`,
which the wrapper refuses (Go `route_workflow_delivery.go:82-89`). -/
def RoutedEvent (e : WorkflowDeliveryEvent) : Prop :=
  (e.part = partWorkflow ∨ e.part = partTable) ∧
    ¬ (e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried")

instance (e : WorkflowDeliveryEvent) : Decidable (RoutedEvent e) := by
  unfold RoutedEvent; infer_instance

/-- One route step from `s` on `e` to `t`. A binding new in `t` is a stop of the workflow step's
answer to `e`, and the same step readies that stop's notice in delivery: a notice delivery did not
hold, under the stop's binding id, to the stop's recipient, for its issue, telling. A binding `t`
keeps keeps its delivery notice's id, recipient, issue and telling. At a routed event the step is
the workflow core's step (R8: the cores compose into one step; Go `route_workflow_delivery.go:89`,
`:127-129`), and every stop of its answer whose notice obligation its table opened is bound by its
own stop in that step, with its notice readied (README: "every stop-notice obligation the workflow
opens is bound by its own stop in the same step"; Go `:134-152`). -/
def StepReadies (l : Limits) (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent)
    (t : WorkflowDeliveryState) : Prop :=
  (∀ b ∈ t.notices, b ∉ s.notices →
    ∃ g ∈ (stepWorkflow l s.workflow e.workflow).2, isStop g = true ∧ b = ⟨stopId g, stopRef g⟩ ∧
      stopId g ∉ s.delivery.notices.map (·.id) ∧ ∃ n ∈ t.delivery.notices, ReadiedFor g n) ∧
  (∀ b ∈ s.notices, b ∈ t.notices → ∀ n ∈ s.delivery.notices, n.id = b.notice →
    ∃ n' ∈ t.delivery.notices, n'.id = n.id ∧ n'.to = n.to ∧ n'.issue = n.issue ∧ n'.telling = n.telling) ∧
  (RoutedEvent e →
    t.workflow = (stepWorkflow l s.workflow e.workflow).1 ∧
    ∀ g ∈ (stepWorkflow l s.workflow e.workflow).2, isStop g = true →
      (find? (stopRef g) (stepWorkflow l s.workflow e.workflow).1.table.entries).isSome = true →
      ⟨stopId g, stopRef g⟩ ∈ t.notices ∧ ∃ n ∈ t.delivery.notices, ReadiedFor g n)

/-- `stop_only`'s statement, R14 at the stop route ("No path refuses a notice, keeps it for an hour
or drops it on its own"). In every state `route` reaches, `BindInv` and the table's `Inv` hold and
every binding's notice is held by delivery (`BindingsHeld`); every step from it binds a stop only
while it readies that stop's notice, keeps each kept binding's notice, and at a routed event is the
workflow core's step and binds and readies every stop whose obligation it opens (`StepReadies`). With
`BindInv`'s correspondence, a stop's notice is in delivery, under the stop's id and recipient, from
the step that binds it until the step that removes its obligation and binding, which
`notice_carry_required_of_inv` puts at the notice's own carry. The Go states it at
`route_workflow_delivery.go:28-31` and binds and readies in one step at `:149-152`; delivery drops a
notice only at its show, with its `notice_carried` (delivery `notices.go:83-84`), or at a withdrawal
(`notices.go:43`), which the route refuses (`route_workflow_delivery.go:111-125`).

Its hypotheses are `FreshReached`'s. The runner starts with an empty table, no delivery notices or
bindings and no owed workflow task: R8's runner contract (README, "What this copy does not cover"),
whose test is `TestRunnerKeepsObligations` (`corerun/workflowcore/composed_points_test.go:146`). That
test calls `Runner.Sweep` at each boot and after each point, as `corerun/doc.go:48-52` says the
daemon does; the daemon has no caller of `Sweep` yet. `StopsFresh`: each
issue's allocator never gives an identity twice (`corerun/workflowcore/load.go:73`,
`corerun/apply.go:247`, `:335`, `mintedInOrder` at `:358-375`; test
`TestAReloadsMintedIsNeverBelowTheHighestCommittedId`, `corerun/workflowcore/minted_test.go:15`). -/
def StopOnly (route : DeliveryRoute) : Prop :=
  ∀ l dl s, FreshReached route l dl s →
    BindInv s ∧ Inv s.workflow.table ∧ BindingsHeld s ∧
    ∀ e, StopsFresh l s e → StepReadies l s e (route l dl s e).1

/-- A step that is not a routed event, makes no binding and keeps every kept binding's notice by key
readies as `StepReadies` asks. -/
theorem stepReadies_of_keeps (l : Limits) {s t : WorkflowDeliveryState} (e : WorkflowDeliveryEvent)
    (hr : ¬ RoutedEvent e) (hk : KeepsHeld s t) : StepReadies l s e t := by
  refine ⟨fun b hb hb0 => absurd (hk.1 b hb) hb0, fun b _ hbt n hn hnb => ?_, fun h => absurd h hr⟩
  obtain ⟨n', hn', hkey⟩ := List.mem_map.1 (hk.2 b hbt n hn hnb)
  obtain ⟨h1, h2, h3, h4⟩ := noticeKey_eq hkey
  exact ⟨n', hn', h1, h4, h2, h3⟩

/-- The stop-only invariant and the table's `Inv` hold in every state reached with fresh stops, given
the workflow-event case. Every delivery event, every outside `notice_carried` and every event of
no part is proved here; `WorkflowStepKeeps` is the one case this theorem takes. -/
theorem stop_only_fresh (hw : WorkflowStepKeeps) :
    ∀ l dl s, FreshReached stepWorkflowDelivery l dl s → BindInv s ∧ Inv s.workflow.table := by
  intro l dl s hr
  induction hr with
  | init ht hd hb _ =>
    exact ⟨bindInv_init _ ht hd hb, by rw [ht]; exact inv_empty⟩
  | step e hfresh _ ih =>
    obtain ⟨hb, ht⟩ := ih
    refine ⟨?_, route_keeps_tableInv l dl _ e ht⟩
    by_cases h1 : e.part = partWorkflow ∨ e.part = partTable
    · by_cases h2 : e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried"
      · rw [unrouted_unchanged l dl _ e (Or.inr ⟨h1, h2⟩)]
        exact hb
      · exact hw l dl _ e hb ht h1 h2 hfresh
    · by_cases h3 : e.part = partDelivery
      · exact delivery_preserves l dl _ e h3 hb
      · rw [unrouted_unchanged l dl _ e (Or.inl ⟨h1, h3⟩)]
        exact hb

/--
info: 'Daemon.WorkflowDeliveryWitness.carried_event_other' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms carried_event_other
/--
info: 'Daemon.WorkflowDeliveryWitness.carried_bound_result' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms carried_bound_result
/--
info: 'Daemon.WorkflowDeliveryWitness.carried_route_inv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms carried_route_inv
/--
info: 'Daemon.WorkflowDeliveryWitness.fold_route_inv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fold_route_inv
/--
info: 'Daemon.WorkflowDeliveryWitness.deliver_parts' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms deliver_parts
/--
info: 'Daemon.WorkflowDeliveryWitness.shown_preserves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms shown_preserves
/--
info: 'Daemon.WorkflowDeliveryWitness.NoticeFrame.applyBegin' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms NoticeFrame.applyBegin
/--
info: 'Daemon.WorkflowDeliveryWitness.EffectFrame.applyBegin' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms EffectFrame.applyBegin
/--
info: 'Daemon.WorkflowDeliveryWitness.begin_preserves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms begin_preserves
/--
info: 'Daemon.WorkflowDeliveryWitness.delivery_event_route' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms delivery_event_route
/--
info: 'Daemon.WorkflowDeliveryWitness.delivery_preserves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms delivery_preserves
/--
info: 'Daemon.WorkflowDeliveryWitness.unrouted_unchanged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unrouted_unchanged
/--
info: 'Daemon.WorkflowDeliveryWitness.carried_keeps_tableInv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms carried_keeps_tableInv
/--
info: 'Daemon.WorkflowDeliveryWitness.fold_keeps_tableInv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fold_keeps_tableInv
/--
info: 'Daemon.WorkflowDeliveryWitness.deliver_keeps_tableInv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms deliver_keeps_tableInv
/--
info: 'Daemon.WorkflowDeliveryWitness.stop_keeps_tableInv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stop_keeps_tableInv
/--
info: 'Daemon.WorkflowDeliveryWitness.stops_keep_tableInv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stops_keep_tableInv
/--
info: 'Daemon.WorkflowDeliveryWitness.route_keeps_tableInv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms route_keeps_tableInv
/--
info: 'Daemon.WorkflowDeliveryWitness.stop_only_fresh' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stop_only_fresh
/--
info: 'Daemon.WorkflowDeliveryWitness.shown_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms shown_keeps
/--
info: 'Daemon.WorkflowDeliveryWitness.delivery_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms delivery_keeps
/-- info: 'Daemon.WorkflowDeliveryWitness.readiedFor_of_key' depends on axioms: [propext] -/
#guard_msgs in #print axioms readiedFor_of_key
/--
info: 'Daemon.WorkflowDeliveryWitness.stepReadies_of_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stepReadies_of_keeps

end Daemon.WorkflowDeliveryWitness
