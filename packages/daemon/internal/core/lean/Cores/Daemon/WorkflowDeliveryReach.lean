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

theorem eq_of_nodup_map {α β : Type} (g : α → β) {xs : List α} (hn : (xs.map g).Nodup) :
    ∀ a ∈ xs, ∀ b ∈ xs, g a = g b → a = b := by
  induction xs with
  | nil => intro a ha; simp at ha
  | cons x rest ih =>
    rw [List.map_cons, List.nodup_cons] at hn
    intro a ha b hb hab
    rcases List.mem_cons.1 ha with rfl | ha' <;> rcases List.mem_cons.1 hb with rfl | hb'
    · rfl
    · exact absurd (hab ▸ List.mem_map_of_mem hb') hn.1
    · exact absurd (hab.symm ▸ List.mem_map_of_mem ha') hn.1
    · exact ih hn.2 a ha' b hb' hab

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
      have heq' : m.id = n.id ∧ m.issue = n.issue ∧ m.telling = n.telling := by
        simpa [noticeKey] using heq
      obtain ⟨b, hbm, hbind⟩ := hi.2.2.1 m hm
      refine ⟨b, ?_, ?_⟩
      · rw [hns]
        refine Classical.byContradiction fun hnb => ?_
        obtain ⟨hbn, _⟩ := hrem b hbm hnb
        apply hnot
        rw [← hbn, hbind.1, heq'.1]
        exact List.mem_map_of_mem hn
      · simpa [StopBinding, ← heq'.1, ← heq'.2.1, ← heq'.2.2] using hbind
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

/-- info: 'Daemon.WorkflowDeliveryWitness.eq_of_nodup_map' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms eq_of_nodup_map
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

end Daemon.WorkflowDeliveryWitness
