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

def BindingTableCorresponds (s : WorkflowDeliveryState) : Prop :=
  ∀ id : ID, id.kind = Workflow.ObligationNotice →
    ((∃ b ∈ s.notices, b.ref = id) ↔
      (find? id s.workflow.table.entries).isSome = true)

def BindInv (s : WorkflowDeliveryState) : Prop :=
  (s.delivery.notices.map (·.id)).Nodup ∧
  (s.notices.map (·.notice)).Nodup ∧ NoticesBound s ∧ BindingsShaped s ∧
  BindingTableCorresponds s ∧ (s.notices.map (·.ref)).Nodup

/-- Every binding's stop notice is held by delivery: a notice under the binding's id, telling, for
the issue its obligation names (`StopBinding`). -/
def BindingsHeld (s : WorkflowDeliveryState) : Prop :=
  ∀ b ∈ s.notices, ∃ n ∈ s.delivery.notices, StopBinding b n

abbrev DeliveryRoute := Limits → Delivery.Limits → WorkflowDeliveryState →
  WorkflowDeliveryEvent → WorkflowDeliveryState × List WorkflowDeliveryEffect

theorem bindInv_init (s : WorkflowDeliveryState) (ht : s.workflow.table = Table.empty)
    (hd : s.delivery.notices = []) (hb : s.notices = []) : BindInv s := by
  simp [BindInv, NoticesBound, BindingsShaped, BindingTableCorresponds, ht, hd, hb, Table.empty, find?]

theorem BindInv.bound_any {s : WorkflowDeliveryState} (h : BindInv s)
    (n : Delivery.Notice) (hn : n ∈ s.delivery.notices) :
    (s.notices.any fun b => b.notice == n.id) = true := by
  obtain ⟨b, hb, hbind⟩ := h.2.2.1 n hn
  exact List.any_eq_true.2 ⟨b, hb, by simp [hbind.1]⟩

/-- What the stop route reads of a delivery notice: its id, issue, telling and recipient. -/
def noticeKey (n : Delivery.Notice) : String × String × Bool × String :=
  (n.id, n.issue, n.telling, n.to)

theorem noticeKey_eq {m n : Delivery.Notice} (h : noticeKey m = noticeKey n) :
    m.id = n.id ∧ m.issue = n.issue ∧ m.telling = n.telling ∧ m.to = n.to := by
  simpa [noticeKey] using h

theorem stopBinding_of_key {b : WorkflowDeliveryNotice} {m n : Delivery.Notice}
    (h : noticeKey m = noticeKey n) (hb : StopBinding b m) : StopBinding b n := by
  obtain ⟨h1, h2, h3, -⟩ := noticeKey_eq h
  simpa [StopBinding, ← h1, ← h2, ← h3] using hb

/-- A step from `s` to `t` makes no binding, and every binding `t` keeps still has, by key, each
delivery notice of `s` under its id. -/
def KeepsHeld (s t : WorkflowDeliveryState) : Prop :=
  (∀ b ∈ t.notices, b ∈ s.notices) ∧
  ∀ b ∈ t.notices, ∀ n ∈ s.delivery.notices, n.id = b.notice →
    noticeKey n ∈ t.delivery.notices.map noticeKey

theorem KeepsHeld.refl (s : WorkflowDeliveryState) : KeepsHeld s s :=
  ⟨fun _ hb => hb, fun _ _ _ hn _ => List.mem_map_of_mem hn⟩

theorem bindingsHeld_of_keeps {s t : WorkflowDeliveryState} (hh : BindingsHeld s) (hk : KeepsHeld s t) :
    BindingsHeld t := by
  intro b hb
  obtain ⟨n, hn, hbn⟩ := hh b (hk.1 b hb)
  obtain ⟨n', hn', hkey⟩ := List.mem_map.1 (hk.2 b hb n hn hbn.1.symm)
  exact ⟨n', hn', stopBinding_of_key hkey.symm hbn⟩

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

theorem NoticeFrame.cancel (st : Delivery.St) (id : Core.EffectID) :
    NoticeFrame st (st.cancel id).1 := by
  unfold Delivery.St.cancel
  split
  · exact NoticeFrame.refl _
  · split <;> rfl

theorem NoticeFrame.unneed (st : Delivery.St) (n : Delivery.Notice) :
    NoticeFrame st (st.unneed n) := by
  unfold Delivery.St.unneed
  split <;> rfl

theorem NoticeFrame.emit (st : Delivery.St) (f : Delivery.Effect) :
    NoticeFrame st (st.emit f) := rfl

theorem NoticeFrame.emitAwaited (st : Delivery.St) (f : Delivery.Effect) :
    NoticeFrame st (st.emitAwaited f).1 := rfl

theorem NoticeFrame.onSession (st : Delivery.St) (agent : String) (f : Delivery.Session → Delivery.Session) :
    NoticeFrame st (st.onSession agent f) := rfl

theorem NoticeFrame.onTask (st : Delivery.St) (seq : Int64) (f : Delivery.Task → Delivery.Task) :
    NoticeFrame st (st.onTask seq f) := rfl

theorem NoticeFrame.dropWithdrawn (st : Delivery.St) (seq : Int64) :
    NoticeFrame st (st.dropWithdrawn seq).1 := by
  unfold Delivery.St.dropWithdrawn
  repeat' (first | dsimp only | split)
  all_goals rfl

theorem NoticeFrame.chargePrompt (st : Delivery.St) (agent : String) :
    NoticeFrame st (st.chargePrompt agent) := by
  unfold Delivery.St.chargePrompt
  repeat' (first | dsimp only | split)
  all_goals rfl

theorem NoticeFrame.expireOne (st : Delivery.St) (d : Delivery.Due) :
    NoticeFrame st (st.expireOne d) := by
  unfold Delivery.St.expireOne
  repeat' (first | dsimp only | split)
  all_goals first
    | rfl
    | exact NoticeFrame.dropWithdrawn _ _
    | (apply NoticeFrame.trans (NoticeFrame.onTask _ _ _)
       apply NoticeFrame.trans (NoticeFrame.dropWithdrawn _ _)
       exact NoticeFrame.chargePrompt _ _)

theorem NoticeFrame.voidPublishing (st : Delivery.St) (i : Nat) (n : Delivery.Notice) :
    NoticeFrame st (st.voidPublishing i n).1 := by
  unfold Delivery.St.voidPublishing
  dsimp only
  repeat' split
  all_goals first
    | exact NoticeFrame.refl _
    | exact NoticeFrame.cancel _ _
    | (apply NoticeFrame.trans (NoticeFrame.cancel _ _)
       apply NoticeFrame.onNoticeIdx
       intro
       rfl)

theorem NoticeFrame.noticeRoute (st : Delivery.St) (i : Nat) (n : Delivery.Notice) :
    NoticeFrame st (st.noticeRoute i n).1 := by
  unfold Delivery.St.noticeRoute
  dsimp only
  repeat' split
  all_goals first
    | exact NoticeFrame.refl _
    | (apply NoticeFrame.trans (NoticeFrame.unneed _ _)
       apply NoticeFrame.onNoticeIdx
       intro
       rfl)

theorem NoticeFrame.noticeVoid (st : Delivery.St) (i : Nat) :
    NoticeFrame st (st.noticeVoid i).1 := by
  unfold Delivery.St.noticeVoid
  dsimp only
  repeat' split
  all_goals first
    | exact NoticeFrame.refl _
    | exact NoticeFrame.voidPublishing _ _ _
    | (apply NoticeFrame.onNoticeIdx; intro; rfl)

theorem NoticeFrame.noticeSend (st : Delivery.St) (i : Nat) :
    NoticeFrame st (st.noticeSend i).1 := by
  unfold Delivery.St.noticeSend
  dsimp only
  repeat' split
  all_goals first
    | exact NoticeFrame.refl _
    | (apply NoticeFrame.trans (NoticeFrame.emitAwaited _ _)
       apply NoticeFrame.onNoticeIdx
       intro
       rfl)
    | (apply NoticeFrame.trans (NoticeFrame.onSession _ _ _)
       exact NoticeFrame.emit _ _)

theorem NoticeFrame.dispatchNotice (st : Delivery.St) (i : Nat) :
    NoticeFrame st (st.dispatchNotice i).1 := by
  unfold Delivery.St.dispatchNotice
  dsimp only
  split
  · exact NoticeFrame.refl _
  · exact (NoticeFrame.noticeRoute _ _ _).trans
      ((NoticeFrame.noticeVoid _ _).trans (NoticeFrame.noticeSend _ _))

theorem NoticeFrame.ask (st : Delivery.St) (agent : String) : NoticeFrame st (st.ask agent).1 := by
  unfold Delivery.St.ask
  dsimp only
  split <;> rfl

theorem NoticeFrame.openDeliver (st : Delivery.St) (agent id : String) :
    NoticeFrame st (st.openDeliver agent id) := by
  unfold Delivery.St.openDeliver
  dsimp only
  repeat' split <;> rfl

theorem NoticeFrame.relaunchRecord (st : Delivery.St) (agent : String) :
    NoticeFrame st (st.relaunchRecord agent).1 := by
  unfold Delivery.St.relaunchRecord
  dsimp only
  repeat' split
  all_goals first | rfl | exact NoticeFrame.openDeliver _ _ _

theorem NoticeFrame.send (st : Delivery.St) (agent : String) : NoticeFrame st (st.send agent).1 := by
  unfold Delivery.St.send
  repeat' (first | dsimp only | split)
  all_goals rfl

theorem NoticeFrame.foldSt {α : Type} (f : Delivery.St → α → Delivery.St)
    (hf : ∀ st x, NoticeFrame st (f st x)) :
    ∀ (xs : List α) (st : Delivery.St), NoticeFrame st (xs.foldl f st)
  | [], st => NoticeFrame.refl st
  | x :: xs, st => by
    rw [List.foldl_cons]
    exact (hf st x).trans (NoticeFrame.foldSt f hf xs (f st x))

theorem NoticeFrame.expire (st : Delivery.St) : NoticeFrame st st.expire := by
  unfold Delivery.St.expire
  exact NoticeFrame.foldSt Delivery.St.expireOne NoticeFrame.expireOne _ _

theorem NoticeFrame.tellWork (st : Delivery.St) : NoticeFrame st st.tellWork := by
  unfold Delivery.St.tellWork
  apply NoticeFrame.foldSt
  intro s agent
  dsimp only
  split
  · exact NoticeFrame.refl _
  · exact (NoticeFrame.emit _ _).trans (NoticeFrame.onSession _ _ _)

theorem NoticeFrame.updateAlarm (st : Delivery.St) : NoticeFrame st st.updateAlarm := by
  unfold Delivery.St.updateAlarm
  repeat' (first | dsimp only | split)
  all_goals rfl

theorem NoticeFrame.foldPair {α : Type} (f : Delivery.St × Bool → α → Delivery.St × Bool)
    (hf : ∀ p x, NoticeFrame p.1 (f p x).1) :
    ∀ (xs : List α) (p : Delivery.St × Bool), NoticeFrame p.1 ((xs.foldl f p).1)
  | [], p => NoticeFrame.refl p.1
  | x :: xs, p => by
    rw [List.foldl_cons]
    exact (hf p x).trans (NoticeFrame.foldPair f hf xs (f p x))

theorem NoticeFrame.roundSessions (st : Delivery.St) (changed : Bool) :
    NoticeFrame st (st.roundSessions changed).1 := by
  unfold Delivery.St.roundSessions
  apply NoticeFrame.foldPair
  intro p agent
  rcases p with ⟨s, c⟩
  dsimp only
  exact (NoticeFrame.ask s agent).trans
    ((NoticeFrame.relaunchRecord _ agent).trans (NoticeFrame.send _ agent))

theorem NoticeFrame.roundNotices (st : Delivery.St) (changed : Bool) :
    NoticeFrame st (st.roundNotices changed).1 := by
  unfold Delivery.St.roundNotices
  apply NoticeFrame.foldPair
  intro p i
  rcases p with ⟨s, c⟩
  exact NoticeFrame.dispatchNotice s i

theorem NoticeFrame.round (st : Delivery.St) : NoticeFrame st st.round.1 := by
  unfold Delivery.St.round
  exact (NoticeFrame.roundSessions _ _).trans (NoticeFrame.roundNotices _ _)

theorem NoticeFrame.dispatchN : ∀ n st, NoticeFrame st (Delivery.dispatchN n st)
  | 0, st => NoticeFrame.refl st
  | n + 1, st => by
    unfold Delivery.dispatchN
    dsimp only
    split
    · exact (NoticeFrame.round st).trans (NoticeFrame.dispatchN n _)
    · exact NoticeFrame.round st

theorem NoticeFrame.dispatch (st : Delivery.St) : NoticeFrame st st.dispatch :=
  NoticeFrame.dispatchN _ _

section
attribute [local irreducible] Delivery.St.expire Delivery.St.apply Delivery.St.dispatch
  Delivery.St.tellWork Delivery.St.updateAlarm

theorem NoticeFrame.step (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (happly : ∀ st, NoticeFrame st (st.apply e)) :
    (Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey := by
  let initial : Delivery.St := ⟨dl, { s with now := max s.now e.«at» }, []⟩
  change NoticeFrame initial (((initial.expire.apply e).dispatch.tellWork).updateAlarm)
  exact (NoticeFrame.expire initial).trans
    ((happly initial.expire).trans
      ((NoticeFrame.dispatch _).trans ((NoticeFrame.tellWork _).trans (NoticeFrame.updateAlarm _))))
end

theorem NoticeFrame.up (st : Delivery.St) (ev : Delivery.Up) : NoticeFrame st (st.up ev) := by
  unfold Delivery.St.up Delivery.St.ensureSession
  repeat' (first | dsimp only | split)
  all_goals rfl

theorem NoticeFrame.published (st : Delivery.St) (ev : Delivery.Published) :
    NoticeFrame st (st.published ev) := by
  unfold Delivery.St.published Delivery.St.takePending
  repeat' (first | dsimp only | split)
  all_goals first
    | rfl
    | (apply NoticeFrame.onNotice; intro; rfl)

theorem NoticeFrame.applyTick (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventTick) : NoticeFrame st (st.apply e) := by
  have h : st.apply e = st := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventTick]
  rw [h]
  exact NoticeFrame.refl _

theorem NoticeFrame.applyUp (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventUp) : NoticeFrame st (st.apply e) := by
  have h : st.apply e = st.up e.up := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventUp]
  rw [h]
  exact NoticeFrame.up _ _

theorem NoticeFrame.applyPublished (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventPublished) : NoticeFrame st (st.apply e) := by
  have h : st.apply e = st.published e.published := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventPublished]
  rw [h]
  exact NoticeFrame.published _ _


theorem NoticeFrame.ensureSession (st : Delivery.St) (agent : String) :
    NoticeFrame st (st.ensureSession agent) := by
  unfold Delivery.St.ensureSession
  split <;> rfl

theorem NoticeFrame.endOwed (st : Delivery.St) (p : Delivery.Owed → Bool)
    (mk : Delivery.Owed → Delivery.Effect) : NoticeFrame st (st.endOwed p mk) := by
  unfold Delivery.St.endOwed
  dsimp only
  have h := NoticeFrame.foldSt (fun st o => if p o then st.emit (mk o) else st)
    (by
      intro s o
      split
      · exact NoticeFrame.emit _ _
      · exact NoticeFrame.refl _) st.s.owed st
  exact h

theorem NoticeFrame.mootAgent (st : Delivery.St) (agent by_ : String) :
    NoticeFrame st (st.mootAgent agent by_) := by
  unfold Delivery.St.mootAgent
  exact NoticeFrame.endOwed _ _ _

theorem NoticeFrame.facts (st : Delivery.St) (ev : Delivery.AgentFacts) :
    NoticeFrame st (st.facts ev) := by
  unfold Delivery.St.facts
  dsimp only
  apply NoticeFrame.trans (NoticeFrame.ensureSession _ _)
  apply NoticeFrame.trans (NoticeFrame.onSession _ _ _)
  split
  · exact NoticeFrame.mootAgent _ _ _
  · split
    · apply NoticeFrame.foldSt
      intro s seq
      repeat' (first | dsimp only | split)
      all_goals first | exact NoticeFrame.refl _ | exact NoticeFrame.openDeliver _ _ _
    · exact NoticeFrame.refl _

theorem NoticeFrame.applyFacts (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventFacts) : NoticeFrame st (st.apply e) := by
  have h : st.apply e = st.facts e.facts := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventFacts]
  rw [h]
  exact NoticeFrame.facts _ _

theorem NoticeFrame.restart (st : Delivery.St) : NoticeFrame st st.restart := rfl

theorem NoticeFrame.applyRestart (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventRestart) : NoticeFrame st (st.apply e) := by
  have h : st.apply e = st.restart := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventRestart]
  rw [h]
  exact NoticeFrame.restart _

theorem NoticeFrame.requeued (st : Delivery.St) (seq : Int64) : NoticeFrame st (st.requeued seq) := by
  unfold Delivery.St.requeued
  repeat' (first | dsimp only | split)
  all_goals first | exact NoticeFrame.refl _ | exact NoticeFrame.openDeliver _ _ _

theorem NoticeFrame.requeueOrDrop (st : Delivery.St) (seq : Int64) :
    NoticeFrame st (st.requeueOrDrop seq) := by
  unfold Delivery.St.requeueOrDrop
  dsimp only
  apply NoticeFrame.trans (NoticeFrame.dropWithdrawn _ _)
  split
  · exact NoticeFrame.refl _
  · exact NoticeFrame.requeued _ _

theorem NoticeFrame.downNotices (st : Delivery.St) (agent : String) (launch : Int64) :
    NoticeFrame st (st.downNotices agent launch) := by
  unfold Delivery.St.downNotices
  apply NoticeFrame.foldSt
  intro s id
  repeat' (first | dsimp only | split)
  all_goals first
    | exact NoticeFrame.refl _
    | exact NoticeFrame.cancel _ _
    | (apply NoticeFrame.onNotice; intro; rfl)
    | (apply NoticeFrame.trans (NoticeFrame.cancel _ _)
       apply NoticeFrame.onNotice
       intro
       rfl)

def downTask (ev : Delivery.Down) (st : Delivery.St) (seq : Int64) : Delivery.St :=
  match st.taskBySeq seq with
  | none => st
  | some u =>
    if u.agent != ev.agent then st else
    if u.phase == Delivery.TaskQueued then
      if u.inv.id != 0 && u.inv.launch == ev.launch then st.onTask seq Delivery.closeInvocation else st
    else
      let st := if u.phase == Delivery.TaskRunning && ev.cut then
        let st := st.onTask seq fun v => { v with interrupted := true }
        st.emit (Delivery.invalidateEffect ⟨u.agent, u.id, u.inv.id⟩)
      else st
      let st := st.onTask seq fun v => { Delivery.closeInvocation v with
        phase := Delivery.TaskQueued, doubt := false, effect := 0 }
      st.requeueOrDrop seq

section
attribute [local irreducible] Delivery.St.requeueOrDrop Delivery.St.onTask Delivery.St.emit

theorem NoticeFrame.downTask (ev : Delivery.Down) (st : Delivery.St) (seq : Int64) :
    NoticeFrame st (downTask ev st seq) := by
  unfold Daemon.downTask
  repeat' (first
    | exact NoticeFrame.refl _
    | exact NoticeFrame.onTask _ _ _
    | refine NoticeFrame.trans ?_ (NoticeFrame.requeueOrDrop _ _)
    | refine NoticeFrame.trans ?_ (NoticeFrame.onTask _ _ _)
    | refine NoticeFrame.trans ?_ (NoticeFrame.emit _ _)
    | dsimp only
    | split)
end

theorem NoticeFrame.down (st : Delivery.St) (ev : Delivery.Down) : NoticeFrame st (st.down ev) := by
  unfold Delivery.St.down
  dsimp only
  split
  · exact NoticeFrame.refl _
  · rename_i x hx
    let before := if x.launch == ev.launch then
      st.onSession ev.agent fun y => { y with
        up := false, activity := Delivery.ActivityUnknown, turnBy := "" }
      else st
    let after := (before.s.tasks.map (·.seq)).foldl (Daemon.downTask ev) before
    let finish := if ev.cause != "" then
      after.onSession ev.agent fun y => { y with endToTell := ev.cause, endOOM := ev.oom }
      else after
    have hbefore : NoticeFrame st before := by
      dsimp only [before]
      split
      · exact NoticeFrame.onSession _ _ _
      · exact NoticeFrame.refl _
    have hafter : NoticeFrame before after :=
      NoticeFrame.foldSt (Daemon.downTask ev) (fun st seq => NoticeFrame.downTask ev st seq) _ _
    have hfinish : NoticeFrame after finish := by
      dsimp only [finish]
      split
      · exact NoticeFrame.onSession _ _ _
      · exact NoticeFrame.refl _
    change NoticeFrame st (finish.downNotices ev.agent ev.launch)
    exact hbefore.trans (hafter.trans (hfinish.trans (NoticeFrame.downNotices _ _ _)))

theorem NoticeFrame.applyDown (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventDown) : NoticeFrame st (st.apply e) := by
  have h : st.apply e = st.down e.down := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventDown]
  rw [h]
  exact NoticeFrame.down _ _

theorem down_notice_frame (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventDown) :
    (Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey :=
  NoticeFrame.step dl s e (fun st => NoticeFrame.applyDown st e hk)

theorem tick_notice_frame (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventTick) :
    (Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey :=
  NoticeFrame.step dl s e (fun st => NoticeFrame.applyTick st e hk)

theorem up_notice_frame (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventUp) :
    (Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey :=
  NoticeFrame.step dl s e (fun st => NoticeFrame.applyUp st e hk)

theorem facts_notice_frame (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventFacts) :
    (Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey :=
  NoticeFrame.step dl s e (fun st => NoticeFrame.applyFacts st e hk)

theorem published_notice_frame (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventPublished) :
    (Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey :=
  NoticeFrame.step dl s e (fun st => NoticeFrame.applyPublished st e hk)

theorem restart_notice_frame (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventRestart) :
    (Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey :=
  NoticeFrame.step dl s e (fun st => NoticeFrame.applyRestart st e hk)

def carriedEffects (fs : List Delivery.Effect) : List Delivery.Effect :=
  fs.filter (fun f => f.kind == Delivery.EffectNoticeCarried)

def EffectFrame (a b : Delivery.St) : Prop := carriedEffects b.effects = carriedEffects a.effects

theorem EffectFrame.refl (st : Delivery.St) : EffectFrame st st := rfl

theorem EffectFrame.trans {a b c : Delivery.St} (hab : EffectFrame a b) (hbc : EffectFrame b c) :
    EffectFrame a c := Eq.trans hbc hab

theorem EffectFrame.emit (st : Delivery.St) (f : Delivery.Effect)
    (hk : f.kind ≠ Delivery.EffectNoticeCarried) : EffectFrame st (st.emit f) := by
  simp [EffectFrame, carriedEffects, Delivery.St.emit, Delivery.St.emitId, Delivery.St.setState,
    List.filter_append, hk]

theorem EffectFrame.emitAwaited (st : Delivery.St) (f : Delivery.Effect)
    (hk : f.kind ≠ Delivery.EffectNoticeCarried) : EffectFrame st (st.emitAwaited f).1 := by
  simp [EffectFrame, carriedEffects, Delivery.St.emitAwaited, Delivery.St.emitId, List.filter_append, hk,
    Delivery.St.setPending, Delivery.St.setState]

theorem EffectFrame.onNotice (st : Delivery.St) (id : String) (f : Delivery.Notice → Delivery.Notice) :
    EffectFrame st (st.onNotice id f) := rfl

theorem EffectFrame.onNoticeIdx (st : Delivery.St) (i : Nat) (f : Delivery.Notice → Delivery.Notice) :
    EffectFrame st (st.onNoticeIdx i f) := rfl

theorem EffectFrame.onSession (st : Delivery.St) (agent : String) (f : Delivery.Session → Delivery.Session) :
    EffectFrame st (st.onSession agent f) := rfl

theorem EffectFrame.onTask (st : Delivery.St) (seq : Int64) (f : Delivery.Task → Delivery.Task) :
    EffectFrame st (st.onTask seq f) := rfl

theorem EffectFrame.foldSt {α : Type} (f : Delivery.St → α → Delivery.St)
    (hf : ∀ st x, EffectFrame st (f st x)) :
    ∀ (xs : List α) (st : Delivery.St), EffectFrame st (xs.foldl f st)
  | [], st => EffectFrame.refl st
  | x :: xs, st => by
    rw [List.foldl_cons]
    exact (hf st x).trans (EffectFrame.foldSt f hf xs (f st x))

macro "carry_kind" : tactic => `(tactic|
  first
  | (change ("no_need" : String) ≠ "notice_carried"; decide)
  | (change ("fail" : String) ≠ "notice_carried"; decide)
  | (change ("replace" : String) ≠ "notice_carried"; decide)
  | (change ("open" : String) ≠ "notice_carried"; decide)
  | (change ("publish" : String) ≠ "notice_carried"; decide)
  | (change ("need" : String) ≠ "notice_carried"; decide)
  | (change ("ask_state" : String) ≠ "notice_carried"; decide)
  | (change ("render" : String) ≠ "notice_carried"; decide)
  | (change ("prepare" : String) ≠ "notice_carried"; decide)
  | (change ("prompt" : String) ≠ "notice_carried"; decide)
  | (change ("work" : String) ≠ "notice_carried"; decide)
  | (change ("alarm" : String) ≠ "notice_carried"; decide)
  | (change ("invalidate_work" : String) ≠ "notice_carried"; decide)
  | (change ("moot" : String) ≠ "notice_carried"; decide))

theorem EffectFrame.cancel (st : Delivery.St) (id : Core.EffectID) :
    EffectFrame st (st.cancel id).1 := by
  unfold Delivery.St.cancel
  split
  · exact EffectFrame.refl _
  · split <;> rfl

theorem EffectFrame.dropWithdrawn (st : Delivery.St) (seq : Int64) :
    EffectFrame st (st.dropWithdrawn seq).1 := by
  unfold Delivery.St.dropWithdrawn
  repeat' (first | dsimp only | split)
  all_goals rfl

theorem EffectFrame.unneed (st : Delivery.St) (n : Delivery.Notice) :
    EffectFrame st (st.unneed n) := by
  unfold Delivery.St.unneed
  split
  · exact EffectFrame.refl _
  · apply EffectFrame.trans (EffectFrame.onSession _ _ _)
    apply EffectFrame.emit
    carry_kind

theorem EffectFrame.chargePrompt (st : Delivery.St) (agent : String) :
    EffectFrame st (st.chargePrompt agent) := by
  unfold Delivery.St.chargePrompt
  repeat' (first | dsimp only | split)
  all_goals first
    | rfl
    | (apply EffectFrame.emit; carry_kind)
    | (apply EffectFrame.trans (EffectFrame.onSession _ _ _); apply EffectFrame.emit; carry_kind)

theorem EffectFrame.openDeliver (st : Delivery.St) (agent id : String) :
    EffectFrame st (st.openDeliver agent id) := by
  unfold Delivery.St.openDeliver
  repeat' (first | dsimp only | split)
  all_goals first
    | rfl
    | (apply EffectFrame.emit; carry_kind)

theorem EffectFrame.voidPublishing (st : Delivery.St) (i : Nat) (n : Delivery.Notice) :
    EffectFrame st (st.voidPublishing i n).1 := by
  unfold Delivery.St.voidPublishing
  repeat' (first | dsimp only | split)
  all_goals first
    | exact EffectFrame.refl _
    | exact EffectFrame.cancel _ _
    | (apply EffectFrame.trans (EffectFrame.cancel _ _); exact EffectFrame.onNoticeIdx _ _ _)

theorem EffectFrame.noticeRoute (st : Delivery.St) (i : Nat) (n : Delivery.Notice) :
    EffectFrame st (st.noticeRoute i n).1 := by
  unfold Delivery.St.noticeRoute
  repeat' (first | dsimp only | split)
  all_goals first
    | exact EffectFrame.refl _
    | (apply EffectFrame.trans (EffectFrame.unneed _ _); exact EffectFrame.onNoticeIdx _ _ _)

theorem EffectFrame.noticeVoid (st : Delivery.St) (i : Nat) :
    EffectFrame st (st.noticeVoid i).1 := by
  unfold Delivery.St.noticeVoid
  repeat' (first | dsimp only | split)
  all_goals first
    | exact EffectFrame.refl _
    | exact EffectFrame.voidPublishing _ _ _
    | exact EffectFrame.onNoticeIdx _ _ _

theorem EffectFrame.noticeSend (st : Delivery.St) (i : Nat) :
    EffectFrame st (st.noticeSend i).1 := by
  unfold Delivery.St.noticeSend
  repeat' (first | dsimp only | split)
  all_goals first
    | exact EffectFrame.refl _
    | (refine EffectFrame.trans ?_ (EffectFrame.onNoticeIdx _ _ _)
       apply EffectFrame.emitAwaited
       carry_kind)
    | (apply EffectFrame.trans (EffectFrame.onSession _ _ _); apply EffectFrame.emit; carry_kind)

theorem EffectFrame.dispatchNotice (st : Delivery.St) (i : Nat) :
    EffectFrame st (st.dispatchNotice i).1 := by
  unfold Delivery.St.dispatchNotice
  dsimp only
  split
  · exact EffectFrame.refl _
  · exact (EffectFrame.noticeRoute _ _ _).trans
      ((EffectFrame.noticeVoid _ _).trans (EffectFrame.noticeSend _ _))

theorem EffectFrame.setTasks (st : Delivery.St) (tasks : List Delivery.Task) :
    EffectFrame st (st.setTasks tasks) := rfl

theorem EffectFrame.ask (st : Delivery.St) (agent : String) : EffectFrame st (st.ask agent).1 := by
  unfold Delivery.St.ask
  repeat' (first | dsimp only | split)
  all_goals first
    | exact EffectFrame.refl _
    | (refine EffectFrame.trans ?_ (EffectFrame.onSession _ _ _); apply EffectFrame.emitAwaited; carry_kind)

theorem EffectFrame.relaunchRecord (st : Delivery.St) (agent : String) :
    EffectFrame st (st.relaunchRecord agent).1 := by
  unfold Delivery.St.relaunchRecord
  repeat' (first | dsimp only | split)
  all_goals first | rfl | exact EffectFrame.openDeliver _ _ _

section
attribute [local irreducible] Delivery.St.emitAwaited Delivery.St.setTasks
theorem EffectFrame.send (st : Delivery.St) (agent : String) : EffectFrame st (st.send agent).1 := by
  unfold Delivery.St.send
  repeat' (first
    | exact EffectFrame.refl _
    | refine EffectFrame.trans ?_ (EffectFrame.setTasks _ _)
    | (apply EffectFrame.emitAwaited; carry_kind)
    | dsimp only
    | split)
end

theorem EffectFrame.foldPair {α : Type} (f : Delivery.St × Bool → α → Delivery.St × Bool)
    (hf : ∀ p x, EffectFrame p.1 (f p x).1) :
    ∀ (xs : List α) (p : Delivery.St × Bool), EffectFrame p.1 ((xs.foldl f p).1)
  | [], p => EffectFrame.refl p.1
  | x :: xs, p => by
    rw [List.foldl_cons]
    exact (hf p x).trans (EffectFrame.foldPair f hf xs (f p x))

theorem EffectFrame.roundSessions (st : Delivery.St) (changed : Bool) :
    EffectFrame st (st.roundSessions changed).1 := by
  unfold Delivery.St.roundSessions
  apply EffectFrame.foldPair
  intro p agent
  rcases p with ⟨s, c⟩
  dsimp only
  exact (EffectFrame.ask s agent).trans
    ((EffectFrame.relaunchRecord _ agent).trans (EffectFrame.send _ agent))

theorem EffectFrame.roundNotices (st : Delivery.St) (changed : Bool) :
    EffectFrame st (st.roundNotices changed).1 := by
  unfold Delivery.St.roundNotices
  apply EffectFrame.foldPair
  intro p i
  rcases p with ⟨s, c⟩
  exact EffectFrame.dispatchNotice s i

theorem EffectFrame.round (st : Delivery.St) : EffectFrame st st.round.1 := by
  unfold Delivery.St.round
  exact (EffectFrame.roundSessions _ _).trans (EffectFrame.roundNotices _ _)

theorem EffectFrame.dispatchN : ∀ n st, EffectFrame st (Delivery.dispatchN n st)
  | 0, st => EffectFrame.refl st
  | n + 1, st => by
    unfold Delivery.dispatchN
    dsimp only
    split
    · exact (EffectFrame.round st).trans (EffectFrame.dispatchN n _)
    · exact EffectFrame.round st

theorem EffectFrame.dispatch (st : Delivery.St) : EffectFrame st st.dispatch :=
  EffectFrame.dispatchN _ _

theorem EffectFrame.expireOne (st : Delivery.St) (d : Delivery.Due) :
    EffectFrame st (st.expireOne d) := by
  unfold Delivery.St.expireOne
  repeat' (first | dsimp only | split)
  all_goals first
    | rfl
    | exact EffectFrame.dropWithdrawn _ _
    | (apply EffectFrame.emit; carry_kind)
    | (apply EffectFrame.trans (EffectFrame.onSession _ _ _); apply EffectFrame.emit; carry_kind)
    | (apply EffectFrame.trans (EffectFrame.onTask _ _ _)
       apply EffectFrame.trans (EffectFrame.dropWithdrawn _ _)
       exact EffectFrame.chargePrompt _ _)

theorem EffectFrame.expire (st : Delivery.St) : EffectFrame st st.expire := by
  unfold Delivery.St.expire
  exact EffectFrame.foldSt Delivery.St.expireOne EffectFrame.expireOne _ _

theorem EffectFrame.tellWork (st : Delivery.St) : EffectFrame st st.tellWork := by
  unfold Delivery.St.tellWork
  apply EffectFrame.foldSt
  intro s agent
  dsimp only
  split
  · exact EffectFrame.refl _
  · refine EffectFrame.trans ?_ (EffectFrame.onSession _ _ _)
    apply EffectFrame.emit
    carry_kind

theorem EffectFrame.updateAlarm (st : Delivery.St) : EffectFrame st st.updateAlarm := by
  unfold Delivery.St.updateAlarm
  repeat' (first | dsimp only | split)
  all_goals first
    | rfl
    | (apply EffectFrame.emit; carry_kind)

section
attribute [local irreducible] Delivery.St.expire Delivery.St.apply Delivery.St.dispatch
  Delivery.St.tellWork Delivery.St.updateAlarm

theorem EffectFrame.step (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (happly : ∀ st, EffectFrame st (st.apply e)) :
    carriedEffects (Delivery.step dl s e).2 = [] := by
  let initial : Delivery.St := ⟨dl, { s with now := max s.now e.«at» }, []⟩
  change EffectFrame initial (((initial.expire.apply e).dispatch.tellWork).updateAlarm)
  exact (EffectFrame.expire initial).trans
    ((happly initial.expire).trans
      ((EffectFrame.dispatch _).trans ((EffectFrame.tellWork _).trans (EffectFrame.updateAlarm _))))
end

theorem EffectFrame.ensureSession (st : Delivery.St) (agent : String) :
    EffectFrame st (st.ensureSession agent) := by
  unfold Delivery.St.ensureSession
  split <;> rfl

theorem EffectFrame.endOwed (st : Delivery.St) (p : Delivery.Owed → Bool)
    (mk : Delivery.Owed → Delivery.Effect) (hmk : ∀ o, (mk o).kind ≠ Delivery.EffectNoticeCarried) :
    EffectFrame st (st.endOwed p mk) := by
  unfold Delivery.St.endOwed
  dsimp only
  have h := EffectFrame.foldSt (fun st o => if p o then st.emit (mk o) else st)
    (by
      intro s o
      split
      · exact EffectFrame.emit _ _ (hmk o)
      · exact EffectFrame.refl _) st.s.owed st
  exact h

theorem EffectFrame.mootAgent (st : Delivery.St) (agent by_ : String) :
    EffectFrame st (st.mootAgent agent by_) := by
  unfold Delivery.St.mootAgent
  apply EffectFrame.endOwed
  intro o
  carry_kind

theorem EffectFrame.facts (st : Delivery.St) (ev : Delivery.AgentFacts) :
    EffectFrame st (st.facts ev) := by
  unfold Delivery.St.facts
  dsimp only
  apply EffectFrame.trans (EffectFrame.ensureSession _ _)
  apply EffectFrame.trans (EffectFrame.onSession _ _ _)
  split
  · exact EffectFrame.mootAgent _ _ _
  · split
    · apply EffectFrame.foldSt
      intro s seq
      repeat' (first | dsimp only | split)
      all_goals first | exact EffectFrame.refl _ | exact EffectFrame.openDeliver _ _ _
    · exact EffectFrame.refl _

theorem EffectFrame.up (st : Delivery.St) (ev : Delivery.Up) : EffectFrame st (st.up ev) := by
  unfold Delivery.St.up Delivery.St.ensureSession
  repeat' (first | dsimp only | split)
  all_goals rfl

theorem EffectFrame.published (st : Delivery.St) (ev : Delivery.Published) :
    EffectFrame st (st.published ev) := by
  unfold Delivery.St.published Delivery.St.takePending
  repeat' (first | dsimp only | split)
  all_goals rfl

theorem EffectFrame.restart (st : Delivery.St) : EffectFrame st st.restart := rfl

theorem EffectFrame.applyTick (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventTick) : EffectFrame st (st.apply e) := by
  have h : st.apply e = st := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventTick]
  rw [h]
  exact EffectFrame.refl _

theorem EffectFrame.applyUp (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventUp) : EffectFrame st (st.apply e) := by
  have h : st.apply e = st.up e.up := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventUp]
  rw [h]
  exact EffectFrame.up _ _

theorem EffectFrame.applyFacts (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventFacts) : EffectFrame st (st.apply e) := by
  have h : st.apply e = st.facts e.facts := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventFacts]
  rw [h]
  exact EffectFrame.facts _ _

theorem EffectFrame.applyPublished (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventPublished) : EffectFrame st (st.apply e) := by
  have h : st.apply e = st.published e.published := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventPublished]
  rw [h]
  exact EffectFrame.published _ _

theorem EffectFrame.applyRestart (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventRestart) : EffectFrame st (st.apply e) := by
  have h : st.apply e = st.restart := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventRestart]
  rw [h]
  exact EffectFrame.restart _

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
    obtain ⟨b, hbm, hbind⟩ := hinv.2.2.1 m hm
    exact ⟨b, by rw [hb]; exact hbm, stopBinding_of_key heq hbind⟩
  · rw [show BindingsShaped t = BindingsShaped s by simp [BindingsShaped, hb]]
    exact hinv.2.2.2.1
  · refine ⟨?_, ?_⟩
    · rw [show BindingTableCorresponds t = BindingTableCorresponds s by
        simp [BindingTableCorresponds, hb, ht]]
      exact hinv.2.2.2.2.1
    · rw [hb]; exact hinv.2.2.2.2.2

theorem carried_quiet_fields (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (f : Delivery.Effect) (hk : f.kind ≠ Delivery.EffectNoticeCarried) :
    (workflowDeliveryCarried l at_ r f).s.workflow = r.s.workflow ∧
      (workflowDeliveryCarried l at_ r f).s.notices = r.s.notices := by
  have hb : (f.kind != Delivery.EffectNoticeCarried) = true := bne_iff_ne.mpr hk
  unfold workflowDeliveryCarried
  dsimp only
  simp only [hb, ↓reduceIte]
  split <;> exact ⟨rfl, rfl⟩

theorem quiet_fold (l : Limits) (at_ : Core.Time) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting),
      (∀ f ∈ fs, f.kind ≠ Delivery.EffectNoticeCarried) →
      (fs.foldl (workflowDeliveryCarried l at_) r).s.workflow = r.s.workflow ∧
      (fs.foldl (workflowDeliveryCarried l at_) r).s.notices = r.s.notices
  | [], _, _ => ⟨rfl, rfl⟩
  | f :: fs, r, h => by
    rw [List.foldl_cons]
    have h1 := carried_quiet_fields l at_ r f (h f (List.mem_cons_self ..))
    have h2 := quiet_fold l at_ fs (workflowDeliveryCarried l at_ r f)
      (fun f hf => h f (List.mem_cons_of_mem _ hf))
    exact ⟨h2.1.trans h1.1, h2.2.trans h1.2⟩

theorem deliver_quiet_fields (l : Limits) (dl : Delivery.Limits) (r : WorkflowDeliveryRouting)
    (e : Delivery.Event) (hq : carriedEffects (Delivery.step dl r.s.delivery e).2 = []) :
    (workflowDeliveryDeliver l dl r e).s.workflow = r.s.workflow ∧
      (workflowDeliveryDeliver l dl r e).s.notices = r.s.notices := by
  have hnone : ∀ f ∈ (Delivery.step dl r.s.delivery e).2, f.kind ≠ Delivery.EffectNoticeCarried := by
    intro f hf hk
    have : f ∈ carriedEffects (Delivery.step dl r.s.delivery e).2 := by
      simp [carriedEffects, hf, hk]
    rw [hq] at this
    simp at this
  unfold workflowDeliveryDeliver
  generalize hs : Delivery.step dl r.s.delivery e = p at *
  rcases p with ⟨s', fs⟩
  dsimp only at *
  exact quiet_fold l e.«at» fs _ hnone

theorem table_delivery (l : Limits) (at_ : Core.Time) (ref : ID) (r : WorkflowDeliveryRouting) :
    (workflowDeliveryTable l at_ ref r).s.delivery = r.s.delivery := by
  unfold workflowDeliveryTable
  generalize stepWorkflow l r.s.workflow (workflowTableEvent (noticeCarriedEvent at_ ref)) = p
  rcases p with ⟨ws, fs⟩
  rfl

theorem carried_delivery (l : Limits) (at_ : Core.Time) (r : WorkflowDeliveryRouting)
    (f : Delivery.Effect) : (workflowDeliveryCarried l at_ r f).s.delivery = r.s.delivery := by
  unfold workflowDeliveryCarried
  dsimp only
  repeat' split
  all_goals first | rfl | exact table_delivery _ _ _ _

theorem fold_delivery (l : Limits) (at_ : Core.Time) :
    ∀ (fs : List Delivery.Effect) (r : WorkflowDeliveryRouting),
      (fs.foldl (workflowDeliveryCarried l at_) r).s.delivery = r.s.delivery
  | [], _ => rfl
  | f :: fs, r => by
    rw [List.foldl_cons, fold_delivery l at_ fs _, carried_delivery]

theorem deliver_delivery (l : Limits) (dl : Delivery.Limits) (r : WorkflowDeliveryRouting)
    (e : Delivery.Event) : (workflowDeliveryDeliver l dl r e).s.delivery =
      (Delivery.step dl r.s.delivery e).1 := by
  unfold workflowDeliveryDeliver
  generalize Delivery.step dl r.s.delivery e = p
  rcases p with ⟨s', fs⟩
  exact fold_delivery l e.«at» fs _

section
attribute [local irreducible] Delivery.step workflowDeliveryDeliver

theorem quiet_delivery_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hi : BindInv s)
    (hn : (Delivery.step dl s.delivery e).1.notices.map noticeKey = s.delivery.notices.map noticeKey)
    (hq : carriedEffects (Delivery.step dl s.delivery e).2 = []) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 := by
  by_cases ha : allowsWorkflowDelivery s e = true
  · have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 =
        (workflowDeliveryDeliver l dl ⟨s, []⟩ e).s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, ha]
    rw [hroute]
    apply bindInv_of_notice_frame s _ hi
    · rw [deliver_delivery]
      exact hn
    · exact (deliver_quiet_fields l dl ⟨s, []⟩ e hq).2
    · rw [(deliver_quiet_fields l dl ⟨s, []⟩ e hq).1]
  · have hfalse : allowsWorkflowDelivery s e = false := Bool.eq_false_iff.mpr ha
    have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 = s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, hfalse]
    rw [hroute]
    exact hi

/-- A delivery step that keeps every notice's key and carries nothing keeps every binding and its
notice. -/
theorem quiet_keeps (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState) (e : Delivery.Event)
    (hn : (Delivery.step dl s.delivery e).1.notices.map noticeKey = s.delivery.notices.map noticeKey)
    (hq : carriedEffects (Delivery.step dl s.delivery e).2 = []) :
    KeepsHeld s (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 := by
  by_cases ha : allowsWorkflowDelivery s e = true
  · have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 =
        (workflowDeliveryDeliver l dl ⟨s, []⟩ e).s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, ha]
    rw [hroute]
    refine ⟨fun b hb => ?_, fun b _ n hm _ => ?_⟩
    · rw [(deliver_quiet_fields l dl ⟨s, []⟩ e hq).2] at hb
      exact hb
    · rw [deliver_delivery]
      change noticeKey n ∈ (Delivery.step dl s.delivery e).1.notices.map noticeKey
      rw [hn]
      exact List.mem_map_of_mem hm
  · have hfalse : allowsWorkflowDelivery s e = false := Bool.eq_false_iff.mpr ha
    have hroute : (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 = s := by
      simp [stepWorkflowDelivery, workflowDeliveryDeliveryEvent, partDelivery, partWorkflow, partTable, hfalse]
    rw [hroute]
    exact KeepsHeld.refl s
end

theorem EffectFrame.requeued (st : Delivery.St) (seq : Int64) : EffectFrame st (st.requeued seq) := by
  unfold Delivery.St.requeued
  repeat' (first | dsimp only | split)
  all_goals first | exact EffectFrame.refl _ | exact EffectFrame.openDeliver _ _ _

theorem EffectFrame.requeueOrDrop (st : Delivery.St) (seq : Int64) :
    EffectFrame st (st.requeueOrDrop seq) := by
  unfold Delivery.St.requeueOrDrop
  dsimp only
  apply EffectFrame.trans (EffectFrame.dropWithdrawn _ _)
  split
  · exact EffectFrame.refl _
  · exact EffectFrame.requeued _ _

theorem EffectFrame.downNotices (st : Delivery.St) (agent : String) (launch : Int64) :
    EffectFrame st (st.downNotices agent launch) := by
  unfold Delivery.St.downNotices
  apply EffectFrame.foldSt
  intro s id
  repeat' (first | dsimp only | split)
  all_goals first
    | exact EffectFrame.refl _
    | exact EffectFrame.cancel _ _
    | exact EffectFrame.onNotice _ _ _
    | (apply EffectFrame.trans (EffectFrame.cancel _ _); exact EffectFrame.onNotice _ _ _)

section
attribute [local irreducible] Delivery.St.requeueOrDrop Delivery.St.onTask Delivery.St.emit

theorem EffectFrame.downTask (ev : Delivery.Down) (st : Delivery.St) (seq : Int64) :
    EffectFrame st (downTask ev st seq) := by
  unfold Daemon.downTask
  repeat' (first
    | exact EffectFrame.refl _
    | exact EffectFrame.onTask _ _ _
    | refine EffectFrame.trans ?_ (EffectFrame.requeueOrDrop _ _)
    | refine EffectFrame.trans ?_ (EffectFrame.onTask _ _ _)
    | (refine EffectFrame.trans ?_ (EffectFrame.emit _ _ ?_); rotate_left; carry_kind)
    | dsimp only
    | split)
end

theorem EffectFrame.down (st : Delivery.St) (ev : Delivery.Down) : EffectFrame st (st.down ev) := by
  unfold Delivery.St.down
  dsimp only
  split
  · exact EffectFrame.refl _
  · rename_i x hx
    let before := if x.launch == ev.launch then
      st.onSession ev.agent fun y => { y with
        up := false, activity := Delivery.ActivityUnknown, turnBy := "" }
      else st
    let after := (before.s.tasks.map (·.seq)).foldl (Daemon.downTask ev) before
    let finish := if ev.cause != "" then
      after.onSession ev.agent fun y => { y with endToTell := ev.cause, endOOM := ev.oom }
      else after
    have hbefore : EffectFrame st before := by
      dsimp only [before]
      split
      · exact EffectFrame.onSession _ _ _
      · exact EffectFrame.refl _
    have hafter : EffectFrame before after :=
      EffectFrame.foldSt (Daemon.downTask ev) (fun st seq => EffectFrame.downTask ev st seq) _ _
    have hfinish : EffectFrame after finish := by
      dsimp only [finish]
      split
      · exact EffectFrame.onSession _ _ _
      · exact EffectFrame.refl _
    change EffectFrame st (finish.downNotices ev.agent ev.launch)
    exact hbefore.trans (hafter.trans (hfinish.trans (EffectFrame.downNotices _ _ _)))

theorem EffectFrame.applyDown (st : Delivery.St) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventDown) : EffectFrame st (st.apply e) := by
  have h : st.apply e = st.down e.down := by
    unfold Delivery.St.apply
    simp +decide [hk, Delivery.EventDown]
  rw [h]
  exact EffectFrame.down _ _

theorem removeFirst_sublist {α : Type} (p : α → Bool) :
    ∀ xs : List α, (Delivery.removeFirst p xs).Sublist xs
  | [] => by simp [Delivery.removeFirst]
  | y :: ys => by
    unfold Delivery.removeFirst
    split
    · exact List.Sublist.cons y (List.Sublist.refl ys)
    · exact (removeFirst_sublist p ys).cons_cons y

theorem removeFirst_drops_key {α : Type} (g : α → String) (N : String) :
    ∀ xs : List α, (xs.map g).Nodup → ∀ x ∈ Delivery.removeFirst (fun y => g y == N) xs, g x ≠ N
  | [], _, x, hx => by simp [Delivery.removeFirst] at hx
  | y :: ys, hn, x, hx => by
    rw [List.map_cons, List.nodup_cons] at hn
    unfold Delivery.removeFirst at hx
    by_cases hy : g y = N
    · simp only [hy, beq_self_eq_true, ↓reduceIte] at hx
      intro hgx
      exact hn.1 (hy ▸ hgx ▸ List.mem_map_of_mem hx)
    · have hb : (g y == N) = false := by simpa using hy
      simp only [hb, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at hx
      rcases hx with rfl | hx
      · exact hy
      · exact removeFirst_drops_key g N ys hn.2 x hx

theorem shown_cases (st : Delivery.St) (ev : Delivery.NoticeShown) :
    st.noticeShown ev = st ∨
      (st.noticeShown ev).s.notices = Delivery.removeFirst (·.id == ev.notice) st.s.notices := by
  unfold Delivery.St.noticeShown
  split
  · exact Or.inl rfl
  · rename_i n hn
    split
    · exact Or.inl rfl
    · right
      have hu : (st.unneed n).s.notices = st.s.notices := by
        unfold Delivery.St.unneed
        split
        · rfl
        · rfl
      have hn' : n.id = ev.notice := by
        have := List.find?_some hn
        simpa using this
      simp only [Delivery.St.removeNotice, Delivery.St.setNotices, Delivery.St.setState, Delivery.St.emit,
        Delivery.St.emitId]
      split <;> simp [Delivery.St.setOwed, Delivery.St.setState, hu, hn']

/-- A show either changes nothing, or removes the shown notice and emits its `notice_carried`
(delivery `notices.go:68-85`, doc.go:79). -/
theorem shown_carry_cases (st : Delivery.St) (ev : Delivery.NoticeShown) :
    st.noticeShown ev = st ∨
      ((st.noticeShown ev).s.notices = Delivery.removeFirst (·.id == ev.notice) st.s.notices ∧
        carriedEffects (st.noticeShown ev).effects ≠ []) := by
  unfold Delivery.St.noticeShown
  split
  · exact Or.inl rfl
  · rename_i n hn
    split
    · exact Or.inl rfl
    · right
      have hu : (st.unneed n).s.notices = st.s.notices := by
        unfold Delivery.St.unneed
        split
        · rfl
        · rfl
      have hn' : n.id = ev.notice := by
        have := List.find?_some hn
        simpa using this
      simp only [Delivery.St.removeNotice, Delivery.St.setNotices, Delivery.St.setState, Delivery.St.emit,
        Delivery.St.emitId]
      split <;> simp [Delivery.St.setOwed, Delivery.St.setState, hu, hn', carriedEffects, List.filter_append,
        Delivery.noticeCarriedEffect, Delivery.effect]

theorem keys_removeFirst (N : String) : ∀ xs : List Delivery.Notice,
    (Delivery.removeFirst (·.id == N) xs).map noticeKey =
      Delivery.removeFirst (·.1 == N) (xs.map noticeKey)
  | [] => rfl
  | y :: ys => by
    simp only [List.map_cons, Delivery.removeFirst]
    by_cases h : y.id = N
    · simp [h, noticeKey]
    · simp [h, noticeKey, keys_removeFirst N ys]

theorem ids_of_keys (l : List Delivery.Notice) : (l.map noticeKey).map Prod.fst = l.map (·.id) := by
  simp [noticeKey, List.map_map, Function.comp_def]

theorem shown_apply (st : Delivery.St) (e : Delivery.Event) (hk : e.kind = Delivery.EventNoticeShown) :
    st.apply e = st.noticeShown e.noticeShown := by
  unfold Delivery.St.apply
  simp +decide [hk, Delivery.EventNoticeShown]

section
attribute [local irreducible] Delivery.St.expire Delivery.St.apply Delivery.St.dispatch
  Delivery.St.tellWork Delivery.St.updateAlarm Delivery.St.noticeShown

/-- A `notice_shown` step either keeps every notice and carries nothing, or drops notices only and
leaves no notice with the shown id. -/
theorem shown_step (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventNoticeShown) (hnd : (s.notices.map (·.id)).Nodup) :
    ((Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey ∧
        carriedEffects (Delivery.step dl s e).2 = []) ∨
      (((Delivery.step dl s e).1.notices.map noticeKey).Sublist (s.notices.map noticeKey) ∧
        e.noticeShown.notice ∉ (Delivery.step dl s e).1.notices.map (·.id)) := by
  let initial : Delivery.St := ⟨dl, { s with now := max s.now e.«at» }, []⟩
  let x := initial.expire
  have hx : NoticeFrame initial x := NoticeFrame.expire initial
  have hxe : EffectFrame initial x := EffectFrame.expire initial
  have happ : x.apply e = x.noticeShown e.noticeShown := shown_apply x e hk
  change NoticeFrame initial ((((x.apply e).dispatch).tellWork).updateAlarm) ∧
      EffectFrame initial ((((x.apply e).dispatch).tellWork).updateAlarm) ∨
    ((((((x.apply e).dispatch).tellWork).updateAlarm).s.notices.map noticeKey).Sublist
        (initial.s.notices.map noticeKey) ∧
      e.noticeShown.notice ∉ (((((x.apply e).dispatch).tellWork).updateAlarm).s.notices.map (·.id)))
  rw [happ]
  let y := x.noticeShown e.noticeShown
  have hyz : NoticeFrame y ((y.dispatch.tellWork).updateAlarm) :=
    (NoticeFrame.dispatch _).trans ((NoticeFrame.tellWork _).trans (NoticeFrame.updateAlarm _))
  rcases shown_cases x e.noticeShown with h | h
  · left
    rw [h]
    exact ⟨hx.trans ((NoticeFrame.dispatch _).trans ((NoticeFrame.tellWork _).trans (NoticeFrame.updateAlarm _))),
      hxe.trans ((EffectFrame.dispatch _).trans ((EffectFrame.tellWork _).trans (EffectFrame.updateAlarm _)))⟩
  · right
    have hkeys : ((y.dispatch.tellWork).updateAlarm).s.notices.map noticeKey =
        (Delivery.removeFirst (·.id == e.noticeShown.notice) x.s.notices).map noticeKey := by
      rw [hyz]
      change y.s.notices.map noticeKey = _
      rw [h]
    have hxids : (x.s.notices.map (·.id)).Nodup := by
      rw [← ids_of_keys, hx, ids_of_keys]
      exact hnd
    refine ⟨?_, ?_⟩
    · rw [hkeys, ← hx]
      exact (removeFirst_sublist _ x.s.notices).map noticeKey
    · rw [← ids_of_keys, hkeys, ids_of_keys]
      intro hm
      obtain ⟨z, hz, hzid⟩ := List.mem_map.1 hm
      exact removeFirst_drops_key (·.id) e.noticeShown.notice x.s.notices hxids z hz hzid

/-- A `notice_shown` step either keeps every notice's key and carries nothing, or removes the shown
notice's key only and carries. -/
theorem shown_step_carry (dl : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event)
    (hk : e.kind = Delivery.EventNoticeShown) :
    ((Delivery.step dl s e).1.notices.map noticeKey = s.notices.map noticeKey ∧
        carriedEffects (Delivery.step dl s e).2 = []) ∨
      ((Delivery.step dl s e).1.notices.map noticeKey =
          Delivery.removeFirst (·.1 == e.noticeShown.notice) (s.notices.map noticeKey) ∧
        carriedEffects (Delivery.step dl s e).2 ≠ []) := by
  let initial : Delivery.St := ⟨dl, { s with now := max s.now e.«at» }, []⟩
  let x := initial.expire
  have hx : NoticeFrame initial x := NoticeFrame.expire initial
  have hxe : EffectFrame initial x := EffectFrame.expire initial
  have happ : x.apply e = x.noticeShown e.noticeShown := shown_apply x e hk
  change NoticeFrame initial ((((x.apply e).dispatch).tellWork).updateAlarm) ∧
      EffectFrame initial ((((x.apply e).dispatch).tellWork).updateAlarm) ∨
    ((((((x.apply e).dispatch).tellWork).updateAlarm).s.notices.map noticeKey =
        Delivery.removeFirst (·.1 == e.noticeShown.notice) (initial.s.notices.map noticeKey)) ∧
      carriedEffects ((((x.apply e).dispatch).tellWork).updateAlarm).effects ≠ [])
  rw [happ]
  let y := x.noticeShown e.noticeShown
  have hyz : NoticeFrame y ((y.dispatch.tellWork).updateAlarm) :=
    (NoticeFrame.dispatch _).trans ((NoticeFrame.tellWork _).trans (NoticeFrame.updateAlarm _))
  have hyze : EffectFrame y ((y.dispatch.tellWork).updateAlarm) :=
    (EffectFrame.dispatch _).trans ((EffectFrame.tellWork _).trans (EffectFrame.updateAlarm _))
  rcases shown_carry_cases x e.noticeShown with h | ⟨h, hc⟩
  · left
    rw [h]
    exact ⟨hx.trans ((NoticeFrame.dispatch _).trans ((NoticeFrame.tellWork _).trans (NoticeFrame.updateAlarm _))),
      hxe.trans ((EffectFrame.dispatch _).trans ((EffectFrame.tellWork _).trans (EffectFrame.updateAlarm _)))⟩
  · right
    refine ⟨?_, ?_⟩
    · rw [hyz]
      change y.s.notices.map noticeKey = _
      rw [h, keys_removeFirst, hx]
    · rw [hyze]
      exact hc
end

section
attribute [local irreducible] Delivery.step stepWorkflowDelivery

theorem tick_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventTick) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 :=
  quiet_delivery_preserves l dl s e hi (tick_notice_frame dl s.delivery e hk)
    (EffectFrame.step dl s.delivery e (fun st => EffectFrame.applyTick st e hk))

theorem up_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventUp) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 :=
  quiet_delivery_preserves l dl s e hi (up_notice_frame dl s.delivery e hk)
    (EffectFrame.step dl s.delivery e (fun st => EffectFrame.applyUp st e hk))

theorem facts_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventFacts) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 :=
  quiet_delivery_preserves l dl s e hi (facts_notice_frame dl s.delivery e hk)
    (EffectFrame.step dl s.delivery e (fun st => EffectFrame.applyFacts st e hk))

theorem published_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventPublished) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 :=
  quiet_delivery_preserves l dl s e hi (published_notice_frame dl s.delivery e hk)
    (EffectFrame.step dl s.delivery e (fun st => EffectFrame.applyPublished st e hk))

theorem restart_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventRestart) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 :=
  quiet_delivery_preserves l dl s e hi (restart_notice_frame dl s.delivery e hk)
    (EffectFrame.step dl s.delivery e (fun st => EffectFrame.applyRestart st e hk))

theorem down_preserves (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : Delivery.Event) (hk : e.kind = Delivery.EventDown) (hi : BindInv s) :
    BindInv (stepWorkflowDelivery l dl s (workflowDeliveryDeliveryEvent e)).1 :=
  quiet_delivery_preserves l dl s e hi (down_notice_frame dl s.delivery e hk)
    (EffectFrame.step dl s.delivery e (fun st => EffectFrame.applyDown st e hk))
end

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
/-- info: 'Daemon.NoticeFrame.cancel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.cancel
/-- info: 'Daemon.NoticeFrame.unneed' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.unneed
/-- info: 'Daemon.NoticeFrame.emit' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.emit
/-- info: 'Daemon.NoticeFrame.emitAwaited' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.emitAwaited
/-- info: 'Daemon.NoticeFrame.onSession' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.onSession
/-- info: 'Daemon.NoticeFrame.onTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.onTask
/-- info: 'Daemon.NoticeFrame.dropWithdrawn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.dropWithdrawn
/-- info: 'Daemon.NoticeFrame.chargePrompt' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.chargePrompt
/-- info: 'Daemon.NoticeFrame.expireOne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.expireOne
/-- info: 'Daemon.NoticeFrame.foldSt' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.foldSt
/-- info: 'Daemon.NoticeFrame.expire' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.expire
/-- info: 'Daemon.NoticeFrame.tellWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.tellWork
/-- info: 'Daemon.NoticeFrame.updateAlarm' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.updateAlarm
/-- info: 'Daemon.NoticeFrame.voidPublishing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.voidPublishing
/-- info: 'Daemon.NoticeFrame.noticeRoute' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoticeFrame.noticeRoute
/-- info: 'Daemon.NoticeFrame.noticeVoid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.noticeVoid
/-- info: 'Daemon.NoticeFrame.noticeSend' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.noticeSend
/-- info: 'Daemon.NoticeFrame.dispatchNotice' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.dispatchNotice
/-- info: 'Daemon.NoticeFrame.ask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.ask
/-- info: 'Daemon.NoticeFrame.openDeliver' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.openDeliver
/-- info: 'Daemon.NoticeFrame.relaunchRecord' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.relaunchRecord
/-- info: 'Daemon.NoticeFrame.send' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.send
/-- info: 'Daemon.NoticeFrame.foldPair' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.foldPair
/-- info: 'Daemon.NoticeFrame.roundSessions' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.roundSessions
/-- info: 'Daemon.NoticeFrame.roundNotices' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.roundNotices
/-- info: 'Daemon.NoticeFrame.round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.round
/-- info: 'Daemon.NoticeFrame.dispatchN' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.dispatchN
/-- info: 'Daemon.NoticeFrame.dispatch' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.dispatch
/-- info: 'Daemon.NoticeFrame.step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.step
/-- info: 'Daemon.NoticeFrame.up' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.up
/-- info: 'Daemon.NoticeFrame.published' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.published
/-- info: 'Daemon.NoticeFrame.applyTick' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.applyTick
/-- info: 'Daemon.NoticeFrame.applyUp' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.applyUp
/-- info: 'Daemon.NoticeFrame.applyPublished' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.applyPublished
/-- info: 'Daemon.NoticeFrame.ensureSession' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.ensureSession
/-- info: 'Daemon.NoticeFrame.endOwed' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.endOwed
/-- info: 'Daemon.NoticeFrame.mootAgent' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoticeFrame.mootAgent
/-- info: 'Daemon.NoticeFrame.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.facts
/-- info: 'Daemon.NoticeFrame.applyFacts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.applyFacts
/-- info: 'Daemon.NoticeFrame.restart' does not depend on any axioms -/
#guard_msgs in #print axioms NoticeFrame.restart
/-- info: 'Daemon.NoticeFrame.applyRestart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.applyRestart
/-- info: 'Daemon.NoticeFrame.requeued' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.requeued
/-- info: 'Daemon.NoticeFrame.requeueOrDrop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.requeueOrDrop
/-- info: 'Daemon.NoticeFrame.downNotices' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.downNotices
/-- info: 'Daemon.NoticeFrame.downTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.downTask
/-- info: 'Daemon.NoticeFrame.down' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.down
/-- info: 'Daemon.NoticeFrame.applyDown' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoticeFrame.applyDown
/-- info: 'Daemon.EffectFrame.refl' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.refl
/-- info: 'Daemon.EffectFrame.trans' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.trans
/-- info: 'Daemon.EffectFrame.emit' depends on axioms: [propext] -/
#guard_msgs in #print axioms EffectFrame.emit
/-- info: 'Daemon.EffectFrame.emitAwaited' depends on axioms: [propext] -/
#guard_msgs in #print axioms EffectFrame.emitAwaited
/-- info: 'Daemon.EffectFrame.onNotice' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.onNotice
/-- info: 'Daemon.EffectFrame.onNoticeIdx' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.onNoticeIdx
/-- info: 'Daemon.EffectFrame.onSession' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.onSession
/-- info: 'Daemon.EffectFrame.onTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.onTask
/-- info: 'Daemon.EffectFrame.foldSt' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.foldSt
/-- info: 'Daemon.EffectFrame.cancel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.cancel
/-- info: 'Daemon.EffectFrame.dropWithdrawn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.dropWithdrawn
/-- info: 'Daemon.EffectFrame.unneed' depends on axioms: [propext] -/
#guard_msgs in #print axioms EffectFrame.unneed
/-- info: 'Daemon.EffectFrame.chargePrompt' depends on axioms: [propext] -/
#guard_msgs in #print axioms EffectFrame.chargePrompt
/-- info: 'Daemon.EffectFrame.openDeliver' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.openDeliver
/-- info: 'Daemon.EffectFrame.voidPublishing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.voidPublishing
/-- info: 'Daemon.EffectFrame.noticeRoute' depends on axioms: [propext] -/
#guard_msgs in #print axioms EffectFrame.noticeRoute
/-- info: 'Daemon.EffectFrame.noticeVoid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.noticeVoid
/-- info: 'Daemon.EffectFrame.noticeSend' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.noticeSend
/-- info: 'Daemon.EffectFrame.dispatchNotice' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.dispatchNotice
/-- info: 'Daemon.EffectFrame.setTasks' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.setTasks
/-- info: 'Daemon.EffectFrame.ask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.ask
/-- info: 'Daemon.EffectFrame.relaunchRecord' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.relaunchRecord
/-- info: 'Daemon.EffectFrame.send' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.send
/-- info: 'Daemon.EffectFrame.foldPair' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.foldPair
/-- info: 'Daemon.EffectFrame.roundSessions' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.roundSessions
/-- info: 'Daemon.EffectFrame.roundNotices' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.roundNotices
/-- info: 'Daemon.EffectFrame.round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.round
/-- info: 'Daemon.EffectFrame.dispatchN' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.dispatchN
/-- info: 'Daemon.EffectFrame.dispatch' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.dispatch
/-- info: 'Daemon.EffectFrame.expireOne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.expireOne
/-- info: 'Daemon.EffectFrame.expire' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.expire
/-- info: 'Daemon.EffectFrame.tellWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.tellWork
/-- info: 'Daemon.EffectFrame.updateAlarm' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.updateAlarm
/-- info: 'Daemon.EffectFrame.ensureSession' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.ensureSession
/-- info: 'Daemon.EffectFrame.endOwed' depends on axioms: [propext] -/
#guard_msgs in #print axioms EffectFrame.endOwed
/-- info: 'Daemon.EffectFrame.mootAgent' depends on axioms: [propext] -/
#guard_msgs in #print axioms EffectFrame.mootAgent
/-- info: 'Daemon.EffectFrame.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.facts
/-- info: 'Daemon.EffectFrame.up' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.up
/-- info: 'Daemon.EffectFrame.published' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.published
/-- info: 'Daemon.EffectFrame.restart' does not depend on any axioms -/
#guard_msgs in #print axioms EffectFrame.restart
/-- info: 'Daemon.EffectFrame.applyTick' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.applyTick
/-- info: 'Daemon.EffectFrame.applyUp' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.applyUp
/-- info: 'Daemon.EffectFrame.applyPublished' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.applyPublished
/-- info: 'Daemon.EffectFrame.applyRestart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.applyRestart
/-- info: 'Daemon.EffectFrame.step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.step
/-- info: 'Daemon.EffectFrame.applyFacts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.applyFacts
/-- info: 'Daemon.down_notice_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms down_notice_frame
/-- info: 'Daemon.tick_notice_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tick_notice_frame
/-- info: 'Daemon.up_notice_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms up_notice_frame
/-- info: 'Daemon.facts_notice_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts_notice_frame
/-- info: 'Daemon.published_notice_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms published_notice_frame
/-- info: 'Daemon.restart_notice_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms restart_notice_frame
/-- info: 'Daemon.bindInv_of_notice_frame' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms bindInv_of_notice_frame
/-- info: 'Daemon.carried_quiet_fields' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carried_quiet_fields
/-- info: 'Daemon.quiet_fold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms quiet_fold
/-- info: 'Daemon.deliver_quiet_fields' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deliver_quiet_fields
/-- info: 'Daemon.table_delivery' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_delivery
/-- info: 'Daemon.carried_delivery' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carried_delivery
/-- info: 'Daemon.fold_delivery' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fold_delivery
/-- info: 'Daemon.deliver_delivery' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deliver_delivery
/-- info: 'Daemon.quiet_delivery_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms quiet_delivery_preserves
/-- info: 'Daemon.tick_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tick_preserves
/-- info: 'Daemon.up_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms up_preserves
/-- info: 'Daemon.facts_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts_preserves
/-- info: 'Daemon.published_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms published_preserves
/-- info: 'Daemon.restart_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms restart_preserves
/-- info: 'Daemon.EffectFrame.requeued' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.requeued
/-- info: 'Daemon.EffectFrame.requeueOrDrop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.requeueOrDrop
/-- info: 'Daemon.EffectFrame.downNotices' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.downNotices
/-- info: 'Daemon.EffectFrame.downTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.downTask
/-- info: 'Daemon.EffectFrame.down' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.down
/-- info: 'Daemon.EffectFrame.applyDown' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EffectFrame.applyDown
/-- info: 'Daemon.down_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms down_preserves
/-- info: 'Daemon.removeFirst_sublist' depends on axioms: [propext] -/
#guard_msgs in #print axioms removeFirst_sublist
/-- info: 'Daemon.removeFirst_drops_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms removeFirst_drops_key
/-- info: 'Daemon.shown_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shown_cases
/-- info: 'Daemon.shown_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shown_step
/-- info: 'Daemon.external_notice_ready_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms external_notice_ready_refused
/-- info: 'Daemon.external_notice_ready_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms external_notice_ready_preserves
/-- info: 'Daemon.noticeKey_eq' depends on axioms: [propext] -/
#guard_msgs in #print axioms noticeKey_eq
/-- info: 'Daemon.stopBinding_of_key' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms stopBinding_of_key
/-- info: 'Daemon.KeepsHeld.refl' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms KeepsHeld.refl
/-- info: 'Daemon.bindingsHeld_of_keeps' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms bindingsHeld_of_keeps
/-- info: 'Daemon.quiet_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms quiet_keeps
/-- info: 'Daemon.shown_carry_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shown_carry_cases
/-- info: 'Daemon.keys_removeFirst' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keys_removeFirst
/-- info: 'Daemon.shown_step_carry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shown_step_carry

end Daemon
