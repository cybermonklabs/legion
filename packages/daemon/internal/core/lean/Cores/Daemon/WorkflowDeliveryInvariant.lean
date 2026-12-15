import Cores.Daemon.WorkflowDelivery

namespace Daemon

def stopNoticeId (issue : String) (ep : Int64) : String :=
  "workflow-stop:" ++ toString issue.toUTF8.size ++ ":" ++ issue ++ ":" ++ toString ep

def StopBinding (b : WorkflowDeliveryNotice) (n : Delivery.Notice) : Prop :=
  b.notice = n.id ∧ n.telling = true ∧ ∃ task ep,
    b.ref = ⟨Workflow.ObligationNotice, Core.workflowNoticeSubject n.issue task, ep⟩ ∧
    n.id = stopNoticeId n.issue ep

def NoticesBound (s : WorkflowDeliveryState) : Prop :=
  ∀ n ∈ s.delivery.notices, ∃ b ∈ s.notices, StopBinding b n

def BindingsShaped (s : WorkflowDeliveryState) : Prop :=
  ∀ b ∈ s.notices, ∃ issue task ep,
    b.ref = ⟨Workflow.ObligationNotice, Core.workflowNoticeSubject issue task, ep⟩ ∧
    b.notice = stopNoticeId issue ep

def SlashFree (issue : String) : Prop := '/' ∉ issue.toList

def BindingOrigins (s : WorkflowDeliveryState) : Prop :=
  ∀ b ∈ s.notices, ∃ issue task ep, SlashFree issue ∧
    b.ref = ⟨Workflow.ObligationNotice, Core.workflowNoticeSubject issue task, ep⟩ ∧
    b.notice = stopNoticeId issue ep

def BindingTableCorresponds (s : WorkflowDeliveryState) : Prop :=
  ∀ id : ID, id.kind = Workflow.ObligationNotice →
    ((∃ b ∈ s.notices, b.ref = id) ↔
      (find? id s.workflow.table.entries).isSome = true)

def BindInv (s : WorkflowDeliveryState) : Prop :=
  (s.delivery.notices.map (·.id)).Nodup ∧
  (s.notices.map (·.notice)).Nodup ∧ NoticesBound s ∧ BindingsShaped s ∧
  BindingTableCorresponds s

abbrev DeliveryRoute := Limits → Delivery.Limits → WorkflowDeliveryState →
  WorkflowDeliveryEvent → WorkflowDeliveryState × List WorkflowDeliveryEffect

inductive Reached (route : DeliveryRoute) (l : Limits) (dl : Delivery.Limits) : WorkflowDeliveryState → Prop
  | init {s} : s.workflow.table = Table.empty → s.delivery.notices = [] → s.notices = [] →
      (∀ issue ∈ s.workflow.issues, issue.owed = []) → Reached route l dl s
  | step {s} (e : WorkflowDeliveryEvent) : Reached route l dl s → Reached route l dl (route l dl s e).1

def StopOnly (route : DeliveryRoute) : Prop :=
  ∀ l dl s, Reached route l dl s → BindInv s

def ProducerKeys (e : WorkflowDeliveryEvent) : Prop :=
  e.workflow.part = partWorkflow → SlashFree e.workflow.issue

inductive KeyedReached (route : DeliveryRoute) (l : Limits) (dl : Delivery.Limits) : WorkflowDeliveryState → Prop
  | init {s} : s.workflow.table = Table.empty → s.delivery.notices = [] → s.notices = [] →
      (∀ issue ∈ s.workflow.issues, issue.owed = []) → KeyedReached route l dl s
  | step {s} (e : WorkflowDeliveryEvent) : ProducerKeys e → KeyedReached route l dl s →
      KeyedReached route l dl (route l dl s e).1

theorem bindInv_init (s : WorkflowDeliveryState) (ht : s.workflow.table = Table.empty)
    (hd : s.delivery.notices = []) (hb : s.notices = []) : BindInv s := by
  simp [BindInv, NoticesBound, BindingsShaped, BindingTableCorresponds, ht, hd, hb, Table.empty, find?]

theorem bindingOrigins_init (s : WorkflowDeliveryState) (hb : s.notices = []) : BindingOrigins s := by
  simp [BindingOrigins, hb]

theorem BindInv.bound_any {s : WorkflowDeliveryState} (h : BindInv s)
    (n : Delivery.Notice) (hn : n ∈ s.delivery.notices) :
    (s.notices.any fun b => b.notice == n.id) = true := by
  obtain ⟨b, hb, hbind⟩ := h.2.2.1 n hn
  exact List.any_eq_true.2 ⟨b, hb, by simp [hbind.1]⟩

def noticeKey (n : Delivery.Notice) : String × String × Bool :=
  (n.id, n.issue, n.telling)

theorem noticeKey_modifyFirst (p : Delivery.Notice → Bool) (f : Delivery.Notice → Delivery.Notice)
    (hf : ∀ n, noticeKey (f n) = noticeKey n) :
    ∀ ns, (Delivery.modifyFirst p f ns).map noticeKey = ns.map noticeKey
  | [] => rfl
  | n :: ns => by
    simp only [Delivery.modifyFirst]
    split <;> simp [hf, noticeKey_modifyFirst p f hf ns]

theorem noticeKey_modifyIdx (f : Delivery.Notice → Delivery.Notice)
    (hf : ∀ n, noticeKey (f n) = noticeKey n) :
    ∀ i ns, (Delivery.modifyIdx i f ns).map noticeKey = ns.map noticeKey
  | i, [] => by cases i <;> rfl
  | 0, n :: ns => by simp [Delivery.modifyIdx, hf]
  | i + 1, n :: ns => by simp [Delivery.modifyIdx, noticeKey_modifyIdx f hf i ns]

def NoticeFrame (a b : Delivery.St) : Prop :=
  b.s.notices.map noticeKey = a.s.notices.map noticeKey

theorem NoticeFrame.refl (st : Delivery.St) : NoticeFrame st st := rfl

theorem NoticeFrame.trans {a b c : Delivery.St} (hab : NoticeFrame a b) (hbc : NoticeFrame b c) :
    NoticeFrame a c := Eq.trans hbc hab

theorem NoticeFrame.onNotice (st : Delivery.St) (id : String) (f : Delivery.Notice → Delivery.Notice)
    (hf : ∀ n, noticeKey (f n) = noticeKey n) : NoticeFrame st (st.onNotice id f) :=
  noticeKey_modifyFirst (·.id == id) f hf st.s.notices

theorem NoticeFrame.onNoticeIdx (st : Delivery.St) (i : Nat) (f : Delivery.Notice → Delivery.Notice)
    (hf : ∀ n, noticeKey (f n) = noticeKey n) : NoticeFrame st (st.onNoticeIdx i f) :=
  noticeKey_modifyIdx f hf i st.s.notices

theorem bindInv_of_notice_frame (s t : WorkflowDeliveryState) (hinv : BindInv s)
    (hn : t.delivery.notices.map noticeKey = s.delivery.notices.map noticeKey)
    (hb : t.notices = s.notices) (ht : t.workflow.table.entries = s.workflow.table.entries) :
    BindInv t := by
  have hid : t.delivery.notices.map (·.id) = s.delivery.notices.map (·.id) := by
    have h := congrArg (List.map Prod.fst) hn
    simpa [noticeKey, List.map_map, Function.comp_def] using h
  refine ⟨hid ▸ hinv.1, ?_, ?_, ?_, ?_⟩
  · rw [hb]; exact hinv.2.1
  · intro n hmem
    have hkey : noticeKey n ∈ s.delivery.notices.map noticeKey := by
      rw [← hn]
      exact List.mem_map_of_mem hmem
    obtain ⟨m, hm, heq⟩ := List.mem_map.1 hkey
    have heq' : m.id = n.id ∧ m.issue = n.issue ∧ m.telling = n.telling := by
      simpa [noticeKey] using heq
    obtain ⟨b, hbm, hbind⟩ := hinv.2.2.1 m hm
    refine ⟨b, ?_, ?_⟩
    · rw [hb]; exact hbm
    · simpa [StopBinding, ← heq'.1, ← heq'.2.1, ← heq'.2.2] using hbind
  · rw [show BindingsShaped t = BindingsShaped s by simp [BindingsShaped, hb]]
    exact hinv.2.2.2.1
  · rw [show BindingTableCorresponds t = BindingTableCorresponds s by
      simp [BindingTableCorresponds, hb, ht]]
    exact hinv.2.2.2.2

theorem external_notice_ready_refused (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventNoticeReady) :
    (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 = s ∧
    ((stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).2.any fun f =>
      f.part == partRoute && f.route.kind == refuseDeliveryEvent) = true := by
  simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable,
    allowsWorkflowDelivery, hk, Delivery.EventFacts, Delivery.EventUp, Delivery.EventDown,
    Delivery.EventTick, Delivery.EventRestart, Delivery.EventNoticeShown, Delivery.EventBegin,
    Delivery.EventPublished, Delivery.EventNoticeReady, partRoute, refuseDeliveryEvent]

theorem external_notice_ready_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventNoticeReady) (hinv : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 := by
  rw [(external_notice_ready_refused l dl s e hk).1]
  exact hinv

/-- info: 'Daemon.bindInv_init' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms bindInv_init
/-- info: 'Daemon.bindingOrigins_init' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms bindingOrigins_init
/-- info: 'Daemon.BindInv.bound_any' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms BindInv.bound_any
/-- info: 'Daemon.noticeKey_modifyFirst' depends on axioms: [propext] -/
#guard_msgs in #print axioms noticeKey_modifyFirst
/-- info: 'Daemon.noticeKey_modifyIdx' depends on axioms: [propext] -/
#guard_msgs in #print axioms noticeKey_modifyIdx
/-- info: 'Daemon.NoticeFrame.refl' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.refl
/-- info: 'Daemon.NoticeFrame.trans' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.trans
/-- info: 'Daemon.NoticeFrame.onNotice' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoticeFrame.onNotice
/-- info: 'Daemon.NoticeFrame.onNoticeIdx' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoticeFrame.onNoticeIdx
/-- info: 'Daemon.bindInv_of_notice_frame' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms bindInv_of_notice_frame
/-- info: 'Daemon.external_notice_ready_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms external_notice_ready_refused
/-- info: 'Daemon.external_notice_ready_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms external_notice_ready_preserves

end Daemon
