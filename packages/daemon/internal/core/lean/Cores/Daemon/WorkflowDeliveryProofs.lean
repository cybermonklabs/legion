import Cores.Daemon.WorkflowDelivery
import Cores.Daemon.WorkflowDeliveryInvariant
import Cores.Daemon.WorkflowProofs
import Cores.Delivery.C5Triggers
import Cores.Delivery.Witnesses

/-!
# The stop-notice route's carry contract

`notice_carry_required`: on every state and every event, a workflow notice obligation that a binding
`b` alone names leaves the table only at a delivery `notice_shown` of `b`'s own notice, for the
attempt that notice was sent with, by that recipient and launch, in a step that emits delivery's
`notice_carried` for it. A publish, a stale attempt, another notice's carry and a table carry from
the runner end nothing.

`WellBound s b` constrains the state, not the event: the table holds `b.ref`, a notice obligation,
and no binding but `b` names it. The route binds a stop's notice only while the table holds its
obligation, and drops the binding in the step that ends it. Two stops share a reference only when one
issue key holds `/`; Dispatch issue keys cannot (`envoy/internal/dispatch/api/server.go`,
`issueKeyShape`), which is the producer contract `Core.workflowNoticeSubject` rests on.
-/

namespace Daemon.WorkflowDeliveryWitness

open Daemon.WorkflowWitness

abbrev Route := Limits → Delivery.Limits → WorkflowDeliveryState →
  WorkflowDeliveryEvent → WorkflowDeliveryState × List WorkflowDeliveryEffect

/-- The table holds `b.ref`, a notice obligation, and no binding but `b` names it. -/
def WellBound (s : WorkflowDeliveryState) (b : WorkflowDeliveryNotice) : Prop :=
  b.ref.kind = Workflow.ObligationNotice ∧
  (∀ n ∈ s.notices, n.ref = b.ref → n = b) ∧
  (find? b.ref s.workflow.table.entries).isSome = true

instance (s : WorkflowDeliveryState) (b : WorkflowDeliveryNotice) : Decidable (WellBound s b) := by
  unfold WellBound; infer_instance

def NoticeCarryRequired (route : Route) : Prop :=
  ∀ l dl s e b, WellBound s b →
    (find? b.ref (route l dl s e).1.workflow.table.entries).isNone = true →
    e.part = partDelivery ∧ e.delivery.kind = Delivery.EventNoticeShown ∧
    e.delivery.noticeShown.notice = b.notice ∧
    (∃ n ∈ s.delivery.notices, n.id = b.notice ∧ n.phase ≠ Delivery.NoticeWaiting ∧
      n.attempt.n = e.delivery.noticeShown.attempt ∧
      n.attempt.recipient = e.delivery.noticeShown.agent ∧
      n.attempt.launch = e.delivery.noticeShown.launch) ∧
    ((route l dl s e).2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == b.notice) = true

def NoticeCarrySufficient (route : Route) : Prop :=
  ∀ l dl s e b, (s.notices.map (·.notice)).Nodup → b.ref.kind = Workflow.ObligationNotice →
    (find? b.ref s.workflow.table.entries).isSome = true → b ∈ s.notices →
    e.part = partDelivery → e.delivery.kind = Delivery.EventNoticeShown →
    (∃ f ∈ (Delivery.step dl s.delivery e.delivery).2,
      f.kind = Delivery.EffectNoticeCarried ∧ f.noticeCarried.notice = b.notice) →
    (find? b.ref (route l dl s e).1.workflow.table.entries).isNone = true

theorem slash_free_subject_issue (issue issue' task task' : String)
    (hi : '/' ∉ issue.toList) (hi' : '/' ∉ issue'.toList)
    (h : Core.workflowNoticeSubject issue task = Core.workflowNoticeSubject issue' task') :
    issue = issue' := by
  have heq : issue.toList ++ '/' :: task.toList = issue'.toList ++ '/' :: task'.toList := by
    apply List.append_cancel_left (as := ("workflow:" : String).toList)
    have hslash : ("/" : String).toList = ['/'] := by decide
    simpa only [Core.workflowNoticeSubject, String.toList_append, List.append_assoc, hslash,
      List.cons_append, List.nil_append] using congrArg String.toList h
  have hp : ∀ c ∈ issue.toList, (c != '/') = true := by
    intro c hc
    simp only [bne_iff_ne]
    intro he
    apply hi
    exact he ▸ hc
  have hp' : ∀ c ∈ issue'.toList, (c != '/') = true := by
    intro c hc
    simp only [bne_iff_ne]
    intro he
    apply hi'
    exact he ▸ hc
  have htake := congrArg (List.takeWhile (fun c : Char => c != '/')) heq
  rw [List.takeWhile_append_of_pos hp, List.takeWhile_append_of_pos hp'] at htake
  simp only [List.takeWhile_cons, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, List.append_nil] at htake
  exact String.toList_injective htake

theorem find_binding {bindings : List WorkflowDeliveryNotice} {b : WorkflowDeliveryNotice}
    (hn : (bindings.map (·.notice)).Nodup) (hb : b ∈ bindings) :
    bindings.find? (fun n => n.notice == b.notice) = some b := by
  induction bindings with
  | nil => simp at hb
  | cons n rest ih =>
    rw [List.map_cons, List.nodup_cons] at hn
    rw [List.find?_cons]
    by_cases h : n.notice = b.notice
    · have heq : n = b := by
        rcases List.mem_cons.1 hb with rfl | hb'
        · rfl
        · exact absurd (h ▸ List.mem_map_of_mem hb') hn.1
      simp [heq]
    · have hb' : b ∈ rest := by
        rcases List.mem_cons.1 hb with rfl | hb'
        · exact absurd rfl h
        · exact hb'
      have hn' : (n.notice == b.notice) = false := by simpa using h
      rw [hn']
      exact ih hn.2 hb'

theorem binding_refs_unique (s : WorkflowDeliveryState)
    (hn : (s.notices.map (·.notice)).Nodup) (horigin : BindingOrigins s)
    (a b : WorkflowDeliveryNotice) (ha : a ∈ s.notices) (hb : b ∈ s.notices)
    (href : a.ref = b.ref) : a = b := by
  obtain ⟨ia, ta, ea, hia, hara, hana⟩ := horigin a ha
  obtain ⟨ib, tb, eb, hib, hbrb, hbnb⟩ := horigin b hb
  have hsubject := congrArg ID.subject href
  have hepisode := congrArg ID.episode href
  rw [hara, hbrb] at hsubject hepisode
  change Core.workflowNoticeSubject ia ta = Core.workflowNoticeSubject ib tb at hsubject
  change ea = eb at hepisode
  have hissue : ia = ib := slash_free_subject_issue ia ib ta tb hia hib hsubject
  have hnotice : a.notice = b.notice := by rw [hana, hbnb, hissue, hepisode]
  have hfinda := find_binding hn ha
  have hfindb := find_binding hn hb
  rw [hnotice, hfindb] at hfinda
  exact (Option.some.inj hfinda).symm

/-! ## The workflow route ends no notice but at its own carry -/

theorem run_kept (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry),
    find? id t.entries = some x →
    (∃ x', find? id (runOf stepTable l t evs).entries = some x') ∨
      ∃ ev ∈ evs, ∃ y : Entry, y.id = id ∧ PermittedEnd y ev
  | [], _, x, hx => Or.inl ⟨x, hx⟩
  | ev :: evs, t, x, hx => by
    rcases kept_step l t ev id x hx with ⟨x', hx', -⟩ | ⟨-, hp⟩
    · rcases run_kept l id evs _ x' hx' with h | ⟨ev', hev', y, hy, hp'⟩
      · exact Or.inl h
      · exact Or.inr ⟨ev', List.mem_cons_of_mem _ hev', y, hy, hp'⟩
    · exact Or.inr ⟨ev, List.mem_cons_self .., x, find?_id hx, hp⟩

/-- Without `Inv`: a held notice obligation survives every workflow or table event but its own
`notice_carried`, since the core closes and moots only step obligations. -/
theorem stepWorkflow_keeps_notice (l : Limits) (w : WorkflowState) (e : WorkflowEvent) (id : ID)
    (x : Entry) (hn : id.kind = Workflow.ObligationNotice) (hx : find? id w.table.entries = some x)
    (hnc : ¬ (e.part = partTable ∧ e.table.kind = "notice_carried" ∧ e.table.ref = id)) :
    ∃ x', find? id (stepWorkflow l w e).1.table.entries = some x' := by
  obtain ⟨evs, hF, hev⟩ := route_follows l w e
  have ht := hF.1
  simp only at ht
  rw [ht]
  rcases run_kept l id evs _ x hx with h | ⟨ev, hmem, y, hyid, hperm⟩
  · exact h
  · exfalso
    rcases hev ev hmem with ⟨-, g, hg, hcg⟩ | ⟨hp, rfl, hs⟩ | ⟨-, hoc⟩
    · rcases c5Event_some hcg with ⟨-, rfl⟩ | ⟨hgk, rfl⟩ | ⟨hgk, rfl⟩
      · rcases hperm with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ <;> kind_contra hk
      · rcases hperm with ⟨-, hid, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩
        · exact workflow_no_notice_end w e id hn ⟨g, hg, Or.inl ⟨hgk, hid.trans hyid⟩⟩
        · kind_contra hk
        · kind_contra hk
      · rcases hperm with ⟨hk, -⟩ | ⟨-, hid, -⟩ | ⟨hk, -⟩
        · kind_contra hk
        · exact workflow_no_notice_end w e id hn ⟨g, hg, Or.inr ⟨hgk, hid.trans hyid⟩⟩
        · kind_contra hk
    · rcases hperm with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, hr, -⟩
      · rcases hs with h | h | h <;> rw [hk] at h <;> exact absurd h (by decide)
      · rcases hs with h | h | h <;> rw [hk] at h <;> exact absurd h (by decide)
      · exact hnc ⟨hp, hk, hr.trans hyid⟩
    · rcases hperm with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ <;> rw [hk] at hoc <;> exact absurd hoc (by decide)

theorem carried_event_keeps_absent (l : Limits) (w : WorkflowState) (at_ : Core.Time)
    (ref id : ID) (h : find? id w.table.entries = none) :
    find? id (stepWorkflow l w (workflowTableEvent (noticeCarriedEvent at_ ref))).1.table.entries = none := by
  rw [route_table l w _ rfl]
  change find? id (table l ⟨w, []⟩ (noticeCarriedEvent at_ ref)).s.table.entries = none
  rcases table_cases l ⟨w, []⟩ (noticeCarriedEvent at_ ref) with
    ⟨hnot, _⟩ | ⟨_, _, hroute⟩ | ⟨_, hk, _⟩
  · exact False.elim (hnot (Or.inr (Or.inl rfl)))
  · rw [hroute]
    change find? id (stepCarried w.table ref).1.entries = none
    unfold stepCarried
    split
    · split
      · rw [prune_entries]
        by_cases heq : ref = id
        · subst ref
          exact find?_removeAll_same _ _
        · rw [find?_removeAll_other heq]
          exact h
      · exact h
    · exact h
  · simp [noticeCarriedEvent] at hk

/-! ## One delivery effect -/

def wrapDelivery (f : Delivery.Effect) : WorkflowDeliveryEffect :=
  { part := partDelivery, workflow := default, delivery := f }

/-- `workflowDeliveryCarried` before its `notice_carried` row, without `let`, so `split` reaches
its `if`. -/
def appended (r : WorkflowDeliveryRouting) (f : Delivery.Effect) : WorkflowDeliveryRouting :=
  if f.kind == Delivery.EffectPublish && r.s.notices.any (fun n => n.notice == f.publish.notice) then
    { s := { r.s with publishes := r.s.publishes ++ [{ effect := f.id, notice := f.publish.notice }] },
      effects := r.effects ++ [wrapDelivery f] }
  else { r with effects := r.effects ++ [wrapDelivery f] }

/-- The `notice_carried` row of `workflowDeliveryCarried`, without `let`. -/
def carriedTail (l : Limits) (at_ : Core.Time) (f : Delivery.Effect) (r : WorkflowDeliveryRouting) :
    WorkflowDeliveryRouting :=
  if f.kind != Delivery.EffectNoticeCarried then r
  else match r.s.notices.find? (fun n => n.notice == f.noticeCarried.notice) with
    | none => r
    | some n =>
      if !(r.s.workflow.table.entries.any (fun entry => entry.id == n.ref)) then r
      else if (workflowDeliveryTable l at_ n.ref r).s.workflow.table.entries.any
          (fun entry => entry.id == n.ref) then workflowDeliveryTable l at_ n.ref r
      else
        { workflowDeliveryTable l at_ n.ref r with
          s := { (workflowDeliveryTable l at_ n.ref r).s with
            notices := Delivery.removeFirst (fun n => n.notice == f.noticeCarried.notice)
              (workflowDeliveryTable l at_ n.ref r).s.notices } }

theorem carried_split (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting) (f : Delivery.Effect) :
    workflowDeliveryCarried l at_ r f = carriedTail l at_ f (appended r f) := by
  first
    | rfl
    | (unfold workflowDeliveryCarried carriedTail appended
       dsimp only
       repeat' split
       all_goals rfl)

theorem appended_fields (r : WorkflowDeliveryRouting) (f : Delivery.Effect) :
    (appended r f).s.workflow = r.s.workflow ∧ (appended r f).s.notices = r.s.notices ∧
      (appended r f).effects = r.effects ++ [wrapDelivery f] := by
  unfold appended
  split <;> exact ⟨rfl, rfl, rfl⟩

theorem table_fields (l : Limits) (at_ : Core.Time) (ref : ID) (r : WorkflowDeliveryRouting) :
    (workflowDeliveryTable l at_ ref r).s.workflow =
        (stepWorkflow l r.s.workflow (workflowTableEvent (noticeCarriedEvent at_ ref))).1 ∧
      (workflowDeliveryTable l at_ ref r).s.notices = r.s.notices ∧
      ∃ tail, (workflowDeliveryTable l at_ ref r).effects = r.effects ++ tail := by
  unfold workflowDeliveryTable
  generalize stepWorkflow l r.s.workflow (workflowTableEvent (noticeCarriedEvent at_ ref)) = p
  rcases p with ⟨ws, wfx⟩
  exact ⟨rfl, rfl, _, rfl⟩

/-- The row changes the workflow and the bindings only at a `notice_carried` of a bound notice: then
the table takes that binding's carry, and the binding may leave. -/
theorem carriedTail_cases (l : Limits) (at_ : Core.Time) (f : Delivery.Effect) (x : WorkflowDeliveryRouting) :
    ((carriedTail l at_ f x).s.workflow = x.s.workflow ∧ (carriedTail l at_ f x).s.notices = x.s.notices) ∨
    ∃ n, n ∈ x.s.notices ∧ n.notice = f.noticeCarried.notice ∧ f.kind = Delivery.EffectNoticeCarried ∧
      (carriedTail l at_ f x).s.workflow =
        (stepWorkflow l x.s.workflow (workflowTableEvent (noticeCarriedEvent at_ n.ref))).1 ∧
      ((carriedTail l at_ f x).s.notices = x.s.notices ∨
        (carriedTail l at_ f x).s.notices =
          Delivery.removeFirst (fun m => m.notice == f.noticeCarried.notice) x.s.notices) := by
  unfold carriedTail
  split
  · exact Or.inl ⟨rfl, rfl⟩
  · rename_i hk
    have hk' : f.kind = Delivery.EffectNoticeCarried := by
      first
        | simpa using hk
        | exact Classical.byContradiction fun h => hk (bne_iff_ne.mpr h)
    split
    · exact Or.inl ⟨rfl, rfl⟩
    · rename_i n hn
      have hmem : n ∈ x.s.notices := List.mem_of_find?_eq_some hn
      have hnote : n.notice = f.noticeCarried.notice := by
        have := List.find?_some hn
        simpa using this
      split
      · exact Or.inl ⟨rfl, rfl⟩
      · split
        · exact Or.inr ⟨n, hmem, hnote, hk', (table_fields l at_ n.ref x).1,
            Or.inl (table_fields l at_ n.ref x).2.1⟩
        · exact Or.inr ⟨n, hmem, hnote, hk', (table_fields l at_ n.ref x).1,
            Or.inr (congrArg (Delivery.removeFirst fun m => m.notice == f.noticeCarried.notice)
              (table_fields l at_ n.ref x).2.1)⟩

theorem carriedTail_effects (l : Limits) (at_ : Core.Time) (f : Delivery.Effect) (x : WorkflowDeliveryRouting) :
    ∃ tail, (carriedTail l at_ f x).effects = x.effects ++ tail := by
  unfold carriedTail
  split
  · exact ⟨[], (List.append_nil _).symm⟩
  · split
    · exact ⟨[], (List.append_nil _).symm⟩
    · rename_i n _
      split
      · exact ⟨[], (List.append_nil _).symm⟩
      · split
        · exact (table_fields l at_ n.ref x).2.2
        · exact (table_fields l at_ n.ref x).2.2

theorem carried_effects (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting) (f : Delivery.Effect) :
    ∃ tail, (workflowDeliveryCarried l at_ r f).effects = r.effects ++ wrapDelivery f :: tail := by
  rw [carried_split]
  obtain ⟨tail, ht⟩ := carriedTail_effects l at_ f (appended r f)
  refine ⟨tail, ?_⟩
  rw [ht, (appended_fields r f).2.2]
  simp

theorem carried_quiet (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting) (f : Delivery.Effect)
    (hk : f.kind ≠ Delivery.EffectNoticeCarried) :
    (workflowDeliveryCarried l at_ r f).s.workflow = r.s.workflow := by
  rw [carried_split]
  rcases carriedTail_cases l at_ f (appended r f) with ⟨hw, -⟩ | ⟨_, _, _, hk', _⟩
  · rw [hw]
    exact (appended_fields r f).1
  · exact absurd hk' hk
theorem carried_ends_bound (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (f : Delivery.Effect) (b : WorkflowDeliveryNotice)
    (hn : (r.s.notices.map (·.notice)).Nodup) (hb : b ∈ r.s.notices)
    (hk : f.kind = Delivery.EffectNoticeCarried) (hid : f.noticeCarried.notice = b.notice)
    (hkind : b.ref.kind = Workflow.ObligationNotice)
    (x : Entry) (hx : find? b.ref r.s.workflow.table.entries = some x) :
    find? b.ref (workflowDeliveryCarried l at_ r f).s.workflow.table.entries = none := by
  have hfind : (appended r f).s.notices.find? (fun n => n.notice == f.noticeCarried.notice) = some b := by
    rw [hid, (appended_fields r f).2.1]
    exact find_binding hn hb
  have hx' : find? b.ref (appended r f).s.workflow.table.entries = some x := by
    rw [(appended_fields r f).1]
    exact hx
  have htable : ((appended r f).s.workflow.table.entries.any (fun entry => entry.id == b.ref)) = true := by
    exact List.any_eq_true.2 ⟨x, find?_mem hx', by simp [find?_id hx']⟩
  have hended := workflow_notice_carried l (appended r f).s.workflow at_ b.ref x hkind hx'
  rw [carried_split]
  unfold carriedTail
  simp only [hk, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, hfind, htable, Bool.not_true]
  split <;> exact hended


theorem carried_keeps_absent (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (f : Delivery.Effect) (id : ID) (h : find? id r.s.workflow.table.entries = none) :
    find? id (workflowDeliveryCarried l at_ r f).s.workflow.table.entries = none := by
  rw [carried_split]
  rcases carriedTail_cases l at_ f (appended r f) with ⟨hw, -⟩ | ⟨n, _, _, _, hw, _⟩
  · rw [hw, (appended_fields r f).1]
    exact h
  · rw [hw, (appended_fields r f).1]
    exact carried_event_keeps_absent l r.s.workflow at_ n.ref id h

theorem fold_keeps_absent (l : Limits) (at_ : Core.Time) (id : ID) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting),
      find? id r.s.workflow.table.entries = none →
      find? id (fs.foldl (workflowDeliveryCarried l at_) r).s.workflow.table.entries = none
  | [], _, h => h
  | f :: fs, r, h => by
    rw [List.foldl_cons]
    exact fold_keeps_absent l at_ id fs _ (carried_keeps_absent l at_ r f id h)

theorem carried_notices_quiet (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (f : Delivery.Effect) (hk : f.kind ≠ Delivery.EffectNoticeCarried) :
    (workflowDeliveryCarried l at_ r f).s.notices = r.s.notices := by
  rw [carried_split]
  rcases carriedTail_cases l at_ f (appended r f) with ⟨_, hn⟩ | ⟨_, _, _, hk', _⟩
  · rw [hn]
    exact (appended_fields r f).2.1
  · exact absurd hk' hk

theorem fold_ends_bound (l : Limits) (at_ : Core.Time) (b : WorkflowDeliveryNotice)
    (hkind : b.ref.kind = Workflow.ObligationNotice) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting),
      (r.s.notices.map (·.notice)).Nodup → b ∈ r.s.notices →
      (∃ x, find? b.ref r.s.workflow.table.entries = some x) →
      (∀ f ∈ fs, f.kind = Delivery.EffectNoticeCarried → f.noticeCarried.notice = b.notice) →
      (∃ f ∈ fs, f.kind = Delivery.EffectNoticeCarried) →
      find? b.ref (fs.foldl (workflowDeliveryCarried l at_) r).s.workflow.table.entries = none
  | [], _, _, _, _, _, ⟨_, h, _⟩ => by simp at h
  | f :: fs, r, hn, hb, ⟨x, hx⟩, hall, hex => by
    rw [List.foldl_cons]
    by_cases hk : f.kind = Delivery.EffectNoticeCarried
    · have h := carried_ends_bound l at_ r f b hn hb hk (hall f (List.mem_cons_self ..) hk) hkind x hx
      exact fold_keeps_absent l at_ b.ref fs _ h
    · have hq := carried_quiet l at_ r f hk
      have hnq := carried_notices_quiet l at_ r f hk
      apply fold_ends_bound l at_ b hkind fs _
      · rw [hnq]; exact hn
      · rw [hnq]; exact hb
      · rw [hq]; exact ⟨x, hx⟩
      · exact fun g hg => hall g (List.mem_cons_of_mem _ hg)
      · obtain ⟨g, hg, hgk⟩ := hex
        rcases List.mem_cons.1 hg with rfl | hg
        · exact absurd hgk hk
        · exact ⟨g, hg, hgk⟩

/-- One delivery effect keeps the obligation `b.ref` and draws its bindings from `N0`, unless it is
the `notice_carried` of `b`'s own notice. -/
theorem carried_keeps (l : Limits) (at_ : Core.Time) (b : WorkflowDeliveryNotice)
    (N0 : List WorkflowDeliveryNotice) (hb : b.ref.kind = Workflow.ObligationNotice)
    (huniq : ∀ n ∈ N0, n.ref = b.ref → n = b) (r : WorkflowDeliveryRouting) (f : Delivery.Effect)
    (hsub : ∀ n ∈ r.s.notices, n ∈ N0) (hheld : ∃ x, find? b.ref r.s.workflow.table.entries = some x) :
    (∀ n ∈ (workflowDeliveryCarried l at_ r f).s.notices, n ∈ N0) ∧
      ((∃ x, find? b.ref (workflowDeliveryCarried l at_ r f).s.workflow.table.entries = some x) ∨
        (f.kind = Delivery.EffectNoticeCarried ∧ f.noticeCarried.notice = b.notice)) := by
  obtain ⟨haw, han, -⟩ := appended_fields r f
  rw [carried_split]
  rcases carriedTail_cases l at_ f (appended r f) with ⟨hw, hn⟩ | ⟨n, hmem, hnote, hk, hw, hn⟩
  · rw [hw, hn, haw, han]
    exact ⟨hsub, Or.inl hheld⟩
  · rw [han] at hmem
    refine ⟨?_, ?_⟩
    · rcases hn with hn | hn
      · rw [hn, han]
        exact hsub
      · rw [hn, han]
        intro m hm
        exact hsub m (Delivery.mem_removeFirst_subset _ _ m hm)
    · by_cases href : n.ref = b.ref
      · right
        rw [← huniq n (hsub n hmem) href]
        exact ⟨hk, hnote.symm⟩
      · left
        obtain ⟨y, hy⟩ := hheld
        rw [hw, haw]
        exact stepWorkflow_keeps_notice l r.s.workflow
          (workflowTableEvent (noticeCarriedEvent at_ n.ref)) b.ref y hb hy (fun h => href h.2.2)

/-! ## A delivery step -/

theorem fold_carried (l : Limits) (at_ : Core.Time) (b : WorkflowDeliveryNotice)
    (N0 : List WorkflowDeliveryNotice) (hb : b.ref.kind = Workflow.ObligationNotice)
    (huniq : ∀ n ∈ N0, n.ref = b.ref → n = b) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting),
      (∀ n ∈ r.s.notices, n ∈ N0) → (∃ x, find? b.ref r.s.workflow.table.entries = some x) →
      (∃ x, find? b.ref (fs.foldl (workflowDeliveryCarried l at_) r).s.workflow.table.entries = some x) ∨
        ∃ f ∈ fs, f.kind = Delivery.EffectNoticeCarried ∧ f.noticeCarried.notice = b.notice
  | [], _, _, hheld => Or.inl hheld
  | f :: fs, r, hsub, hheld => by
    obtain ⟨hsub', hstep⟩ := carried_keeps l at_ b N0 hb huniq r f hsub hheld
    rw [List.foldl_cons]
    rcases hstep with hheld' | hd
    · rcases fold_carried l at_ b N0 hb huniq fs _ hsub' hheld' with h | ⟨g, hg, hgd⟩
      · exact Or.inl h
      · exact Or.inr ⟨g, List.mem_cons_of_mem _ hg, hgd⟩
    · exact Or.inr ⟨f, List.mem_cons_self .., hd⟩

theorem fold_effects (l : Limits) (at_ : Core.Time) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting),
      (∀ g ∈ r.effects, g ∈ (fs.foldl (workflowDeliveryCarried l at_) r).effects) ∧
        ∀ f ∈ fs, wrapDelivery f ∈ (fs.foldl (workflowDeliveryCarried l at_) r).effects
  | [], _ => ⟨fun _ hg => hg, fun _ hf => by simp at hf⟩
  | f :: fs, r => by
    rw [List.foldl_cons]
    obtain ⟨tail, ht⟩ := carried_effects l at_ r f
    obtain ⟨hkeep, hall⟩ := fold_effects l at_ fs (workflowDeliveryCarried l at_ r f)
    refine ⟨fun g hg => hkeep g (by rw [ht]; exact List.mem_append_left _ hg), fun g hg => ?_⟩
    rcases List.mem_cons.1 hg with rfl | hg
    · exact hkeep _ (by rw [ht]; exact List.mem_append_right _ (List.mem_cons_self ..))
    · exact hall g hg

theorem fold_quiet (l : Limits) (at_ : Core.Time) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting),
      (∀ f ∈ fs, f.kind ≠ Delivery.EffectNoticeCarried) →
      (fs.foldl (workflowDeliveryCarried l at_) r).s.workflow = r.s.workflow
  | [], _, _ => rfl
  | f :: fs, r, h => by
    rw [List.foldl_cons, fold_quiet l at_ fs _ (fun g hg => h g (List.mem_cons_of_mem _ hg))]
    exact carried_quiet l at_ r f (h f (List.mem_cons_self ..))

theorem deliver_fields (l : Limits) (dl : Delivery.Limits) (r : WorkflowDeliveryRouting) (e : Delivery.Event) :
    (workflowDeliveryDeliver l dl r e).s.workflow =
        ((Delivery.step dl r.s.delivery e).2.foldl (workflowDeliveryCarried l e.«at»)
          { r with s := { r.s with delivery := (Delivery.step dl r.s.delivery e).1 } }).s.workflow ∧
      (workflowDeliveryDeliver l dl r e).effects =
        ((Delivery.step dl r.s.delivery e).2.foldl (workflowDeliveryCarried l e.«at»)
          { r with s := { r.s with delivery := (Delivery.step dl r.s.delivery e).1 } }).effects := by
  unfold workflowDeliveryDeliver
  generalize Delivery.step dl r.s.delivery e = p
  rcases p with ⟨ds, dfx⟩
  exact ⟨rfl, rfl⟩

/-- A delivery step that ends `b.ref` emitted delivery's `notice_carried` of `b`'s notice, and the
route passed it on. -/
theorem deliver_carries_bound (l : Limits) (dl : Delivery.Limits) (r : WorkflowDeliveryRouting)
    (e : Delivery.Event) (b : WorkflowDeliveryNotice) (N0 : List WorkflowDeliveryNotice)
    (hb : b.ref.kind = Workflow.ObligationNotice) (huniq : ∀ n ∈ N0, n.ref = b.ref → n = b)
    (hsub : ∀ n ∈ r.s.notices, n ∈ N0) (hheld : ∃ x, find? b.ref r.s.workflow.table.entries = some x)
    (hgone : (find? b.ref (workflowDeliveryDeliver l dl r e).s.workflow.table.entries).isNone = true) :
    ∃ f ∈ (Delivery.step dl r.s.delivery e).2, f.kind = Delivery.EffectNoticeCarried ∧
      f.noticeCarried.notice = b.notice ∧ wrapDelivery f ∈ (workflowDeliveryDeliver l dl r e).effects := by
  obtain ⟨hw, heff⟩ := deliver_fields l dl r e
  rw [hw] at hgone
  rw [heff]
  generalize Delivery.step dl r.s.delivery e = p at hgone ⊢
  rcases p with ⟨ds, fs⟩
  rcases fold_carried l e.«at» b N0 hb huniq fs { r with s := { r.s with delivery := ds } } hsub hheld with
    ⟨x, hx⟩ | ⟨f, hf, hk, hnote⟩
  · rw [hx] at hgone
    simp at hgone
  · exact ⟨f, hf, hk, hnote, (fold_effects l e.«at» _ _).2 f hf⟩

theorem notice_carry_sufficient : NoticeCarrySufficient stepWorkflowDelivery := by
  intro l dl s e b hinv hkind hheld hb hp he ⟨f, hf, hk, hid⟩
  have hsource := Delivery.delivery_carried_matches_attempt dl s.delivery e.delivery f hf hk
  have hshown : e.delivery.noticeShown.notice = b.notice := hsource.2.2.1.symm.trans hid
  have hany : s.notices.any (fun n => n.notice == e.delivery.noticeShown.notice) = true := by
    exact List.any_eq_true.2 ⟨b, hb, by simp [hshown]⟩
  have hadmit : allowsWorkflowDelivery s e.delivery = true := by
    simp [allowsWorkflowDelivery, he, Delivery.EventNoticeShown, Delivery.EventFacts, Delivery.EventUp,
      Delivery.EventDown, Delivery.EventTick, Delivery.EventRestart, hany]
  have hroute : (stepWorkflowDelivery l dl s e).1.workflow =
      (workflowDeliveryDeliver l dl ⟨s, []⟩ e.delivery).s.workflow := by
    simp [stepWorkflowDelivery, hp, partDelivery, partWorkflow, partTable, hadmit]
  rw [hroute, (deliver_fields l dl ⟨s, []⟩ e.delivery).1]
  apply Option.isNone_iff_eq_none.2
  apply fold_ends_bound l e.delivery.«at» b hkind
  · exact hinv
  · exact hb
  · exact Option.isSome_iff_exists.1 hheld
  · intro g hg hgk
    have h := Delivery.delivery_carried_matches_attempt dl s.delivery e.delivery g hg hgk
    exact h.2.2.1.trans hshown
  · exact ⟨f, hf, hk⟩

/-! ## A workflow step -/

theorem ready_carries_nothing (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind ≠ Delivery.EventNoticeShown) :
    ∀ f ∈ (Delivery.step dl s e).2, f.kind ≠ Delivery.EffectNoticeCarried :=
  fun f hf hc => hk (((Delivery.step_new dl s e).1 f hf).2.2.2.1 hc).1

/-- A stop's `notice_ready` carries no notice, so routing a workflow effect leaves the table as the
workflow step left it. -/
theorem stop_workflow (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (f : WorkflowEffect) : (workflowDeliveryStop l dl at_ r f).s.workflow = r.s.workflow := by
  unfold workflowDeliveryStop
  dsimp only
  repeat' split
  all_goals first
    | (rw [(deliver_fields l dl _ _).1]
       apply fold_quiet
       apply ready_carries_nothing
       first | decide | simp [Delivery.EventNoticeReady, Delivery.EventNoticeShown])
    | rfl

theorem stops_workflow (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time) :
    ∀ (fs : List WorkflowEffect) (r : WorkflowDeliveryRouting),
      (fs.foldl (workflowDeliveryStop l dl at_) r).s.workflow = r.s.workflow
  | [], _ => rfl
  | f :: fs, r => by
    rw [List.foldl_cons, stops_workflow l dl at_ fs _, stop_workflow]

/-! ## The routed step -/

/-- A refusal or an event of no part keeps the workflow state; a workflow or table event that is not
a runner's carry takes the workflow step's table; a delivery event the route admits is a delivery
step on the state. -/
theorem route_cases (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent) :
    (stepWorkflowDelivery l dl s e).1.workflow = s.workflow ∨
    (¬ (e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried") ∧
      (stepWorkflowDelivery l dl s e).1.workflow = (stepWorkflow l s.workflow e.workflow).1) ∨
    (e.part = partDelivery ∧
      (stepWorkflowDelivery l dl s e).1 = (workflowDeliveryDeliver l dl ⟨s, []⟩ e.delivery).s ∧
      (stepWorkflowDelivery l dl s e).2 = (workflowDeliveryDeliver l dl ⟨s, []⟩ e.delivery).effects) := by
  unfold stepWorkflowDelivery
  dsimp only
  by_cases h1 : e.part = partWorkflow ∨ e.part = partTable
  · rw [ite_eq_left h1]
    by_cases h2 : e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried"
    · rw [ite_eq_left h2]
      exact Or.inl rfl
    · rw [ite_eq_right h2]
      refine Or.inr (Or.inl ⟨h2, ?_⟩)
      generalize stepWorkflow l s.workflow e.workflow = p
      rcases p with ⟨ws, wfx⟩
      exact stops_workflow l dl _ wfx _
  · rw [ite_eq_right h1]
    by_cases h3 : e.part = partDelivery
    · rw [ite_eq_left h3]
      by_cases h4 : allowsWorkflowDelivery s e.delivery = true
      · rw [ite_eq_left h4]
        exact Or.inr (Or.inr ⟨h3, rfl, rfl⟩)
      · rw [ite_eq_right h4]
        exact Or.inl rfl
    · rw [ite_eq_right h3]
      exact Or.inl rfl

/-- A bound stop notice's obligation ends only at the `notice_shown` of that notice's sent attempt,
by its recipient's launch, in the step that emits delivery's `notice_carried` of it. -/
theorem notice_carry_required : NoticeCarryRequired stepWorkflowDelivery := by
  intro l dl s e b hb hgone
  obtain ⟨hkind, huniq, hheld⟩ := hb
  obtain ⟨x0, hx0⟩ := Option.isSome_iff_exists.1 hheld
  rcases route_cases l dl s e with hsame | ⟨hnc, hw⟩ | ⟨hp, hs, hfx⟩
  · rw [hsame, hx0] at hgone
    simp at hgone
  · obtain ⟨x1, hx1⟩ := stepWorkflow_keeps_notice l s.workflow e.workflow b.ref x0 hkind hx0
      (fun h => hnc ⟨h.1, h.2.1⟩)
    rw [hw, hx1] at hgone
    simp at hgone
  · rw [hs] at hgone
    obtain ⟨f, hf, hk, hnote, hwrap⟩ :=
      deliver_carries_bound l dl ⟨s, []⟩ e.delivery b s.notices hkind huniq (fun _ hn => hn) ⟨x0, hx0⟩
        hgone
    obtain ⟨hshow, ⟨n, hfind, hph, hat, hrec, hla⟩, hnot, -, -⟩ :=
      Delivery.delivery_carried_matches_attempt dl s.delivery e.delivery f hf hk
    have hshown : e.delivery.noticeShown.notice = b.notice := hnot.symm.trans hnote
    have hid : n.id = e.delivery.noticeShown.notice := by
      have := List.find?_some hfind
      simpa using this
    refine ⟨hp, hshow, hshown,
      ⟨n, List.mem_of_find?_eq_some hfind, hid.trans hshown, hph, hat, hrec, hla⟩, ?_⟩
    rw [hfx]
    exact List.any_eq_true.2 ⟨wrapDelivery f, hwrap, by simp [wrapDelivery, hk, hnote]⟩

/--
info: 'Daemon.WorkflowDeliveryWitness.notice_carry_required' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms notice_carry_required

/--
info: 'Daemon.WorkflowDeliveryWitness.notice_carry_sufficient' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms notice_carry_sufficient

/--
info: 'Daemon.WorkflowDeliveryWitness.binding_refs_unique' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms binding_refs_unique

theorem wellBound_of_origins (s : WorkflowDeliveryState) (b : WorkflowDeliveryNotice)
    (hinv : BindInv s) (horigin : BindingOrigins s) (hb : b ∈ s.notices)
    (hheld : (find? b.ref s.workflow.table.entries).isSome = true) : WellBound s b := by
  obtain ⟨issue, task, ep, _, href, _⟩ := horigin b hb
  refine ⟨?_, ?_, hheld⟩
  · rw [href]
  · intro n hn heq
    exact binding_refs_unique s hinv.2.1 horigin n b hn hb heq

theorem notice_carry_required_of_origins (l : Limits) (dl : Delivery.Limits)
    (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent) (b : WorkflowDeliveryNotice)
    (hinv : BindInv s) (horigin : BindingOrigins s) (hb : b ∈ s.notices)
    (hheld : (find? b.ref s.workflow.table.entries).isSome = true)
    (hgone : (find? b.ref (stepWorkflowDelivery l dl s e).1.workflow.table.entries).isNone = true) :
    e.part = partDelivery ∧ e.delivery.kind = Delivery.EventNoticeShown ∧
    e.delivery.noticeShown.notice = b.notice ∧
    (∃ n ∈ s.delivery.notices, n.id = b.notice ∧ n.phase ≠ Delivery.NoticeWaiting ∧
      n.attempt.n = e.delivery.noticeShown.attempt ∧
      n.attempt.recipient = e.delivery.noticeShown.agent ∧
      n.attempt.launch = e.delivery.noticeShown.launch) ∧
    ((stepWorkflowDelivery l dl s e).2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == b.notice) = true :=
  notice_carry_required l dl s e b (wellBound_of_origins s b hinv horigin hb hheld) hgone

theorem eq_of_nodup_ref {bindings : List WorkflowDeliveryNotice} (hn : (bindings.map (·.ref)).Nodup) :
    ∀ a ∈ bindings, ∀ b ∈ bindings, a.ref = b.ref → a = b := by
  induction bindings with
  | nil => intro a ha; simp at ha
  | cons x rest ih =>
    rw [List.map_cons, List.nodup_cons] at hn
    intro a ha b hb href
    rcases List.mem_cons.1 ha with rfl | ha' <;> rcases List.mem_cons.1 hb with rfl | hb'
    · rfl
    · exact absurd (href ▸ List.mem_map_of_mem hb') hn.1
    · exact absurd (href.symm ▸ List.mem_map_of_mem ha') hn.1
    · exact ih hn.2 a ha' b hb' href

theorem wellBound_of_inv (s : WorkflowDeliveryState) (b : WorkflowDeliveryNotice)
    (hinv : BindInv s) (hb : b ∈ s.notices)
    (hheld : (find? b.ref s.workflow.table.entries).isSome = true) : WellBound s b := by
  obtain ⟨issue, task, ep, href, _⟩ := hinv.2.2.2.1 b hb
  refine ⟨by rw [href], ?_, hheld⟩
  intro n hn heq
  exact eq_of_nodup_ref hinv.2.2.2.2.2 n hn b hb heq

/-- Necessity over the reachable invariant alone: a bound stop notice's obligation leaves the table
only at the `notice_shown` of that notice's sent attempt, with delivery's `notice_carried` passed on. -/
theorem notice_carry_required_of_inv (l : Limits) (dl : Delivery.Limits)
    (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent) (b : WorkflowDeliveryNotice)
    (hinv : BindInv s) (hb : b ∈ s.notices)
    (hheld : (find? b.ref s.workflow.table.entries).isSome = true)
    (hgone : (find? b.ref (stepWorkflowDelivery l dl s e).1.workflow.table.entries).isNone = true) :
    e.part = partDelivery ∧ e.delivery.kind = Delivery.EventNoticeShown ∧
    e.delivery.noticeShown.notice = b.notice ∧
    (∃ n ∈ s.delivery.notices, n.id = b.notice ∧ n.phase ≠ Delivery.NoticeWaiting ∧
      n.attempt.n = e.delivery.noticeShown.attempt ∧
      n.attempt.recipient = e.delivery.noticeShown.agent ∧
      n.attempt.launch = e.delivery.noticeShown.launch) ∧
    ((stepWorkflowDelivery l dl s e).2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == b.notice) = true :=
  notice_carry_required l dl s e b (wellBound_of_inv s b hinv hb hheld) hgone

/--
info: 'Daemon.WorkflowDeliveryWitness.notice_carry_required_of_inv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms notice_carry_required_of_inv

/--
info: 'Daemon.WorkflowDeliveryWitness.notice_carry_required_of_origins' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms notice_carry_required_of_origins

/-! ## Witnesses: one stop's publish, stale show and own carry; a second stop's carry -/

def initial : WorkflowDeliveryState :=
  { workflow := stopping,
    delivery := { (default : Delivery.State) with
      sessions := [{ (default : Delivery.Session) with
        agent := "L-1/architect", known := true, up := true, launch := 1,
        facts := { (default : Delivery.Facts) with launch := 1, ready := true, recipient := true } }] },
    notices := [] }

def runEvent (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent) : WorkflowDeliveryState :=
  (stepWorkflowDelivery defaultLimits Delivery.Witness.defaults s e).1

def stoppedResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults initial
    (workflowDeliveryWorkflowEvent stopped)

def afterStop : WorkflowDeliveryState := stoppedResult.1

def binding : WorkflowDeliveryNotice := afterStop.notices.headD default

def publication : Delivery.Effect :=
  ((stoppedResult.2.find? fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectPublish).map
    (·.delivery)).getD default

def published : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with
    kind := Delivery.EventPublished, «at» := 201,
    published := ⟨publication.id, Delivery.PublishAccepted⟩ }

def shown (id : String) (attempt : Int64) : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with
    kind := Delivery.EventNoticeShown, «at» := 204,
    noticeShown := ⟨"L-1/architect", 1, id, attempt⟩ }

def heldRef (ref : ID) (s : WorkflowDeliveryState) : Bool := (find? ref s.workflow.table.entries).isSome

def held (s : WorkflowDeliveryState) : Bool := heldRef binding.ref s

def afterPublish : WorkflowDeliveryState := runEvent afterStop published

def failedPublish : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with
    kind := Delivery.EventPublished, «at» := 201,
    published := ⟨publication.id, Delivery.PublishFailed⟩ }

def afterFailedPublish : WorkflowDeliveryState := runEvent afterStop failedPublish

def retry : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with kind := Delivery.EventTick, «at» := 30201 }

def retryResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults afterFailedPublish retry

def afterWrongAttempt : WorkflowDeliveryState := runEvent afterPublish (shown binding.notice 2)

def ownResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults afterWrongAttempt
    (shown binding.notice 1)

def rawCarry : WorkflowDeliveryEvent := workflowDeliveryWorkflowEvent
  (workflowTableEvent (noticeCarriedEvent 201 binding.ref))

/-- The route refuses a delivery `notice_ready` from outside, so the other notice is a second stop's:
issue L-8 stops first and its notice is published, then L-7 stops. -/
def twoStops : WorkflowDeliveryState :=
  { initial with workflow := ⟨Table.empty, [auditing, { auditing with issue := "L-8" }]⟩ }

def otherStopResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults twoStops
    (workflowDeliveryWorkflowEvent { stopped with issue := "L-8" })

def otherBinding : WorkflowDeliveryNotice := otherStopResult.1.notices.headD default

def otherPublication : Delivery.Effect :=
  ((otherStopResult.2.find? fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectPublish).map
    (·.delivery)).getD default

def otherPublished : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with
    kind := Delivery.EventPublished, «at» := 201,
    published := ⟨otherPublication.id, Delivery.PublishAccepted⟩ }

def bothBound : WorkflowDeliveryState :=
  runEvent (runEvent otherStopResult.1 otherPublished) (workflowDeliveryWorkflowEvent stopped)

def stopBinding : WorkflowDeliveryNotice := bothBound.notices.getLastD default

def otherShown : WorkflowDeliveryEvent := shown otherBinding.notice 1

def otherResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults bothBound otherShown

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- The stop binds one notice and publishes attempt 1; the publish result and a show of attempt 2
keep the obligation; the show of attempt 1 carries it, ends it and drops the binding. The state
before that show is `WellBound`, so `notice_carry_required` covers the step. -/
theorem stop_publish_wrong_attempt_and_matching_carry :
    afterStop.notices = [binding] ∧
    binding.ref.kind = Workflow.ObligationNotice ∧
    publication.kind = Delivery.EffectPublish ∧
    publication.publish.notice = binding.notice ∧
    publication.publish.attempt = 1 ∧
    held afterStop = true ∧
    held afterPublish = true ∧
    WellBound afterWrongAttempt binding ∧
    (ownResult.2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == binding.notice) = true ∧
    (find? binding.ref ownResult.1.workflow.table.entries).isNone = true ∧ ownResult.1.notices = [] := by
  decide +kernel

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- Two stops hold one binding each; the carry of L-8's notice ends L-8's obligation and binding
only, and L-7's binding stays `WellBound`. -/
theorem another_notice_carry_keeps_stop :
    bothBound.notices = [otherBinding, stopBinding] ∧
    stopBinding.notice ≠ otherBinding.notice ∧
    WellBound bothBound stopBinding ∧ WellBound bothBound otherBinding ∧
    (otherResult.2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == otherBinding.notice) = true ∧
    heldRef otherBinding.ref otherResult.1 = false ∧
    heldRef stopBinding.ref otherResult.1 = true ∧
    otherResult.1.notices = [stopBinding] := by
  decide +kernel

/--
info: 'Daemon.WorkflowDeliveryWitness.stop_publish_wrong_attempt_and_matching_carry' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms stop_publish_wrong_attempt_and_matching_carry

/--
info: 'Daemon.WorkflowDeliveryWitness.another_notice_carry_keeps_stop' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms another_notice_carry_keeps_stop

end Daemon.WorkflowDeliveryWitness
