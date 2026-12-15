import Lean
import Cores.Delivery.Frame

/-!
# `Delivery.C5Proofs`: the delivery core's part of contract C5, for the copy

Every function of the copy only appends effects. `Ext (Allowed S e) st st'` says what one appended,
where the step started from `S`: each effect is allowed at the event `e` (an Open of `OpenShape`, a
Close at a work outcome, of an obligation `S` held that the started task carries, a Moot at the
withdrawing event of the work it names, a `notice_carried` of the report `e` naming the notice's
obligation), the Opens among them name the next episodes one after another, and every obligation the
core holds afterwards it held before or opened among them. One lemma for each function of the copy
proves it from the lemmas of the functions it calls; the step's is the theorems' common part.
-/

namespace Delivery

/-- What names an obligation. -/
def oKey (o : Owed) : String × String × Int64 := (o.kind, o.subject, o.episode)

/-- The obligation an Open names. -/
def openKey (x : Effect) : String × String × Int64 := (x.«open».kind, x.«open».subject, x.«open».episode)

/-- The events at which the core opens a notice obligation: a `notice_ready` of a notice that tells
no obligation, opening that notice; or a `prepared` whose refusal the owner is told of. -/
def NoticeOpenAt (e : Event) (o : Core.Open) : Prop :=
  (e.kind = EventNoticeReady ∧ e.noticeReady.telling = false ∧
    o.subject = Core.deliveryNoticeSubject e.noticeReady.to e.noticeReady.notice) ∨
    e.kind = EventPrepared

/-- A deliver Close as started at an event that starts a turn. -/
def CloseKind (e : Event) (c : Core.Close) : Prop :=
  c.kind = KindDeliver ∧ c.outcome = "started" ∧
    (e.kind = EventTurnStarted ∨ e.kind = EventPromptAnswer ∨ e.kind = EventPromptResult)

/-- `x` is an effect the step whose row starts in `S` may emit when it applies `e`: its Closes and
Moots end obligations `S` holds (`[]`: none opened by the row itself). Which task a Close names is
read through the task's number, so it is stated where `S`'s numbers are distinct. -/
def Allowed (S : State) (e : Event) (x : Effect) : Prop :=
  (x.kind = EffectOpen → OpenShape x.«open») ∧
  (x.kind = EffectClose → CloseKind e x.close ∧ ((S.tasks.map (·.seq)).Nodup → CloseAt S e [] x.close)) ∧
  (x.kind = EffectMoot → MootAt S e [] x.moot) ∧
  (x.kind = EffectNoticeCarried → e.kind = EventNoticeShown ∧ x.noticeCarried.notice = e.noticeShown.notice ∧
    x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch ∧
    ∃ n, S.notices.find? (·.id == e.noticeShown.notice) = some n ∧ CarriedNames S n x.noticeCarried) ∧
  (x.kind = EffectOpen → x.«open».kind = KindNotice → NoticeOpenAt e x.«open»)

/-- An effect of none of the four obligation kinds is allowed at every event. -/
theorem allowed_of_kind {S : State} {e : Event} (x : Effect) (k : String) (hk : x.kind = k)
    (hb : k ≠ "open" ∧ k ≠ "close" ∧ k ≠ "moot" ∧ k ≠ "notice_carried") : Allowed S e x := by
  obtain ⟨h1, h2, h3, h4⟩ := hb
  refine ⟨fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_⟩ <;> rw [hk] at h <;> contradiction

theorem consecutive_append :
    ∀ {n m k : Int64} {a b : List Int64}, Consecutive n a m → Consecutive m b k → Consecutive n (a ++ b) k
  | n, m, k, [], b, h1, h2 => by simp only [Consecutive] at h1; subst h1; simpa using h2
  | n, m, k, x :: xs, b, h1, h2 => by
    simp only [Consecutive] at h1
    exact ⟨h1.1, consecutive_append h1.2 h2⟩

theorem opens_append (a b : List Effect) : opens (a ++ b) = opens a ++ opens b := by
  simp [opens, List.filter_append]

/-- An obligation ends by a Close, a Moot, or carriage of its notice. -/
def Ends (x : Effect) (o : Owed) : Prop :=
  (x.kind = EffectClose ∧ (x.close.kind, x.close.subject, x.close.episode) = oKey o) ∨
  (x.kind = EffectMoot ∧ (x.moot.kind, x.moot.subject, x.moot.episode) = oKey o) ∨
  (x.kind = EffectNoticeCarried ∧ o.kind = KindNotice ∧ x.noticeCarried.subject = o.subject ∧
    x.noticeCarried.episode = o.episode)

theorem Ends.of_key {x : Effect} {o o' : Owed} (h : Ends x o) (hk : oKey o = oKey o') : Ends x o' := by
  rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2, h3, h4⟩
  · exact Or.inl ⟨h1, h2.trans hk⟩
  · exact Or.inr (Or.inl ⟨h1, h2.trans hk⟩)
  · simp only [oKey, Prod.mk.injEq] at hk
    exact Or.inr (Or.inr ⟨h1, hk.1 ▸ h2, h3.trans hk.2.1, h4.trans hk.2.2⟩)

/-- `st'` appended to `st` only effects that `P` takes, whose Opens name the next episodes; every
obligation it holds it held before or opened among them; and every obligation it held it still
holds, or a Close, Moot or notice carriage among them ends. -/
def Ext (P : Effect → Prop) (st st' : St) : Prop :=
  ∃ new, st'.effects = st.effects ++ new ∧ (∀ x ∈ new, P x) ∧
    Consecutive st.s.lastEpisode ((opens new).map (·.«open».episode)) st'.s.lastEpisode ∧
    (∀ o ∈ st'.s.owed, (∃ o' ∈ st.s.owed, oKey o' = oKey o) ∨ ∃ x ∈ opens new, openKey x = oKey o) ∧
    ∀ o ∈ st.s.owed, (∃ o' ∈ st'.s.owed, oKey o' = oKey o) ∨ ∃ x ∈ new, Ends x o

theorem Ext.refl {P : Effect → Prop} (st : St) : Ext P st st :=
  ⟨[], by simp, by simp, rfl, fun o ho => Or.inl ⟨o, ho, rfl⟩, fun o ho => Or.inl ⟨o, ho, rfl⟩⟩

theorem Ext.trans {P : Effect → Prop} {a b c : St} (h1 : Ext P a b) (h2 : Ext P b c) : Ext P a c := by
  obtain ⟨n1, e1, p1, c1, o1, k1⟩ := h1
  obtain ⟨n2, e2, p2, c2, o2, k2⟩ := h2
  refine ⟨n1 ++ n2, by rw [e2, e1, List.append_assoc], fun x hx => ?_, ?_, fun o ho => ?_, fun o ho => ?_⟩
  · rcases List.mem_append.1 hx with hx | hx
    · exact p1 x hx
    · exact p2 x hx
  · rw [opens_append, List.map_append]; exact consecutive_append c1 c2
  · rcases o2 o ho with ⟨o', ho', hk⟩ | ⟨x, hx, hk⟩
    · rcases o1 o' ho' with ⟨o'', ho'', hk'⟩ | ⟨x, hx, hk'⟩
      · exact Or.inl ⟨o'', ho'', hk'.trans hk⟩
      · exact Or.inr ⟨x, by rw [opens_append]; exact List.mem_append_left _ hx, hk'.trans hk⟩
    · exact Or.inr ⟨x, by rw [opens_append]; exact List.mem_append_right _ hx, hk⟩
  · rcases k1 o ho with ⟨o', ho', hk⟩ | ⟨x, hx, he⟩
    · rcases k2 o' ho' with ⟨o'', ho'', hk'⟩ | ⟨x, hx, he⟩
      · exact Or.inl ⟨o'', ho'', hk'.trans hk⟩
      · exact Or.inr ⟨x, List.mem_append_right _ hx, he.of_key hk⟩
    · exact Or.inr ⟨x, List.mem_append_left _ hx, he⟩

/-- A write that appends no effect, keeps the last episode and the obligations. -/
theorem Ext.of_same {P : Effect → Prop} {st st' : St} (he : st'.effects = st.effects)
    (hl : st'.s.lastEpisode = st.s.lastEpisode) (ho : st'.s.owed = st.s.owed) : Ext P st st' :=
  ⟨[], by simp [he], by simp, by simp [opens, Consecutive, hl], fun o h => Or.inl ⟨o, ho ▸ h, rfl⟩,
    fun o h => Or.inl ⟨o, ho ▸ h, rfl⟩⟩

theorem Ext.emit {P : Effect → Prop} (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen)
    (hp : P { x with id := st.s.lastEffect + 1 }) : Ext P st (st.emit x) := by
  refine ⟨[{ x with id := st.s.lastEffect + 1 }], rfl, by simpa using hp, ?_, ?_, ?_⟩
  · have : opens [{ x with id := st.s.lastEffect + 1 }] = [] := by simp [opens, hk]
    rw [this]; show (st.emit x).s.lastEpisode = st.s.lastEpisode; rfl
  · intro o ho; exact Or.inl ⟨o, ho, rfl⟩
  · intro o ho; exact Or.inl ⟨o, ho, rfl⟩

theorem Ext.emitAwaited {P : Effect → Prop} (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen)
    (hp : P { x with id := st.s.lastEffect + 1 }) : Ext P st (st.emitAwaited x).1 := by
  refine ⟨[{ x with id := st.s.lastEffect + 1 }], rfl, by simpa using hp, ?_, ?_, ?_⟩
  · have : opens [{ x with id := st.s.lastEffect + 1 }] = [] := by simp [opens, hk]
    rw [this]; show (st.emitAwaited x).1.s.lastEpisode = st.s.lastEpisode; rfl
  · intro o ho; exact Or.inl ⟨o, ho, rfl⟩
  · intro o ho; exact Or.inl ⟨o, ho, rfl⟩

/-! ## The primitives: each appends nothing, or an effect of none of the four kinds -/

section
variable {S : State} {e : Event} (st : St)

/-- An emitted effect of a kind that is none of the four obligation kinds. -/
theorem St.emit_ext (x : Effect) (k : String) (hk : x.kind = k)
    (hb : k ≠ "open" ∧ k ≠ "close" ∧ k ≠ "moot" ∧ k ≠ "notice_carried") :
    Ext (Allowed S e) st (st.emit x) :=
  Ext.emit st x (by rw [hk]; exact hb.1) (allowed_of_kind _ k hk hb)

theorem St.emitAwaited_ext (x : Effect) (k : String) (hk : x.kind = k)
    (hb : k ≠ "open" ∧ k ≠ "close" ∧ k ≠ "moot" ∧ k ≠ "notice_carried") :
    Ext (Allowed S e) st (st.emitAwaited x).1 :=
  Ext.emitAwaited st x (by rw [hk]; exact hb.1) (allowed_of_kind _ k hk hb)

theorem St.setSessions_ext (xs : List Session) : Ext (Allowed S e) st (st.setSessions xs) :=
  Ext.of_same rfl rfl rfl
theorem St.setTasks_ext (us : List Task) : Ext (Allowed S e) st (st.setTasks us) := Ext.of_same rfl rfl rfl
theorem St.setNotices_ext (ns : List Notice) : Ext (Allowed S e) st (st.setNotices ns) :=
  Ext.of_same rfl rfl rfl
theorem St.setPending_ext (ps : List Pending) : Ext (Allowed S e) st (st.setPending ps) :=
  Ext.of_same rfl rfl rfl
theorem St.onSession_ext (a : String) (f : Session → Session) : Ext (Allowed S e) st (st.onSession a f) :=
  Ext.of_same rfl rfl rfl
theorem St.onTask_ext (seq : Int64) (f : Task → Task) : Ext (Allowed S e) st (st.onTask seq f) :=
  Ext.of_same rfl rfl rfl
theorem St.onNotice_ext (id : String) (f : Notice → Notice) : Ext (Allowed S e) st (st.onNotice id f) :=
  Ext.of_same rfl rfl rfl
theorem St.onNoticeIdx_ext (i : Nat) (f : Notice → Notice) : Ext (Allowed S e) st (st.onNoticeIdx i f) :=
  Ext.of_same rfl rfl rfl
theorem St.addTask_ext (u : Task) : Ext (Allowed S e) st (st.addTask u) := Ext.of_same rfl rfl rfl
theorem St.removeTask_ext (seq : Int64) : Ext (Allowed S e) st (st.removeTask seq) := Ext.of_same rfl rfl rfl
theorem St.removeNotice_ext (id : String) : Ext (Allowed S e) st (st.removeNotice id) :=
  Ext.of_same rfl rfl rfl
theorem St.begin_ext (id : Core.EffectID) : Ext (Allowed S e) st (st.begin id) := Ext.of_same rfl rfl rfl

theorem St.ensureSession_ext (a : String) : Ext (Allowed S e) st (st.ensureSession a) := by
  unfold St.ensureSession; split
  · exact Ext.refl _
  · exact Ext.of_same rfl rfl rfl

theorem St.takePending_ext (id : Core.EffectID) : Ext (Allowed S e) st (st.takePending id).1 := by
  unfold St.takePending; split
  · exact Ext.of_same rfl rfl rfl
  · exact Ext.refl _

theorem St.cancel_ext (id : Core.EffectID) : Ext (Allowed S e) st (st.cancel id).1 := by
  unfold St.cancel; split
  · exact Ext.refl _
  · split
    · exact Ext.of_same rfl rfl rfl
    · exact Ext.of_same rfl rfl rfl

theorem St.observe_ext (a : String) (obs : Obs) : Ext (Allowed S e) st (st.observe a obs).1 := by
  unfold St.observe; split
  · exact Ext.of_same rfl rfl rfl
  · exact Ext.refl _

theorem St.entry_ext (a role : String) (f : RoleEntry → RoleEntry) :
    Ext (Allowed S e) st (st.entry a role f) := by
  unfold St.entry; dsimp only; split
  · exact Ext.of_same rfl rfl rfl
  · exact Ext.of_same rfl rfl rfl

theorem St.dropWithdrawn_ext (seq : Int64) : Ext (Allowed S e) st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn; split
  · split
    · exact Ext.of_same rfl rfl rfl
    · exact Ext.refl _
  · exact Ext.refl _

theorem St.unneed_ext (n : Notice) : Ext (Allowed S e) st (st.unneed n) := by
  unfold St.unneed; split
  · exact Ext.refl _
  · exact (Ext.of_same rfl rfl rfl).trans (St.emit_ext _ _ "no_need" rfl (by decide))

theorem St.busy_ext (a task : String) (newer : Bool) : Ext (Allowed S e) st (st.busy a task newer) := by
  unfold St.busy; dsimp only; split
  · exact Ext.of_same rfl rfl rfl
  · exact Ext.of_same rfl rfl rfl

theorem St.chargePrompt_ext (a : String) : Ext (Allowed S e) st (st.chargePrompt a) := by
  unfold St.chargePrompt; dsimp only
  split
  · exact Ext.of_same rfl rfl rfl
  · split
    · exact (Ext.of_same rfl rfl rfl).trans (St.emit_ext _ _ "fail" rfl (by decide))
    · exact (Ext.of_same rfl rfl rfl).trans (St.emit_ext _ _ "replace" rfl (by decide))

/-- An Open of the delivery core's shape is allowed at every event, a notice one at the events that
open one. -/
theorem allowed_open {S : State} {e : Event} (x : Effect) (hk : x.kind = "open")
    (hs : OpenShape x.«open») (hn : x.«open».kind = KindNotice → NoticeOpenAt e x.«open») : Allowed S e x := by
  refine ⟨fun _ => hs, fun h => ?_, fun h => ?_, fun h => ?_, fun _ => hn⟩ <;> rw [hk] at h <;> contradiction

/-- The next episode opened, its Open emitted and its obligation held, as `openDeliver` and
`addNotice` write them. -/
theorem Ext.open_owe (o : Core.Open) (ow : Owed) (hs : OpenShape o) (hn : o.kind = KindNotice → NoticeOpenAt e o)
    (hep : o.episode = st.s.lastEpisode + 1) (hk : oKey ow = (o.kind, o.subject, o.episode)) :
    Ext (Allowed S e) st
      (((st.setState { st.s with lastEpisode := st.s.lastEpisode + 1 }).emit (openEffect o)).owe ow) := by
  refine ⟨[{ openEffect o with id := st.s.lastEffect + 1 }], rfl, ?_, ?_, ?_,
    fun o' ho' => Or.inl ⟨o', mem_insertBy_of_mem _ _ _ ho', rfl⟩⟩
  · intro x hx
    simp only [List.mem_singleton] at hx
    subst hx
    exact allowed_open _ rfl hs hn
  · have : opens [{ openEffect o with id := st.s.lastEffect + 1 }] = [{ openEffect o with id := st.s.lastEffect + 1 }] := by
      simp [opens, openEffect, effect, EffectOpen]
    rw [this]
    exact ⟨hep, rfl⟩
  · intro o' ho'
    simp only [St.owe_eq, St.emit_eq, St.setState_eq] at ho'
    rcases mem_insertBy_cases _ _ _ ho' with rfl | ho'
    · exact Or.inr ⟨{ openEffect o with id := st.s.lastEffect + 1 },
        by simp [opens, openEffect, effect, EffectOpen], hk.symm⟩
    · exact Or.inl ⟨o', ho', rfl⟩

/-- `openDeliver` opens the next episode under the deliver or the start bound. -/
theorem St.openDeliver_ext (a id : String) : Ext (Allowed S e) st (st.openDeliver a id) := by
  unfold St.openDeliver
  dsimp only
  split
  · exact Ext.refl _
  · exact Ext.open_owe _ _ _ ⟨rfl, Or.inl ⟨rfl, by split <;> simp⟩⟩
      (fun h => absurd (show KindDeliver = KindNotice from h) (by decide)) rfl rfl

/-- `addNotice` opens the next episode of a new notice that tells no obligation, at a `notice_ready`
of that notice or at a `prepared`. -/
theorem St.addNotice_ext (id to issue cause : String) (telling : Bool)
    (he : (e.kind = EventNoticeReady ∧ id = e.noticeReady.notice ∧ to = e.noticeReady.to ∧
      telling = e.noticeReady.telling) ∨
      e.kind = EventPrepared) :
    Ext (Allowed S e) st (st.addNotice id to issue cause telling) := by
  unfold St.addNotice
  split
  · exact Ext.refl _
  · dsimp only
    split
    · exact Ext.of_same rfl rfl rfl
    · rename_i ht
      refine (Ext.of_same rfl rfl rfl).trans (Ext.open_owe _ _ _ ⟨rfl, Or.inr ⟨rfl, rfl⟩⟩ (fun _ => ?_) rfl rfl)
      rcases he with ⟨h1, h2, hto, h3⟩ | h
      · exact Or.inl ⟨h1, by rw [← h3]; simpa using ht, by simp [hto, h2]⟩
      · exact Or.inr h

theorem St.setState_ext (s : State) (hl : s.lastEpisode = st.s.lastEpisode) (ho : s.owed = st.s.owed) :
    Ext (Allowed S e) st (st.setState s) := Ext.of_same rfl hl ho

theorem allowed_close (x : Effect) (hk : x.kind = "close") (hc : CloseKind e x.close)
    (hs : (S.tasks.map (·.seq)).Nodup → CloseAt S e x.close) : Allowed S e x := by
  refine ⟨fun h => ?_, fun _ => ⟨hc, hs⟩, fun h => ?_, fun h => ?_, fun h => ?_⟩ <;> rw [hk] at h <;> contradiction

theorem allowed_moot (x : Effect) (hk : x.kind = "moot") (hm : MootAt S e [] x.moot) : Allowed S e x := by
  refine ⟨fun h => ?_, fun h => ?_, fun _ => hm, fun h => ?_, fun h => ?_⟩ <;> rw [hk] at h <;> contradiction

theorem allowed_carried (x : Effect) (hk : x.kind = "notice_carried")
    (hc : e.kind = EventNoticeShown ∧ x.noticeCarried.notice = e.noticeShown.notice ∧
      x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch ∧
      ∃ n, S.notices.find? (·.id == e.noticeShown.notice) = some n ∧ CarriedNames S n x.noticeCarried) :
    Allowed S e x := by
  refine ⟨fun h => ?_, fun h => ?_, fun h => ?_, fun _ => hc, fun h => ?_⟩ <;> rw [hk] at h <;> contradiction

/-- An emitted effect whose kind is none of the four obligation kinds. -/
theorem St.emit_ext' (x : Effect)
    (hb : x.kind ≠ "open" ∧ x.kind ≠ "close" ∧ x.kind ≠ "moot" ∧ x.kind ≠ "notice_carried") :
    Ext (Allowed S e) st (st.emit x) := St.emit_ext st x _ rfl hb

theorem St.emitAwaited_ext' (x : Effect)
    (hb : x.kind ≠ "open" ∧ x.kind ≠ "close" ∧ x.kind ≠ "moot" ∧ x.kind ≠ "notice_carried") :
    Ext (Allowed S e) st (st.emitAwaited x).1 := St.emitAwaited_ext st x _ rfl hb

theorem St.endOwed_ext (p : Owed → Bool) (mk : Owed → Effect)
    (hmk : ∀ o ∈ st.s.owed, p o = true → (mk o).kind ≠ EffectOpen ∧ Allowed S e (mk o) ∧ Ends (mk o) o) :
    Ext (Allowed S e) st (st.endOwed p mk) := by
  unfold St.endOwed
  dsimp only
  have hfold : ∀ (L : List Owed) (st0 : St),
      (∀ o ∈ L, p o = true → (mk o).kind ≠ EffectOpen ∧ Allowed S e (mk o) ∧ Ends (mk o) o) →
      ∃ new, (L.foldl (fun st o => if p o then st.emit (mk o) else st) st0).effects = st0.effects ++ new ∧
        (∀ x ∈ new, x.kind ≠ EffectOpen ∧ Allowed S e x) ∧
        (L.foldl (fun st o => if p o then st.emit (mk o) else st) st0).s.owed = st0.s.owed ∧
        (L.foldl (fun st o => if p o then st.emit (mk o) else st) st0).s.lastEpisode = st0.s.lastEpisode ∧
        ∀ o ∈ L, p o = true → ∃ x ∈ new, Ends x o := by
    intro L
    induction L with
    | nil => intro st0 _; exact ⟨[], by simp, by simp, rfl, rfl, by simp⟩
    | cons o os ih =>
      intro st0 h
      simp only [List.foldl_cons]
      have h' := fun o' (ho' : o' ∈ os) => h o' (List.mem_cons_of_mem _ ho')
      split
      · rename_i hp
        obtain ⟨hk, ha, hend⟩ := h o (List.mem_cons_self ..) hp
        obtain ⟨new, he, hall, hown, hl, hends⟩ := ih (st0.emit (mk o)) h'
        refine ⟨{ mk o with id := st0.s.lastEffect + 1 } :: new, ?_, ?_, hown, hl, ?_⟩
        · rw [he]; simp [St.emit_eq]
        · intro x hx
          simp only [List.mem_cons] at hx
          rcases hx with rfl | hx
          · exact ⟨hk, ha⟩
          · exact hall x hx
        · intro o' ho' hp'
          simp only [List.mem_cons] at ho'
          rcases ho' with rfl | ho'
          · exact ⟨_, List.mem_cons_self .., hend⟩
          · obtain ⟨x, hx, hx'⟩ := hends o' ho' hp'
            exact ⟨x, List.mem_cons_of_mem _ hx, hx'⟩
      · rename_i hp
        obtain ⟨new, he, hall, hown, hl, hends⟩ := ih st0 h'
        refine ⟨new, he, hall, hown, hl, ?_⟩
        intro o' ho' hp'
        simp only [List.mem_cons] at ho'
        rcases ho' with rfl | ho'
        · simp_all
        · exact hends o' ho' hp'
  obtain ⟨new, he, hall, hown, hl, hends⟩ := hfold _ st hmk
  have hopens : opens new = [] := by
    simp only [opens, List.filter_eq_nil_iff]
    intro x hx; simpa using (hall x hx).1
  refine ⟨new, he, fun x hx => (hall x hx).2, ?_, fun o ho => ?_, fun o ho => ?_⟩
  · rw [hopens]; show _ = st.s.lastEpisode; exact hl
  · simp only [St.setOwed_eq, List.mem_filter] at ho
    rw [hown] at ho
    exact Or.inl ⟨o, ho.1, rfl⟩
  · cases hp : p o
    · refine Or.inl ⟨o, ?_, rfl⟩
      simp only [St.setOwed_eq, List.mem_filter]
      rw [hown]; exact ⟨ho, by simp [hp]⟩
    · exact Or.inr (hends o ho hp)

/-- `closeCarried` at a turn's start: a Close of each deliver obligation the task carries, which the
core held; where `S`'s numbers are distinct, the task is one `S` held whose turn `e` starts. -/
theorem St.closeCarried_ext (u : Task) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventTurnStarted ∨ e.kind = EventPromptAnswer ∨ e.kind = EventPromptResult)
    (hU : (S.tasks.map (·.seq)).Nodup → ∃ v ∈ S.tasks, StartedBy e v ∧ v.agent = u.agent ∧ v.id = u.id) :
    Ext (Allowed S e) st (st.closeCarried u "started") := by
  unfold St.closeCarried
  refine St.endOwed_ext _ _ _ fun o ho hp =>
    ⟨by show ("close" : String) ≠ "open"; decide, ?_, Or.inl ⟨rfl, rfl⟩⟩
  simp only [carriedBy, Bool.and_eq_true, beq_iff_eq] at hp
  refine allowed_close _ rfl ⟨hp.1, rfl, he⟩ fun hN => ?_
  obtain ⟨v, hv, hs, ha, hi⟩ := hU hN
  exact Or.inl ⟨hp.1, rfl, v, hv, hs, Or.inl ⟨o, hO o ho, hp.1, rfl, rfl, by rw [hp.2, ha, hi]⟩⟩

/-- `mootCarried` at a withdrawing event that names its cause `by_` and the work. -/
theorem St.mootCarried_ext (u : Task) (by_ : String)
    (hm : ∀ o ∈ st.s.owed, o.kind = KindDeliver → o.carrier = deliverSubject u.agent u.id →
      MootAt S e [] ⟨o.kind, o.subject, o.episode, by_⟩) :
    Ext (Allowed S e) st (st.mootCarried u by_) := by
  unfold St.mootCarried
  refine St.endOwed_ext _ _ _ fun o ho hp =>
    ⟨by show ("moot" : String) ≠ "open"; decide, ?_, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
  simp only [carriedBy, Bool.and_eq_true, beq_iff_eq] at hp
  exact allowed_moot _ rfl (hm o ho hp.1 hp.2)

theorem St.mootAgent_ext (a by_ : String)
    (hm : ∀ o ∈ st.s.owed, o.kind = KindDeliver → ∀ v, st.carrierTask o.carrier = some v → v.agent = a →
      MootAt S e [] ⟨o.kind, o.subject, o.episode, by_⟩) :
    Ext (Allowed S e) st (st.mootAgent a by_) := by
  unfold St.mootAgent
  refine St.endOwed_ext _ _ _ fun o ho hp =>
    ⟨by show ("moot" : String) ≠ "open"; decide, ?_, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
  simp only [Bool.and_eq_true, beq_iff_eq] at hp
  obtain ⟨hk, hc⟩ := hp
  cases hv : st.carrierTask o.carrier with
  | none => rw [hv] at hc; simp at hc
  | some v =>
    rw [hv] at hc
    exact allowed_moot _ rfl (hm o ho hk v hv (by simpa using hc))

theorem St.requeued_ext (seq : Int64) : Ext (Allowed S e) st (st.requeued seq) := by
  unfold St.requeued
  split
  · exact Ext.refl _
  · split
    · exact Ext.refl _
    · exact St.openDeliver_ext _ _ _

theorem St.requeueOrDrop_ext (seq : Int64) : Ext (Allowed S e) st (st.requeueOrDrop seq) := by
  unfold St.requeueOrDrop
  dsimp only
  split
  · exact St.dropWithdrawn_ext _ _
  · exact (St.dropWithdrawn_ext _ _).trans (St.requeued_ext _ _)
/-- Proves that an effect constructor's kind is none of the four obligation kinds. -/
macro "kinds" : tactic => `(tactic| (simp only [effect, renderEffect, prepareEffect, promptEffect,
  askStateEffect, compactEffect, publishEffect, taskStartedEffect, taskEndedEffect, invalidateEffect,
  noticeCarriedEffect, needEffect, noNeedEffect, replaceEffect, failEffect, progressEffect, workEffect,
  waitEndedEffect, alarmEffect, EffectRender, EffectPrepare, EffectPrompt, EffectAskState, EffectCompact,
  EffectPublish, EffectTaskStarted, EffectTaskEnded, EffectInvalidateWork, EffectAlarm, EffectNeed,
  EffectNoNeed, EffectReplace, EffectFail, EffectProgress, EffectWork, EffectWaitEnded]) <;> decide)

/-- The functions `ext_peel` peels, each by its lemma `<function>_ext` (an emit by `emit_ext'`).
The lemmas of `confirm`, `closeCarried`, `mootCarried` and `mootAgent` leave their hypotheses as
goals after the chain's. -/
def peelable : List Lean.Name :=
  [``St.requeueOrDrop, ``St.requeued, ``St.addNotice, ``St.openDeliver, ``St.chargePrompt, ``St.busy,
   ``St.unneed, ``St.dropWithdrawn, ``St.entry, ``St.observe, ``St.cancel, ``St.takePending,
   ``St.ensureSession, ``St.begin, ``St.removeNotice, ``St.removeTask, ``St.addTask, ``St.onSession,
   ``St.onTask, ``St.onNotice, ``St.onNoticeIdx, ``St.setSessions, ``St.setTasks, ``St.setNotices,
   ``St.setPending, ``St.setState, ``St.emit, ``St.emitAwaited, ``St.confirm, ``St.closeCarried,
   ``St.mootCarried, ``St.mootAgent, ``St.answerRejected, ``St.answerOutcome, ``St.resultError,
   ``St.resultOutcome, ``St.replayedStart, ``St.endOwed, ``St.setOwed, ``St.downNotices, ``St.round,
   ``St.roundSessions, ``St.roundNotices, ``St.dispatchNotice, ``St.noticeRoute, ``St.noticeVoid,
   ``St.noticeSend, ``St.voidPublishing, ``St.ask, ``St.relaunchRecord, ``St.send, ``St.expireOne,
   ``St.tellWork, ``St.updateAlarm]

open Lean Elab Tactic Meta in
/-- Puts the goals that are `Ext` first, the side conditions after them. -/
def extFirst : TacticM Unit := do
  let gs ← getGoals
  let isExt := fun (g : MVarId) => do return (← instantiateMVars (← g.getType)).isAppOf ``Ext
  let exts ← gs.filterM isExt
  let others ← gs.filterM fun g => do return !(← isExt g)
  setGoals (exts ++ others)

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of an `Ext` goal: the goal `Ext P st (f X …)`
becomes `Ext P st X`, and `Ext P X (f X …)` is closed by `f`'s lemma. It reads the call's head, so
it never unfolds a function to match another. -/
elab "ext_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  let args := ty.getAppArgs
  if args.size < 3 then throwError "ext_peel: not an Ext goal"
  let st := args[args.size - 2]!
  let t := args[args.size - 1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact Ext.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  if call.isAppOfArity ``List.foldl 5 then
    if t.isAppOfArity ``Prod.fst 3 then
      let lem := mkIdent `Delivery.foldl_ext_pair
      evalTactic (← `(tactic| refine Ext.trans ?_ ($lem _ ?_ _ _)))
    else
      let lem := mkIdent `Delivery.foldl_ext_st
      evalTactic (← `(tactic| refine Ext.trans ?_ ($lem _ ?_ _ _)))
    extFirst
    return
  let some h := call.getAppFn.constName? | throwError "ext_peel: no call in {call.ctorName}: {call}"
  unless peelable.contains h do throwError "ext_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "ext_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (if h == ``St.emit then ``St.emit_ext'
    else if h == ``St.emitAwaited then ``St.emitAwaited_ext'
    else Name.mkStr h.getPrefix (h.getString! ++ "_ext"))
  evalTactic (← `(tactic| refine Ext.trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident))
  if h == ``St.emit || h == ``St.emitAwaited then evalTactic (← `(tactic| kinds))
  if h == ``St.setState then evalTactic (← `(tactic| (rfl; rfl)))
  extFirst

/-- `confirm` at a turn's start: the carried obligations close as started; where `S`'s numbers are
distinct, the task it finds by its number is one `S` held whose turn `e` starts. -/
theorem St.confirm_ext (seq : Int64) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventTurnStarted ∨ e.kind = EventPromptAnswer ∨ e.kind = EventPromptResult)
    (hU : (S.tasks.map (·.seq)).Nodup → ∀ w, st.taskBySeq seq = some w →
      ∃ v ∈ S.tasks, StartedBy e v ∧ v.agent = w.agent ∧ v.id = w.id) :
    Ext (Allowed S e) st (st.confirm seq) := by
  unfold St.confirm
  split
  · exact Ext.refl _
  · rename_i u hu
    dsimp only
    repeat' split
    all_goals repeat ext_peel
    all_goals first | exact hO | exact he | exact fun hN => hU hN u hu

theorem Ext.of_keys {P : Effect → Prop} {st st' : St} (he : st'.effects = st.effects)
    (hl : st'.s.lastEpisode = st.s.lastEpisode) (ho : ∀ o ∈ st'.s.owed, ∃ o' ∈ st.s.owed, oKey o' = oKey o)
    (hk : ∀ o ∈ st.s.owed, ∃ o' ∈ st'.s.owed, oKey o' = oKey o) : Ext P st st' :=
  ⟨[], by simp [he], by simp, by simp [opens, Consecutive, hl], fun o h => Or.inl (ho o h),
    fun o h => Or.inl (hk o h)⟩

theorem foldl_ext_st {α : Type} {P : Effect → Prop} (g : St → α → St) (hg : ∀ st a, Ext P st (g st a)) :
    ∀ (L : List α) (st : St), Ext P st (L.foldl g st)
  | [], _ => Ext.refl _
  | a :: as, st => (hg st a).trans (foldl_ext_st g hg as _)

theorem foldl_ext_pair {α : Type} {P : Effect → Prop} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, Ext P acc.1 (g acc a).1) : ∀ (L : List α) (acc : St × Bool), Ext P acc.1 (L.foldl g acc).1
  | [], _ => Ext.refl _
  | a :: as, acc => (hg acc a).trans (foldl_ext_pair g hg as _)

/-! ## What a row reads of the state the step started from -/

/-- A task's agent and id. -/
def ag (u : Task) : String × String := (u.agent, u.id)

/-- Each task of `st` has a task of `S` of the same number, agent, id, awaited effect and invocation;
and where `S`'s numbers are distinct, so are `st`'s. -/
def TasksFrom (S : State) (st : St) : Prop :=
  (∀ u ∈ st.s.tasks, ∃ v ∈ S.tasks,
    v.seq = u.seq ∧ v.agent = u.agent ∧ v.id = u.id ∧ v.effect = u.effect ∧ v.inv = u.inv) ∧
  ((S.tasks.map (·.seq)).Nodup → (st.s.tasks.map (·.seq)).Nodup)

/-- What a row reads of a session: whether the sessions core told of it, and what. -/
def toldKey (x : Session) : Bool × Facts := (x.known, x.facts)

/-- `st` is where the event's row starts in the step from `S`: the obligations and notices `S` held,
what the sessions core told of each agent as `S` read it, and `S`'s tasks as `TasksFrom` relates
them. -/
def RowCtx (S : State) (st : St) : Prop :=
  st.s.owed = S.owed ∧ st.s.notices = S.notices ∧
  (∀ b, (st.s.sessions.find? (·.agent == b)).map toldKey = (S.sessions.find? (·.agent == b)).map toldKey) ∧
  TasksFrom S st

theorem mem_modifyFirst_or {α : Type} (p : α → Bool) (f : α → α) {z : α} :
    ∀ xs : List α, z ∈ modifyFirst p f xs → z ∈ xs ∨ ∃ y ∈ xs, z = f y
  | [], h => by simp [modifyFirst] at h
  | y :: ys, h => by
    unfold modifyFirst at h
    split at h
    · rcases List.mem_cons.1 h with rfl | h
      · exact Or.inr ⟨y, List.mem_cons_self .., rfl⟩
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · rcases List.mem_cons.1 h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · rcases mem_modifyFirst_or p f ys h with h | ⟨w, hw, rfl⟩
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr ⟨w, List.mem_cons_of_mem _ hw, rfl⟩

theorem map_modifyFirst_eq {α β : Type} (p : α → Bool) (f : α → α) (g : α → β) (hg : ∀ x, g (f x) = g x) :
    ∀ xs : List α, (modifyFirst p f xs).map g = xs.map g
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · simp [hg]
    · simp [map_modifyFirst_eq p f g hg ys]

theorem removeFirst_sublist {α : Type} (p : α → Bool) : ∀ xs : List α, (removeFirst p xs).Sublist xs
  | [] => List.Sublist.slnil
  | y :: ys => by
    unfold removeFirst
    split
    · exact List.sublist_cons_self _ _
    · exact (removeFirst_sublist p ys).cons_cons y

/-- `st'` appends effects to `st`'s, keeps every obligation `st` held, and holds besides only deliver
obligations, carried by their own subject, that an Open among its effects opened: a started task owed
again by the expiry. -/
def OwedGrows (st st' : St) : Prop :=
  (∃ new, st'.effects = st.effects ++ new) ∧ (∀ o ∈ st.s.owed, o ∈ st'.s.owed) ∧
  ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ (o.kind = KindDeliver ∧ o.carrier = o.subject ∧
    ∃ y ∈ opens st'.effects, y.«open».kind = KindDeliver ∧ y.«open».subject = o.subject ∧
      y.«open».episode = o.episode)

theorem OwedGrows.same {st st' : St} (ho : st'.s.owed = st.s.owed) (he : st'.effects = st.effects) :
    OwedGrows st st' :=
  ⟨⟨[], by rw [he, List.append_nil]⟩, fun o h => ho ▸ h, fun o h => Or.inl (ho ▸ h)⟩

theorem OwedGrows.trans {a b c : St} (h1 : OwedGrows a b) (h2 : OwedGrows b c) : OwedGrows a c := by
  obtain ⟨⟨n1, e1⟩, k1, f1⟩ := h1
  obtain ⟨⟨n2, e2⟩, k2, f2⟩ := h2
  refine ⟨⟨n1 ++ n2, by rw [e2, e1, List.append_assoc]⟩, fun o h => k2 o (k1 o h), fun o h => ?_⟩
  rcases f2 o h with h | h
  · rcases f1 o h with h | ⟨hk, hc, y, hy, hy1⟩
    · exact Or.inl h
    · exact Or.inr ⟨hk, hc, y, by rw [e2, opens_append]; exact List.mem_append_left _ hy, hy1⟩
  · exact Or.inr h

/-- `st'` grows `st`'s obligations as `OwedGrows` says, holds its notices, reads the same of what the
sessions core told of each agent, and keeps or drops each of `st`'s tasks with its number, agent, id,
awaited effect and invocation: what the expiry keeps of what a row reads. -/
def RowKeep (st st' : St) : Prop :=
  OwedGrows st st' ∧ st'.s.notices = st.s.notices ∧
  (∀ b, (st'.s.sessions.find? (·.agent == b)).map toldKey = (st.s.sessions.find? (·.agent == b)).map toldKey) ∧
  (∀ u ∈ st'.s.tasks, ∃ v ∈ st.s.tasks,
    v.seq = u.seq ∧ v.agent = u.agent ∧ v.id = u.id ∧ v.effect = u.effect ∧ v.inv = u.inv) ∧
  ((st.s.tasks.map (·.seq)).Nodup → (st'.s.tasks.map (·.seq)).Nodup)

theorem RowKeep.refl (st : St) : RowKeep st st :=
  ⟨OwedGrows.same rfl rfl, rfl, fun _ => rfl, fun u hu => ⟨u, hu, rfl, rfl, rfl, rfl, rfl⟩, id⟩

theorem RowKeep.trans {a b c : St} (h1 : RowKeep a b) (h2 : RowKeep b c) : RowKeep a c := by
  obtain ⟨o1, n1, s1, t1, d1⟩ := h1
  obtain ⟨o2, n2, s2, t2, d2⟩ := h2
  refine ⟨o1.trans o2, n2.trans n1, fun b => (s2 b).trans (s1 b), fun u hu => ?_, fun h => d2 (d1 h)⟩
  obtain ⟨v, hv, e1, e2, e3, e4, e5⟩ := t2 u hu
  obtain ⟨w, hw, f1, f2, f3, f4, f5⟩ := t1 v hv
  exact ⟨w, hw, f1.trans e1, f2.trans e2, f3.trans e3, f4.trans e4, f5.trans e5⟩

theorem RowKeep.onSession (st : St) (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    (hk : ∀ x, toldKey (f x) = toldKey x) : RowKeep st (st.onSession a f) :=
  ⟨OwedGrows.same rfl rfl, rfl, fun b => find?_modifyFirst _ (·.agent == b) f toldKey (fun x => by simp [ha]) hk _,
    fun u hu => ⟨u, hu, rfl, rfl, rfl, rfl, rfl⟩, id⟩

theorem RowKeep.onTask (st : St) (seq : Int64) (f : Task → Task) (h1 : ∀ v, (f v).seq = v.seq)
    (h2 : ∀ v, (f v).agent = v.agent) (h3 : ∀ v, (f v).id = v.id) (h4 : ∀ v, (f v).effect = v.effect)
    (h5 : ∀ v, (f v).inv = v.inv) : RowKeep st (st.onTask seq f) := by
  refine ⟨OwedGrows.same rfl rfl, rfl, fun _ => rfl, fun u hu => ?_, fun h => ?_⟩
  · rcases mem_modifyFirst_or _ f st.s.tasks hu with h | ⟨v, hv, rfl⟩
    · exact ⟨u, h, rfl, rfl, rfl, rfl, rfl⟩
    · exact ⟨v, hv, (h1 v).symm, (h2 v).symm, (h3 v).symm, (h4 v).symm, (h5 v).symm⟩
  · show ((modifyFirst _ f st.s.tasks).map (·.seq)).Nodup
    rw [map_modifyFirst_eq _ f (·.seq) h1]; exact h

theorem RowKeep.removeTask (st : St) (seq : Int64) : RowKeep st (st.removeTask seq) :=
  ⟨OwedGrows.same rfl rfl, rfl, fun _ => rfl,
    fun u hu => ⟨u, mem_removeFirst_subset _ _ _ hu, rfl, rfl, rfl, rfl, rfl⟩,
    fun h => h.sublist ((removeFirst_sublist _ _).map _)⟩

theorem RowKeep.emit (st : St) (x : Effect) : RowKeep st (st.emit x) :=
  ⟨⟨⟨_, rfl⟩, fun o h => h, fun o h => Or.inl h⟩, rfl, fun _ => rfl,
    fun u hu => ⟨u, hu, rfl, rfl, rfl, rfl, rfl⟩, id⟩

theorem RowKeep.setState (st : St) (s : State) (ho : s.owed = st.s.owed) (hn : s.notices = st.s.notices)
    (hs : s.sessions = st.s.sessions) (ht : s.tasks = st.s.tasks) : RowKeep st (st.setState s) := by
  refine ⟨OwedGrows.same ho rfl, hn, fun b => by simp only [St.setState_s', hs], fun u hu => ?_, fun h => ?_⟩
  · rw [St.setState_s', ht] at hu; exact ⟨u, hu, rfl, rfl, rfl, rfl, rfl⟩
  · rw [St.setState_s', ht]; exact h

theorem RowKeep.dropWithdrawn (st : St) (seq : Int64) : RowKeep st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn
  split
  · split
    · exact RowKeep.removeTask st seq
    · exact RowKeep.refl st
  · exact RowKeep.refl st

/-- `openDeliver` owes the obligation it opens, carried by its own subject, and emits its Open. -/
theorem RowKeep.openDeliver (st : St) (a id : String) : RowKeep st (st.openDeliver a id) := by
  unfold St.openDeliver
  dsimp only
  split
  · exact RowKeep.refl st
  · refine ⟨⟨⟨_, rfl⟩, fun o h => mem_insertBy_of_mem _ _ _ h, fun o h => ?_⟩, rfl, fun _ => rfl,
      fun u hu => ⟨u, hu, rfl, rfl, rfl, rfl, rfl⟩, id⟩
    rcases mem_insertBy_cases _ _ _ h with rfl | h
    · refine Or.inr ⟨rfl, rfl, _, ?_, rfl, rfl, rfl⟩
      simp [opens, St.emit_eq, St.emitId, St.setState, openEffect, effect, EffectOpen]
    · exact Or.inl h

theorem RowKeep.requeued (st : St) (seq : Int64) : RowKeep st (st.requeued seq) := by
  unfold St.requeued
  split
  · exact RowKeep.refl st
  · split
    · exact RowKeep.refl st
    · exact RowKeep.openDeliver _ _ _

theorem RowKeep.requeueOrDrop (st : St) (seq : Int64) : RowKeep st (st.requeueOrDrop seq) := by
  unfold St.requeueOrDrop
  dsimp only
  split
  · exact RowKeep.dropWithdrawn _ _
  · exact (RowKeep.dropWithdrawn _ _).trans (RowKeep.requeued _ _)

/-- The functions `rk_peel` peels, each by its lemma `RowKeep.<function>`. -/
def rowPeelable : List Lean.Name :=
  [``St.onSession, ``St.onTask, ``St.removeTask, ``St.emit, ``St.dropWithdrawn, ``St.chargePrompt,
   ``St.requeueOrDrop, ``St.requeued, ``St.openDeliver]

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a `RowKeep` goal, as `ext_peel` does for
`Ext`; a side condition of the call's lemma is closed by `rfl` on each element. -/
elab "rk_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  unless ty.isAppOf ``RowKeep do throwError "rk_peel: not a RowKeep goal"
  let args := ty.getAppArgs
  let st := args[0]!
  let t := args[1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact RowKeep.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  let some h := call.getAppFn.constName? | throwError "rk_peel: no call"
  unless rowPeelable.contains h do throwError "rk_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "rk_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (Name.mkStr `Delivery.RowKeep h.getString!)
  evalTactic (← `(tactic| refine RowKeep.trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident <;> try (intro _; rfl)))

/-- A body: peel where it is a call; else inline the `let`s, or split the outermost `if` or `match`. -/
macro "rk_body" : tactic => `(tactic| repeat' (first | rk_peel | dsimp only | split))

theorem RowKeep.chargePrompt (st : St) (a : String) : RowKeep st (st.chargePrompt a) := by
  unfold St.chargePrompt; rk_body

theorem RowKeep.expireOne (st : St) (d : Due) : RowKeep st (st.expireOne d) := by
  unfold St.expireOne; rk_body

theorem RowKeep.expire (st : St) : RowKeep st st.expire := by
  unfold St.expire
  dsimp only
  suffices h : ∀ (L : List Due) (st' : St), RowKeep st st' → RowKeep st (L.foldl St.expireOne st') from
    h _ _ (RowKeep.refl st)
  intro L
  induction L with
  | nil => intro st' h; exact h
  | cons d ds ih => intro st' h; exact ih _ (h.trans (RowKeep.expireOne _ _))

/-- The row of the step from `s` starts in a state the expiry grew from `s` as `RowKeep` says. -/
theorem rowKeep_expire (l : Limits) (s : State) (e : Event) :
    RowKeep ⟨l, { s with now := max s.now e.at }, []⟩ (St.expire ⟨l, { s with now := max s.now e.at }, []⟩) :=
  RowKeep.expire _

/-- The row's own start is its context. -/
theorem rowCtx_self (st : St) : RowCtx st.s st :=
  ⟨rfl, rfl, fun _ => rfl, fun u hu => ⟨u, hu, rfl, rfl, rfl, rfl, rfl⟩, id⟩

theorem find?_seq_of_nodup : ∀ (xs : List Task) (u : Task), (xs.map (·.seq)).Nodup → u ∈ xs →
    xs.find? (·.seq == u.seq) = some u
  | [], _, _, h => by simp at h
  | y :: ys, u, hN, hu => by
    rw [List.map_cons, List.nodup_cons] at hN
    rcases List.mem_cons.1 hu with rfl | hu
    · simp
    · have hne : y.seq ≠ u.seq := fun h => hN.1 (List.mem_map.2 ⟨u, hu, h.symm⟩)
      rw [List.find?_cons_of_neg (by simpa using hne)]
      exact find?_seq_of_nodup ys u hN.2 hu

/-- Where numbers are distinct, the task the copy finds by `u`'s number is `u`. -/
theorem St.taskBySeq_of_nodup (st : St) {u : Task} (hN : (st.s.tasks.map (·.seq)).Nodup)
    (hu : u ∈ st.s.tasks) : st.taskBySeq u.seq = some u :=
  find?_seq_of_nodup _ _ hN hu

theorem St.taskBySeq_onTask_ag (st : St) (q q' : Int64) (f : Task → Task)
    (h1 : ∀ v, (f v).agent = v.agent) (h2 : ∀ v, (f v).id = v.id) (h3 : ∀ v, (f v).seq = v.seq) :
    ((st.onTask q f).taskBySeq q').map ag = (st.taskBySeq q').map ag := by
  unfold St.taskBySeq
  exact find?_modifyFirst (·.seq == q) (·.seq == q') f ag (fun x => by simp [h3 x])
    (fun x => by simp [ag, h1 x, h2 x]) st.s.tasks

theorem St.taskBySeq_onSession (st : St) (a : String) (f : Session → Session) (q : Int64) :
    (st.onSession a f).taskBySeq q = st.taskBySeq q := rfl

theorem St.tasks_onSession (st : St) (a : String) (f : Session → Session) :
    (st.onSession a f).s.tasks = st.s.tasks := rfl

theorem St.tasks_observe (st : St) (a : String) (obs : Obs) : (st.observe a obs).1.s.tasks = st.s.tasks := by
  unfold St.observe; split <;> rfl

theorem St.tasks_takePending (st : St) (id : Core.EffectID) : (st.takePending id).1.s.tasks = st.s.tasks := by
  unfold St.takePending; split <;> rfl

theorem St.taskBySeq_observe (st : St) (a : String) (obs : Obs) (q : Int64) :
    (st.observe a obs).1.taskBySeq q = st.taskBySeq q := by
  unfold St.taskBySeq; rw [St.tasks_observe]

theorem St.taskBySeq_takePending (st : St) (id : Core.EffectID) (q : Int64) :
    (st.takePending id).1.taskBySeq q = st.taskBySeq q := by
  unfold St.taskBySeq; rw [St.tasks_takePending]

/-- The task `u` of `st`, and a task of `S` it was, whose agent and id the copy's lookup by `u`'s number
finds after writes that keep every task's number, agent and id. -/
theorem TasksFrom.lookup {S : State} {st : St} (hT : TasksFrom S st) {u : Task} (hu : u ∈ st.s.tasks)
    (hN : (S.tasks.map (·.seq)).Nodup) :
    ∃ v ∈ S.tasks, v.agent = u.agent ∧ v.id = u.id ∧ v.effect = u.effect ∧ v.inv = u.inv ∧
      (st.taskBySeq u.seq).map ag = some (ag v) := by
  obtain ⟨v, hv, -, ha, hi, hf, hinv⟩ := hT.1 u hu
  refine ⟨v, hv, ha, hi, hf, hinv, ?_⟩
  rw [St.taskBySeq_of_nodup st (hT.2 hN) hu]
  simp [ag, ha, hi]

/-- Rewrites the copy's lookup by number through writes that keep each task's number, agent and id. -/
macro "ag_chain" : tactic => `(tactic| repeat (first
    | rw [St.taskBySeq_observe]
    | rw [St.taskBySeq_onSession]
    | rw [St.taskBySeq_takePending]
    | (rw [St.taskBySeq_onTask_ag] <;> try (intro _; rfl))
    | dsimp only))

/-- Closes a `confirm`'s side goal from the lookup of `TasksFrom.lookup` and the started case. -/
theorem started_of_lookup {S : State} {e : Event} {st' : St} {q : Int64} {v : Task} (hv : v ∈ S.tasks)
    (hs : StartedBy e v) (hm : (st'.taskBySeq q).map ag = some (ag v)) :
    ∀ w, st'.taskBySeq q = some w → ∃ v ∈ S.tasks, StartedBy e v ∧ v.agent = w.agent ∧ v.id = w.id := by
  intro w hw
  rw [hw] at hm
  simp only [Option.map_some, Option.some.injEq, ag, Prod.mk.injEq] at hm
  exact ⟨v, hv, hs, hm.1.symm, hm.2.symm⟩

/-! ## The rows of the events -/

theorem St.turnOutcome_ext (ev : TurnOutcome) : Ext (Allowed S e) st (st.turnOutcome ev) := by
  unfold St.turnOutcome; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.up_ext (ev : Up) : Ext (Allowed S e) st (st.up ev) := by
  unfold St.up; dsimp only
  repeat ext_peel

theorem St.connected_ext (ev : Connected) : Ext (Allowed S e) st (st.connected ev) := by
  unfold St.connected; repeat' split
  all_goals repeat ext_peel

theorem St.stepSeen_ext (ev : Turn) : Ext (Allowed S e) st (st.stepSeen ev) := by
  unfold St.stepSeen; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.activityReported_ext (ev : Background) : Ext (Allowed S e) st (st.activityReported ev) := by
  unfold St.activityReported; repeat' split
  all_goals repeat ext_peel

theorem St.compactAsked_ext (ev : CompactAsked) : Ext (Allowed S e) st (st.compactAsked ev) := by
  unfold St.compactAsked; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.compactEnded_ext (id : Core.EffectID) (ok : Bool) : Ext (Allowed S e) st (st.compactEnded id ok) := by
  unfold St.compactEnded; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.agentState_ext (ev : AgentState) : Ext (Allowed S e) st (st.agentState ev) := by
  unfold St.agentState; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.restart_ext : Ext (Allowed S e) st st.restart := by
  unfold St.restart; dsimp only
  repeat ext_peel

theorem St.published_ext (ev : Published) : Ext (Allowed S e) st (st.published ev) := by
  unfold St.published; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.turnEnded_ext (ev : Turn) : Ext (Allowed S e) st (st.turnEnded ev) := by
  unfold St.turnEnded; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.workPoint_ext (ev : WorkPoint) : Ext (Allowed S e) st (st.workPoint ev) := by
  unfold St.workPoint; repeat' split
  all_goals repeat ext_peel

theorem St.prepared_ext (ev : Prepared) (he : e.kind = EventPrepared) :
    Ext (Allowed S e) st (st.prepared ev) := by
  unfold St.prepared; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals exact Or.inr he

theorem St.lateRefusal_ext (ev : LateRefusal) : Ext (Allowed S e) st (st.lateRefusal ev) := by
  unfold St.lateRefusal; dsimp only; repeat' split
  all_goals repeat ext_peel
/-! What the core holds is the same after each write that ends no obligation: the hypotheses of the
lemmas of `confirm` and of the Moots carry over the writes before them. -/

@[simp] theorem St.observe_owed (a : String) (obs : Obs) : (st.observe a obs).1.s.owed = st.s.owed := by
  unfold St.observe; split <;> rfl
@[simp] theorem St.takePending_owed (id : Core.EffectID) : (st.takePending id).1.s.owed = st.s.owed := by
  unfold St.takePending; split <;> rfl
@[simp] theorem St.cancel_owed (id : Core.EffectID) : (st.cancel id).1.s.owed = st.s.owed := by
  unfold St.cancel; split
  · rfl
  · split <;> rfl
@[simp] theorem St.dropWithdrawn_owed (seq : Int64) : (st.dropWithdrawn seq).1.s.owed = st.s.owed := by
  unfold St.dropWithdrawn; split
  · split <;> rfl
  · rfl
@[simp] theorem St.unneed_owed (n : Notice) : (st.unneed n).s.owed = st.s.owed := by
  unfold St.unneed; split <;> rfl
@[simp] theorem St.ensureSession_owed (a : String) : (st.ensureSession a).s.owed = st.s.owed := by
  unfold St.ensureSession; split <;> rfl

@[simp] theorem St.setState_s' (s : State) : (st.setState s).s = s := rfl
@[simp] theorem St.onTask_owed (seq : Int64) (f : Task → Task) : (st.onTask seq f).s.owed = st.s.owed := rfl
@[simp] theorem St.onSession_owed (a : String) (f : Session → Session) :
    (st.onSession a f).s.owed = st.s.owed := rfl
@[simp] theorem St.onNotice_owed (id : String) (f : Notice → Notice) :
    (st.onNotice id f).s.owed = st.s.owed := rfl
@[simp] theorem St.onNoticeIdx_owed (i : Nat) (f : Notice → Notice) :
    (st.onNoticeIdx i f).s.owed = st.s.owed := rfl
@[simp] theorem St.emit_owed (x : Effect) : (st.emit x).s.owed = st.s.owed := rfl
@[simp] theorem St.emitAwaited_owed (x : Effect) : (st.emitAwaited x).1.s.owed = st.s.owed := rfl
@[simp] theorem St.addTask_owed (u : Task) : (st.addTask u).s.owed = st.s.owed := rfl
@[simp] theorem St.removeTask_owed (seq : Int64) : (st.removeTask seq).s.owed = st.s.owed := rfl
@[simp] theorem St.removeNotice_owed (id : String) : (st.removeNotice id).s.owed = st.s.owed := rfl
@[simp] theorem St.setTasks_owed (us : List Task) : (st.setTasks us).s.owed = st.s.owed := rfl
@[simp] theorem St.setSessions_owed (xs : List Session) : (st.setSessions xs).s.owed = st.s.owed := rfl
@[simp] theorem St.begin_owed (id : Core.EffectID) : (st.begin id).s.owed = st.s.owed := rfl
@[simp] theorem St.entry_owed (a role : String) (f : RoleEntry → RoleEntry) :
    (st.entry a role f).s.owed = st.s.owed := by
  unfold St.entry; dsimp only; split <;> rfl
@[simp] theorem St.busy_owed (a task : String) (newer : Bool) : (st.busy a task newer).s.owed = st.s.owed := by
  unfold St.busy; dsimp only; split <;> rfl
@[simp] theorem St.chargePrompt_owed (a : String) : (st.chargePrompt a).s.owed = st.s.owed := by
  unfold St.chargePrompt; dsimp only; split
  · rfl
  · split <;> rfl

/-- Discharges the hypothesis that the core held only obligations of `S`, from `hO` about the state
the chain started from. -/
macro "owed_from " h:ident : tactic =>
  `(tactic| first | exact $h | (intro o ho; simp at ho; exact $h o ho))

/-- Discharges the event kind a `confirm` closes at. -/
macro "close_kind " h:term : tactic =>
  `(tactic| first | exact $h | exact Or.inl $h | exact Or.inr (Or.inl $h) | exact Or.inr (Or.inr $h))

theorem St.answerRejected_ext (u : Task) (ev : PromptAnswer) (newer : Bool) :
    Ext (Allowed S e) st (st.answerRejected u ev newer).1 := by
  unfold St.answerRejected; dsimp only; repeat' split
  all_goals repeat ext_peel

/-- The row of an answer to the prompt of `u`: where it accepts a prompt whose turn's start was seen,
it confirms `u`, the task of `S` that awaited the answer's effect (`hU`). -/
theorem St.answerOutcome_ext (u : Task) (ev : PromptAnswer) (newer : Bool) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventPromptAnswer ∧ ev = e.promptAnswer)
    (hU : (S.tasks.map (·.seq)).Nodup → ∃ v ∈ S.tasks, v.effect = ev.effect ∧
      (st.taskBySeq u.seq).map ag = some (ag v)) :
    Ext (Allowed S e) st (st.answerOutcome u ev newer) := by
  unfold St.answerOutcome
  dsimp only
  split
  · rename_i hacc
    split
    · exact St.onTask_ext _ _ _
    · split
      · refine (St.onTask_ext _ _ _).trans ((St.onTask_ext _ _ _).trans
          (St.confirm_ext _ _ hO (Or.inr (Or.inl he.1)) fun hN => ?_))
        obtain ⟨v, hv, hf, hm⟩ := hU hN
        refine started_of_lookup hv (Or.inr (Or.inl ⟨he.1, ?_, ?_⟩)) ?_
        · rw [← he.2]; simpa using hacc
        · rw [← he.2]; exact hf
        · ag_chain
          exact hm
      · exact St.onTask_ext _ _ _
  · repeat' split
    all_goals repeat ext_peel

theorem St.promptAnswer_ext (ev : PromptAnswer) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventPromptAnswer ∧ ev = e.promptAnswer) (hT : TasksFrom S st) :
    Ext (Allowed S e) st (st.promptAnswer ev) := by
  unfold St.promptAnswer
  dsimp only
  split
  · exact (St.takePending_ext _ _).trans (Ext.refl _)
  · split
    · exact St.takePending_ext _ _
    · rename_i u hu
      refine (St.takePending_ext _ _).trans ((St.onTask_ext _ _ _).trans ((St.observe_ext _ _ _).trans
        (St.answerOutcome_ext _ u ev _ (fun o ho => hO o (by simpa using ho)) he fun hN => ?_)))
      have hmem : u ∈ st.s.tasks := by
        have := List.mem_of_find?_eq_some hu
        rwa [St.tasks_takePending] at this
      have hfu : u.effect = ev.effect := by simpa using List.find?_some hu
      obtain ⟨v, hv, -, -, hf, -, hm⟩ := hT.lookup hmem hN
      refine ⟨v, hv, hf.trans hfu, ?_⟩
      ag_chain
      exact hm

theorem St.resultError_ext (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time) :
    Ext (Allowed S e) st (st.resultError u ev cls now) := by
  unfold St.resultError; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem resultClass_invoked {ev : PromptResult} (h : resultClass ev ≠ ResultClass.busy)
    (h' : resultClass ev ≠ ResultClass.noTurn) : ev.agentInvoked = true := by
  unfold resultClass at h h'
  cases hi : ev.agentInvoked
  · simp only [hi, Bool.not_false, Bool.true_and] at h h'
    split at h <;> simp_all
  · rfl

/-- The row of the result of `u`'s prompt: a result of a turn the agent ran confirms `u`, the task of
`S` whose open invocation the result is of (`hU`). -/
theorem St.resultOutcome_ext (u : Task) (ev : PromptResult) (newer : Bool) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventPromptResult ∧ ev = e.promptResult)
    (hU : (S.tasks.map (·.seq)).Nodup → ∃ v ∈ S.tasks, v.agent = ev.agent ∧ v.id = ev.task ∧
      v.inv.id ≠ 0 ∧ v.inv.launch = ev.launch ∧ v.inv.id ≤ ev.send ∧ ev.send ≤ v.inv.lastSend ∧
      (st.taskBySeq u.seq).map ag = some (ag v)) :
    Ext (Allowed S e) st (st.resultOutcome u ev newer) := by
  obtain ⟨he1, rfl⟩ := he
  have hs : e.promptResult.agentInvoked = true → (S.tasks.map (·.seq)).Nodup → ∀ w,
      st.taskBySeq u.seq = some w → ∃ v ∈ S.tasks, StartedBy e v ∧ v.agent = w.agent ∧ v.id = w.id := by
    intro hi hN
    obtain ⟨v, hv, h1, h2, h3, h4, h5, h6, hm⟩ := hU hN
    exact started_of_lookup hv (Or.inr (Or.inr ⟨he1, hi, h1, h2, h3, h4, h5, h6⟩)) hm
  unfold St.resultOutcome
  dsimp only
  split
  · rename_i hc
    refine (St.confirm_ext _ _ hO (Or.inr (Or.inr he1))
      (hs (resultClass_invoked (by rw [hc]; decide) (by rw [hc]; decide)))).trans ?_
    repeat' split
    all_goals repeat ext_peel
  · repeat' split
    all_goals repeat ext_peel
  · repeat' split
    all_goals repeat ext_peel
  · rename_i h1 h2 h3
    exact (St.confirm_ext _ _ hO (Or.inr (Or.inr he1)) (hs (resultClass_invoked h2 h3))).trans
      (St.resultError_ext _ _ _ _ _)

theorem St.promptResult_ext (ev : PromptResult) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventPromptResult ∧ ev = e.promptResult) (hT : TasksFrom S st) :
    Ext (Allowed S e) st (st.promptResult ev) := by
  unfold St.promptResult
  split
  · exact Ext.refl _
  · rename_i u hu
    dsimp only
    split
    · exact Ext.refl _
    · rename_i hstale
      have hmem : u ∈ st.s.tasks := List.mem_of_find?_eq_some hu
      have hp := List.find?_some hu
      simp only [Bool.and_eq_true, beq_iff_eq] at hp
      have hU : ∀ st' : St, (st'.taskBySeq u.seq).map ag = (st.taskBySeq u.seq).map ag →
          (S.tasks.map (·.seq)).Nodup → ∃ v ∈ S.tasks, v.agent = ev.agent ∧ v.id = ev.task ∧
          v.inv.id ≠ 0 ∧ v.inv.launch = ev.launch ∧ v.inv.id ≤ ev.send ∧ ev.send ≤ v.inv.lastSend ∧
          (st'.taskBySeq u.seq).map ag = some (ag v) := by
        intro st' hk hN
        obtain ⟨v, hv, ha, hi, -, hinv, hm⟩ := hT.lookup hmem hN
        refine ⟨v, hv, ha.trans hp.1, hi.trans hp.2, ?_, ?_, ?_, ?_, hk.trans hm⟩ <;> rw [hinv]
        · exact fun h => hstale (by unfold staleResult; simp [h])
        · exact Classical.byContradiction fun h => hstale (by unfold staleResult; simp [Ne.symm h])
        · exact Int64.not_lt.mp fun h => hstale (by unfold staleResult; simp [h])
        · exact Int64.not_lt.mp fun h => hstale (by unfold staleResult; simp [h])
      repeat' split
      all_goals repeat ext_peel
      all_goals first
        | owed_from hO
        | exact he
        | exact hU _ (by ag_chain)

theorem St.replayedStart_ext (ev : Turn) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventTurnStarted ∧ ev = e.turn) (hT : TasksFrom S st) :
    Ext (Allowed S e) st (st.replayedStart ev) := by
  unfold St.replayedStart
  dsimp only
  split
  · exact St.observe_ext _ _ _
  · split
    · exact St.observe_ext _ _ _
    · rename_i u hu
      split
      · exact St.observe_ext _ _ _
      · rename_i hok
        refine (St.observe_ext _ _ _).trans ((St.onTask_ext _ _ _).trans
          (St.confirm_ext _ _ (fun o ho => hO o (by simpa using ho)) (Or.inl he.1) fun hN => ?_))
        have hmem : u ∈ st.s.tasks := by
          have := List.mem_of_find?_eq_some hu
          rwa [St.tasks_observe] at this
        have hp := List.find?_some hu
        simp only [Bool.and_eq_true, beq_iff_eq] at hp
        have h0 : u.inv.id ≠ 0 := fun h => hok (by simp [h])
        have hl : u.inv.launch = ev.launch := Classical.byContradiction fun h => hok (by simp [h])
        obtain ⟨v, hv, ha, hi, -, hinv, hm⟩ := hT.lookup hmem hN
        refine started_of_lookup hv (Or.inl ⟨he.1, ?_, ?_, ?_, fun _ => ?_⟩) ?_
        · rw [ha, hp.1, he.2]
        · rw [hinv]; exact h0
        · rw [hinv, hl, he.2]
        · rw [hi, hp.2, he.2]
        · ag_chain
          exact hm

theorem St.taskWithdrawn_ext (w : Withdrawn) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventTaskWithdrawn ∧ w = e.withdrawn) : Ext (Allowed S e) st (st.taskWithdrawn w) := by
  unfold St.taskWithdrawn
  split
  · exact Ext.refl _
  · rename_i u hu
    have hp := List.find?_some hu
    simp only [Bool.and_eq_true, beq_iff_eq] at hp
    have hm : ∀ (st' : St), (∀ o ∈ st'.s.owed, o ∈ S.owed) → ∀ o ∈ st'.s.owed, o.kind = KindDeliver →
        o.carrier = deliverSubject u.agent u.id → MootAt S e [] ⟨o.kind, o.subject, o.episode, Core.TaskWithdrawn⟩ :=
      fun st' hO' o ho hk hc => Or.inl ⟨hk, he.1, rfl, Or.inl ⟨o, hO' o ho, hk, rfl, rfl, by rw [hc, hp.1, hp.2, he.2]⟩⟩
    dsimp only
    repeat' split
    all_goals repeat ext_peel
    all_goals exact hm _ (fun o ho => hO o (by simpa using ho))

theorem St.rendered_ext (ev : Rendered) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventRendered ∧ ev = e.rendered) (hT : TasksFrom S st) :
    Ext (Allowed S e) st (st.rendered ev) := by
  unfold St.rendered
  dsimp only
  split
  · exact St.takePending_ext _ _
  · split
    · exact St.takePending_ext _ _
    · rename_i u hu
      have hmem : u ∈ st.s.tasks := by
        have := List.mem_of_find?_eq_some hu
        rwa [St.tasks_takePending] at this
      have hfu : u.effect = ev.effect := by simpa using List.find?_some hu
      obtain ⟨v, hv, -, ha, hi, hf, -⟩ := hT.1 u hmem
      repeat' split
      all_goals repeat ext_peel
      all_goals first
        | owed_from hO
        | (rename_i hn
           intro o ho hk hc
           exact Or.inr (Or.inr (Or.inr ⟨hk, he.1, by rw [← he.2]; simpa using hn, rfl, v, hv,
             by rw [hf, hfu, he.2], Or.inl ⟨o, hO o (by simpa using ho), hk, rfl, rfl, by rw [hc, ha, hi]⟩⟩)))

theorem St.noticeOf_id {id : String} {n : Notice} (h : st.noticeOf id = some n) : n.id = id := by
  have := List.find?_some h
  simpa using this

theorem St.setOwed_ext (f : Owed → Owed) (hf : ∀ o, oKey (f o) = oKey o) :
    Ext (Allowed S e) st (st.setOwed (st.s.owed.map f)) :=
  Ext.of_keys rfl rfl
    (fun o ho => by
      simp only [St.setOwed_eq, List.mem_map] at ho
      obtain ⟨o', ho', rfl⟩ := ho
      exact ⟨o', ho', (hf o').symm⟩)
    (fun o ho => ⟨f o, by simp only [St.setOwed_eq]; exact List.mem_map.2 ⟨o, ho, rfl⟩, hf o⟩)

/-- A row's body: peel the chain's outermost call where it is one; else inline the `let`s, or split
the outermost `if` or `match`. Peeling comes first, so `split` never looks inside a call. -/
macro "ext_body" : tactic => `(tactic| repeat' (first | ext_peel | dsimp only | split))

/-- A fold's step: its body for every accumulator and element. -/
macro "ext_fold" : tactic => `(tactic| (intro _ _; ext_body))

theorem St.turnStarted_ext (ev : Turn) (hO : ∀ o ∈ st.s.owed, o ∈ S.owed)
    (he : e.kind = EventTurnStarted ∧ ev = e.turn) (hT : TasksFrom S st) :
    Ext (Allowed S e) st (st.turnStarted ev) := by
  unfold St.turnStarted
  split
  · exact Ext.refl _
  · dsimp only
    split
    · exact Ext.refl _
    · split
      · exact St.replayedStart_ext _ _ hO he hT
      · rename_i hrep
        split
        · exact Ext.refl _
        · split
          · exact St.observe_ext _ _ _
          · split
            · exact (St.observe_ext _ _ _).trans (St.onSession_ext _ _ _)
            · rename_i u hu
              split
              · refine (St.observe_ext _ _ _).trans ((St.onSession_ext _ _ _).trans ((St.onSession_ext _ _ _).trans
                  ((St.onTask_ext _ _ _).trans (St.confirm_ext _ _ (fun o ho => hO o (by simpa using ho))
                  (Or.inl he.1) fun hN => ?_))))
                have hmem : u ∈ st.s.tasks := by
                  have := List.mem_of_find?_eq_some hu
                  simpa only [St.tasks_onSession, St.tasks_observe] using this
                have hp := List.find?_some hu
                simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hp
                obtain ⟨v, hv, ha, hi, -, hinv, hm⟩ := hT.lookup hmem hN
                refine started_of_lookup hv (Or.inl ⟨he.1, ?_, ?_, ?_, fun h => ?_⟩) ?_
                · rw [ha, hp.1.1.1, he.2]
                · rw [hinv]; exact hp.1.2
                · rw [hinv, hp.2, he.2]
                · rw [← he.2] at h; exact absurd h hrep
                · ag_chain
                  exact hm
              · exact (St.observe_ext _ _ _).trans ((St.onSession_ext _ _ _).trans
                  ((St.onSession_ext _ _ _).trans (St.onTask_ext _ _ _)))

theorem find?_insertBy_of_none {α : Type} (lt : α → α → Bool) (x : α) (p : α → Bool) (hx : p x = true) :
    ∀ xs : List α, xs.find? p = none → (insertBy lt x xs).find? p = some x
  | [], _ => by simp [insertBy, hx]
  | y :: ys, h => by
    have hy : p y = false := by
      cases hp : p y
      · rfl
      · rw [List.find?_cons_of_pos hp] at h; exact absurd h (by simp)
    rw [List.find?_cons_of_neg (by simp [hy])] at h
    unfold insertBy
    split
    · rw [List.find?_cons_of_neg (by simp [hy])]
      exact find?_insertBy_of_none lt x p hx ys h
    · simp [hx]

theorem St.facts_ext (ev : AgentFacts) (hR : RowCtx S st)
    (he : e.kind = EventFacts ∧ ev = e.facts) : Ext (Allowed S e) st (st.facts ev) := by
  obtain ⟨hk, rfl⟩ := he
  obtain ⟨hO, -, hs, hT⟩ := hR
  unfold St.facts; dsimp only
  split
  · rename_i hc
    simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hc
    obtain ⟨⟨hknown, hwas⟩, hb⟩ := hc
    have hS : (S.sessOf e.facts.agent).known = true ∧ (S.sessOf e.facts.agent).facts.blocked = "" := by
      have hkey := hs e.facts.agent
      unfold State.sessOf
      cases hx : st.s.sessions.find? (·.agent == e.facts.agent) with
      | none =>
        exfalso
        have hnone : st.session e.facts.agent = none := hx
        have hens : (st.ensureSession e.facts.agent).sess e.facts.agent =
            { (default : Session) with agent := e.facts.agent, activity := ActivityUnknown } := by
          unfold St.ensureSession
          simp only [hnone, Option.isSome_none, Bool.false_eq_true, ↓reduceIte, St.sess_eq, State.sessOf,
            St.setSessions_eq]
          rw [find?_insertBy_of_none _ _ _ (by simp) _ hx]
          rfl
        rw [hens] at hknown
        exact Bool.noConfusion hknown
      | some x =>
        rw [hx] at hkey
        cases hy : S.sessions.find? (·.agent == e.facts.agent) with
        | none => rw [hy] at hkey; exact absurd hkey (by simp)
        | some y =>
          rw [hy] at hkey
          simp only [Option.map_some, Option.some.injEq, toldKey, Prod.mk.injEq] at hkey
          have hsome : st.session e.facts.agent = some x := hx
          have hens : (st.ensureSession e.facts.agent).sess e.facts.agent = x := by
            unfold St.ensureSession
            simp only [hsome, Option.isSome_some, ↓reduceIte, St.sess_eq, State.sessOf, hx, Option.getD_some]
          rw [hens] at hknown hwas
          simp only [Option.getD_some]
          exact ⟨hkey.1 ▸ hknown, hkey.2 ▸ hwas⟩
    refine (St.ensureSession_ext _ _).trans ((St.onSession_ext _ _ _).trans (St.mootAgent_ext _ _ _ ?_))
    intro o ho hk' v hv hva
    have htasks : ((st.ensureSession e.facts.agent).onSession e.facts.agent fun x =>
        { x with facts := e.facts.facts, known := true }).s.tasks = st.s.tasks := by
      unfold St.ensureSession; split <;> rfl
    have hv' : (((st.ensureSession e.facts.agent).onSession e.facts.agent fun x =>
        { x with facts := e.facts.facts, known := true }).s.tasks).find?
          (fun u => deliverSubject u.agent u.id == o.carrier) = some v := hv
    have hvm : v ∈ st.s.tasks := by rw [← htasks]; exact List.mem_of_find?_eq_some hv'
    have hvp : deliverSubject v.agent v.id = o.carrier := by simpa using List.find?_some hv'
    obtain ⟨w, hw, -, wa, wi, -, -⟩ := hT.1 v hvm
    have hoS : o ∈ S.owed := by rw [← hO]; simpa using ho
    exact Or.inr (Or.inr (Or.inl ⟨hk', hk, hb, rfl, hS.1, hS.2, w, hw, wa.trans hva,
      Or.inl ⟨o, hoS, hk', rfl, rfl, by rw [← hvp, wa, wi]⟩⟩))
  · ext_body
    all_goals ext_fold

theorem St.noticeWithdrawn_ext (w : Withdrawn) (hR : RowCtx S st)
    (he : e.kind = EventNoticeWithdrawn ∧ w = e.withdrawn) : Ext (Allowed S e) st (st.noticeWithdrawn w) := by
  obtain ⟨hk, rfl⟩ := he
  obtain ⟨hO, hN, -, -⟩ := hR
  unfold St.noticeWithdrawn
  split
  · exact Ext.refl _
  · rename_i n hn
    have hnm : n ∈ S.notices := by
      have := List.mem_of_find?_eq_some hn
      rwa [hN] at this
    ext_body
    all_goals
      intro o ho hp
      simp only [noticeWait, Bool.and_eq_true, beq_iff_eq] at hp
      refine ⟨by show ("moot" : String) ≠ "open"; decide, allowed_moot _ rfl ?_, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
      exact Or.inr (Or.inl ⟨hp.1, hk, rfl, o, by rw [← hO]; simpa using ho, hp.1, rfl, rfl, n, hnm,
        St.noticeOf_id _ hn, hp.2⟩)

theorem St.noticeShown_ext (ev : NoticeShown) (hR : RowCtx S st)
    (he : e.kind = EventNoticeShown ∧ ev = e.noticeShown) : Ext (Allowed S e) st (st.noticeShown ev) := by
  obtain ⟨hk, rfl⟩ := he
  obtain ⟨hO, hNo, -, -⟩ := hR
  unfold St.noticeShown
  split
  · exact Ext.refl _
  · rename_i n hn
    have hnS : S.notices.find? (·.id == e.noticeShown.notice) = some n := by rw [← hNo]; exact hn
    dsimp only
    split
    · exact Ext.refl _
    · refine Ext.trans (St.unneed_ext st n) ?_
      let t := st.unneed n
      have hto : t.s.owed = S.owed := by rw [← hO]; exact St.unneed_owed st n
      cases how : t.owedOf KindNotice (Core.deliveryNoticeSubject n.to n.id) with
      | none =>
        simp only [show st.unneed n = t from rfl]
        have hnone : ∀ o ∈ S.owed, o.kind = KindNotice → o.subject ≠ Core.deliveryNoticeSubject n.to n.id := by
          intro o ho hko hso
          have hfind : t.s.owed.find? (noticeWait n) = none := how
          rw [List.find?_eq_none] at hfind
          exact hfind o (by rw [hto]; exact ho) (by simp [noticeWait, hko, hso])
        refine (Ext.emit t _ (by simp [noticeCarriedEffect, effect, EffectNoticeCarried, EffectOpen]) (allowed_carried _ rfl
          ⟨hk, St.noticeOf_id _ hn, rfl, rfl, n, hnS, Or.inr ⟨hnone, rfl, rfl⟩⟩)).trans
          (St.removeNotice_ext _ _)
      | some owed =>
        have hfind : t.s.owed.find? (noticeWait n) = some owed := by
          exact how
        have hp := List.find?_some hfind
        simp only [noticeWait, Bool.and_eq_true, beq_iff_eq] at hp
        have hkind : owed.kind = KindNotice := hp.1
        have hmem : owed ∈ S.owed := by rw [← hto]; exact List.mem_of_find?_eq_some hfind
        simp only [show st.unneed n = t from rfl]
        refine Ext.trans ?_ (St.removeNotice_ext _ _)
        let x := noticeCarriedEffect ⟨n.id, e.noticeShown.agent, e.noticeShown.launch, owed.subject, owed.episode⟩
        refine ⟨[{ x with id := t.s.lastEffect + 1 }], rfl, ?_, ?_, ?_, ?_⟩
        · intro y hy
          simp only [List.mem_singleton] at hy
          subst y
          exact allowed_carried _ rfl ⟨hk, St.noticeOf_id _ hn, rfl, rfl, n, hnS,
            Or.inl ⟨owed, hmem, hkind, hp.2, rfl, rfl⟩⟩
        · simp [opens, x, noticeCarriedEffect, effect, EffectNoticeCarried, EffectOpen, Consecutive,
            St.emit_eq, St.setOwed_eq]
        · intro o ho
          have ho' : o ∈ removeFirst (noticeWait n) t.s.owed := by
            simpa only [St.emit_eq, St.setOwed_eq] using ho
          exact Or.inl ⟨o, mem_removeFirst_subset _ _ _ ho', rfl⟩
        · intro o ho
          rcases mem_removeFirst_or_find (noticeWait n) t.s.owed o ho with ho' | hf
          · exact Or.inl ⟨o, by simpa only [St.emit_eq, St.setOwed_eq] using ho', rfl⟩
          · have : o = owed := Option.some.inj (hf.symm.trans hfind)
            subst o
            exact Or.inr ⟨_, List.mem_singleton_self _, Or.inr (Or.inr ⟨rfl, hkind, rfl, rfl⟩)⟩

theorem St.taskReady_ext (ev : TaskReady) : Ext (Allowed S e) st (st.taskReady ev) := by
  unfold St.taskReady
  split
  · exact Ext.refl _
  · ext_body
    all_goals first
      | (intro o; split <;> rfl)
      | (ext_fold; all_goals (intro o; split <;> rfl))

theorem St.downNotices_ext (agent : String) (launch : Int64) :
    Ext (Allowed S e) st (st.downNotices agent launch) := by
  unfold St.downNotices; ext_body
  all_goals ext_fold

theorem St.down_ext (ev : Down) : Ext (Allowed S e) st (st.down ev) := by
  unfold St.down; ext_body
  all_goals ext_fold

theorem St.expireOne_ext (d : Due) : Ext (Allowed S e) st (st.expireOne d) := by
  unfold St.expireOne; ext_body

theorem St.expire_ext : Ext (Allowed S e) st st.expire := by
  unfold St.expire; ext_body
  all_goals ext_fold

theorem St.ask_ext (b : String) : Ext (Allowed S e) st (st.ask b).1 := by
  unfold St.ask; ext_body

theorem St.relaunchRecord_ext (b : String) : Ext (Allowed S e) st (st.relaunchRecord b).1 := by
  unfold St.relaunchRecord; ext_body

theorem St.send_ext (b : String) : Ext (Allowed S e) st (st.send b).1 := by
  unfold St.send; ext_body

theorem St.voidPublishing_ext (i : Nat) (n : Notice) : Ext (Allowed S e) st (st.voidPublishing i n).1 := by
  unfold St.voidPublishing; ext_body

theorem St.noticeRoute_ext (i : Nat) (n : Notice) : Ext (Allowed S e) st (st.noticeRoute i n).1 := by
  unfold St.noticeRoute; ext_body

theorem St.noticeVoid_ext (i : Nat) : Ext (Allowed S e) st (st.noticeVoid i).1 := by
  unfold St.noticeVoid; ext_body

theorem St.noticeSend_ext (i : Nat) : Ext (Allowed S e) st (st.noticeSend i).1 := by
  unfold St.noticeSend; ext_body

theorem St.dispatchNotice_ext (i : Nat) : Ext (Allowed S e) st (st.dispatchNotice i).1 := by
  unfold St.dispatchNotice; ext_body

theorem St.roundSessions_ext (ch : Bool) : Ext (Allowed S e) st (st.roundSessions ch).1 := by
  unfold St.roundSessions; ext_body
  all_goals ext_fold

theorem St.roundNotices_ext (ch : Bool) : Ext (Allowed S e) st (st.roundNotices ch).1 := by
  unfold St.roundNotices; ext_body
  all_goals ext_fold

theorem St.round_ext : Ext (Allowed S e) st st.round.1 := by
  unfold St.round; ext_body

end

theorem dispatchN_ext {S : State} {e : Event} : ∀ (n : Nat) (st : St), Ext (Allowed S e) st (dispatchN n st)
  | 0, _ => Ext.refl _
  | n + 1, st => by
    unfold dispatchN; dsimp only; split
    · exact (St.round_ext st).trans (dispatchN_ext n _)
    · exact St.round_ext st

section
variable {S : State} {e : Event} (st : St)

theorem St.dispatch_ext : Ext (Allowed S e) st st.dispatch := dispatchN_ext _ _

theorem St.tellWork_ext : Ext (Allowed S e) st st.tellWork := by
  unfold St.tellWork; ext_body
  all_goals ext_fold

theorem St.updateAlarm_ext : Ext (Allowed S e) st st.updateAlarm := by
  unfold St.updateAlarm; ext_body

theorem Ext.ite {P : Effect → Prop} {st a b : St} {c : Prop} [Decidable c] (ha : c → Ext P st a)
    (hb : ¬ c → Ext P st b) : Ext P st (if c then a else b) := by
  split
  · rename_i h; exact ha h
  · rename_i h; exact hb h

/-- Every row of `apply`, with the event's kind its branch tested. -/
theorem St.apply_ext (hR : RowCtx S st) : Ext (Allowed S e) st (st.apply e) := by
  have hO : ∀ o ∈ st.s.owed, o ∈ S.owed := fun o ho => hR.1 ▸ ho
  have hT := hR.2.2.2
  unfold St.apply
  repeat' with_reducible refine Ext.ite (fun hc => ?_) (fun _ => ?_)
  all_goals first
    | exact Ext.refl _
    | (have hk := beq_iff_eq.mp hc
       try dsimp only
       first
        | exact St.taskReady_ext _ _
        | exact St.taskWithdrawn_ext _ _ hO ⟨hk, rfl⟩
        | exact St.addNotice_ext _ _ _ _ _ _ (Or.inl ⟨hk, rfl, rfl, rfl⟩)
        | exact St.noticeWithdrawn_ext _ _ hR ⟨hk, rfl⟩
        | exact St.compactAsked_ext _ _
        | exact St.begin_ext _ _
        | exact St.workPoint_ext _ _
        | exact St.connected_ext _ _
        | exact St.turnStarted_ext _ _ hO ⟨hk, rfl⟩ hT
        | exact St.turnEnded_ext _ _
        | exact St.stepSeen_ext _ _
        | exact St.activityReported_ext _ _
        | exact St.promptResult_ext _ _ hO ⟨hk, rfl⟩ hT
        | exact St.lateRefusal_ext _ _
        | exact St.turnOutcome_ext _ _
        | exact St.noticeShown_ext _ _ hR ⟨hk, rfl⟩
        | exact St.rendered_ext _ _ hO ⟨hk, rfl⟩ hT
        | exact St.prepared_ext _ _ hk
        | exact St.promptAnswer_ext _ _ hO ⟨hk, rfl⟩ hT
        | exact St.agentState_ext _ _
        | exact St.published_ext _ _
        | exact St.compactEnded_ext _ _ _
        | exact St.up_ext _ _
        | exact St.down_ext _ _
        | exact St.facts_ext _ _ hR ⟨hk, rfl⟩
        | exact St.restart_ext _)

end

/-- Where the row of the step from `s` at `e` starts: after the expiry, which may owe started tasks
again. -/
def rowStart (l : Limits) (s : State) (e : Event) : St := St.expire ⟨l, { s with now := max s.now e.at }, []⟩

/-- The step that applies `e` to `s` appends only effects allowed at `e`, given what its row started
from, and keeps or ends each obligation `s` held; the expiry's effects come first. -/
theorem step_ext (l : Limits) (s : State) (e : Event) :
    ∃ st' : St, step l s e = (st'.s, st'.effects) ∧
      Ext (Allowed (rowStart l s e).s e) ⟨l, { s with now := max s.now e.at }, []⟩ st' ∧
      ∃ new, st'.effects = (rowStart l s e).effects ++ new := by
  have hrow : Ext (Allowed (rowStart l s e).s e) (rowStart l s e) _ :=
    (St.apply_ext _ (rowCtx_self (rowStart l s e))).trans ((St.dispatch_ext _).trans
      ((St.tellWork_ext _).trans (St.updateAlarm_ext _)))
  exact ⟨_, rfl, (St.expire_ext _).trans hrow, hrow.1⟩

/-- The effects of one step: each allowed at the event, given what its row started from; the Opens
of the next episodes; and each obligation the state held kept, by its key, or ended by one of them. -/
theorem step_new (l : Limits) (s : State) (e : Event) :
    (∀ x ∈ (step l s e).2, Allowed (rowStart l s e).s e x) ∧
    Consecutive s.lastEpisode ((opens (step l s e).2).map (·.«open».episode)) (step l s e).1.lastEpisode ∧
    ∀ o ∈ s.owed, (∃ o' ∈ (step l s e).1.owed, oKey o' = oKey o) ∨ ∃ x ∈ (step l s e).2, Ends x o := by
  obtain ⟨st', hstep, ⟨new, heff, hall, hcons, -, hkept⟩, -⟩ := step_ext l s e
  have hnew : st'.effects = new := by simpa using heff
  rw [hstep]
  exact ⟨fun x hx => hall x (hnew ▸ hx), hnew ▸ hcons, fun o ho => by
    rcases hkept o ho with h | ⟨x, hx, h⟩
    · exact Or.inl h
    · exact Or.inr ⟨x, hnew ▸ hx, h⟩⟩

theorem step_effects_from_row (l : Limits) (s : State) (e : Event) :
    ∃ new, (step l s e).2 = (rowStart l s e).effects ++ new := by
  obtain ⟨st', hstep, -, h⟩ := step_ext l s e
  rw [hstep]; exact h

theorem sessOf_told {S S' : State} {a : String}
    (h : (S'.sessions.find? (·.agent == a)).map toldKey = (S.sessions.find? (·.agent == a)).map toldKey) :
    (S'.sessOf a).known = (S.sessOf a).known ∧ (S'.sessOf a).facts = (S.sessOf a).facts := by
  unfold State.sessOf
  cases h1 : S'.sessions.find? (·.agent == a) <;> cases h2 : S.sessions.find? (·.agent == a) <;>
    rw [h1, h2] at h <;> simp_all [toldKey]

theorem startedBy_of_same {e : Event} {u v : Task} (ha : v.agent = u.agent) (hi : v.id = u.id)
    (hf : v.effect = u.effect) (hinv : v.inv = u.inv) (h : StartedBy e u) : StartedBy e v := by
  unfold StartedBy at h ⊢
  rw [ha, hi, hf, hinv]; exact h

section Lift
variable {l : Limits} {s : State} {e : Event} {fx : List Effect}

/-- A deliver obligation the row started with, carried by `u`'s subject: one `s` held, or one the
expiry opened, which `fx` (the step's effects) opens. -/
theorem deliverHeld_lift (hfx : ∃ new, fx = (rowStart l s e).effects ++ new) {subj : String} {ep : Int64}
    {u : Task} (hu : u ∈ (rowStart l s e).s.tasks) (h : DeliverHeld (rowStart l s e).s [] subj ep (deliverSubject u.agent u.id)) :
    ∃ v ∈ s.tasks, v.agent = u.agent ∧ v.id = u.id ∧ v.effect = u.effect ∧ v.inv = u.inv ∧
      DeliverHeld s fx subj ep (deliverSubject v.agent v.id) := by
  obtain ⟨⟨-, -, hgrow⟩, -, -, ht, -⟩ := rowKeep_expire l s e
  obtain ⟨v, hv, -, ha, hi, hf, hinv⟩ := ht u hu
  refine ⟨v, hv, ha, hi, hf, hinv, ?_⟩
  rcases h with ⟨o, ho, h1, h2, h3, h4⟩ | ⟨y, hy, -⟩
  · rcases hgrow o ho with hos | ⟨-, hc, y, hy, hy1, hy2, hy3⟩
    · exact Or.inl ⟨o, hos, h1, h2, h3, by rw [ha, hi]; exact h4⟩
    · obtain ⟨new, rfl⟩ := hfx
      refine Or.inr ⟨y, by rw [opens_append]; exact List.mem_append_left _ hy, hy1, hy2.trans h2,
        hy3.trans h3, ?_⟩
      rw [ha, hi, ← h4, hc, h2]
  · simp [opens] at hy

theorem notice_owed_lift {o : Owed} (ho : o ∈ (rowStart l s e).s.owed) (hk : o.kind = KindNotice) :
    o ∈ s.owed := by
  obtain ⟨⟨-, -, hgrow⟩, -, -, -, -⟩ := rowKeep_expire l s e
  rcases hgrow o ho with h | ⟨hk', -⟩
  · exact h
  · rw [hk] at hk'; exact absurd hk' (by decide)

theorem closeAt_lift (hfx : ∃ new, fx = (rowStart l s e).effects ++ new) {c : Core.Close}
    (h : CloseAt (rowStart l s e).s e [] c) : CloseAt s e fx c := by
  obtain ⟨-, hn, -, -, -⟩ := rowKeep_expire l s e
  rcases h with ⟨hk, ho, u, hu, hsb, hd⟩ | ⟨hk, ho, hev, o, hoS, h1, h2, h3, n, hn', hid, hr, hsub⟩
  · obtain ⟨v, hv, ha, hi, hf, hinv, hd'⟩ := deliverHeld_lift hfx hu hd
    exact Or.inl ⟨hk, ho, v, hv, startedBy_of_same ha hi hf hinv hsb, hd'⟩
  · exact Or.inr ⟨hk, ho, hev, o, notice_owed_lift hoS h1, h1, h2, h3, n, hn ▸ hn', hid, hr, hsub⟩

theorem mootAt_lift (hfx : ∃ new, fx = (rowStart l s e).effects ++ new) {m : Core.Moot}
    (h : MootAt (rowStart l s e).s e [] m) : MootAt s e fx m := by
  obtain ⟨-, hn, hs, ht, -⟩ := rowKeep_expire l s e
  rcases h with ⟨hk, hev, hb, hd⟩ | ⟨hk, hev, hb, o, hoS, h1, h2, h3, n, hn', hid, hsub⟩ |
    ⟨hk, hev, hbl, hb, hkn, hun, u, hu, hua, hd⟩ | ⟨hk, hev, hno, hb, u, hu, huf, hd⟩
  · refine Or.inl ⟨hk, hev, hb, ?_⟩
    rcases hd with ⟨o, ho, h1, h2, h3, h4⟩ | ⟨y, hy, -⟩
    · obtain ⟨⟨-, -, hgrow⟩, -⟩ := rowKeep_expire l s e
      rcases hgrow o ho with hos | ⟨-, hc, y, hy, hy1, hy2, hy3⟩
      · exact Or.inl ⟨o, hos, h1, h2, h3, h4⟩
      · obtain ⟨new, rfl⟩ := hfx
        exact Or.inr ⟨y, by rw [opens_append]; exact List.mem_append_left _ hy, hy1, hy2.trans h2,
          hy3.trans h3, by rw [← h4, hc, h2]⟩
    · simp [opens] at hy
  · exact Or.inr (Or.inl ⟨hk, hev, hb, o, notice_owed_lift hoS h1, h1, h2, h3, n, hn ▸ hn', hid, hsub⟩)
  · obtain ⟨v, hv, ha, -, -, -, hd'⟩ := deliverHeld_lift hfx hu hd
    have ht' := sessOf_told (hs e.facts.agent)
    exact Or.inr (Or.inr (Or.inl ⟨hk, hev, hbl, hb, ht'.1 ▸ hkn, ht'.2 ▸ hun, v, hv, ha.trans hua, hd'⟩))
  · obtain ⟨v, hv, -, -, hf, -, hd'⟩ := deliverHeld_lift hfx hu hd
    exact Or.inr (Or.inr (Or.inr ⟨hk, hev, hno, hb, v, hv, hf.trans huf, hd'⟩))

theorem carriedNames_lift {n : Notice} {x : NoticeCarried}
    (h : CarriedNames (rowStart l s e).s n x) : CarriedNames s n x := by
  obtain ⟨⟨-, hkeep, -⟩, -⟩ := rowKeep_expire l s e
  rcases h with ⟨o, ho, h1, h2, h3, h4⟩ | ⟨hall, h2, h3⟩
  · exact Or.inl ⟨o, notice_owed_lift ho h1, h1, h2, h3, h4⟩
  · exact Or.inr ⟨fun o ho hk => hall o (hkeep o ho) hk, h2, h3⟩

end Lift

theorem delivery_opens_shaped : OpensShaped step := by
  intro l s e _
  obtain ⟨st', hstep, ⟨new, heff, hall, hcons, -, -⟩, -⟩ := step_ext l s e
  have hnew : st'.effects = new := by simpa using heff
  rw [hstep]
  refine ⟨fun x hx hk => (hall x (hnew ▸ hx)).1 hk, ?_⟩
  show Consecutive s.lastEpisode ((opens st'.effects).map (·.«open».episode)) st'.s.lastEpisode
  rw [hnew]
  exact hcons

/-- `delivery_close_at_outcome`'s first clause: where `s`'s task numbers are distinct, every Close of
the step ends an obligation, held in `s` or opened by the step, that a task whose turn the event
starts carries. -/
theorem delivery_closes_only_at_outcome (l : Limits) (s : State) (e : Event)
    (hN : (s.tasks.map (·.seq)).Nodup) :
    ∀ x ∈ (step l s e).2, x.kind = EffectClose → CloseAt s e (step l s e).2 x.close := by
  intro x hx hk
  obtain ⟨-, -, -, -, hd⟩ := rowKeep_expire l s e
  exact closeAt_lift (step_effects_from_row l s e) ((((step_new l s e).1 x hx).2.1 hk).2 (hd hN))

/-- `delivery_moot_at_withdrawing`'s first clause: every Moot of the step ends an obligation, held in
`s` or opened by the step, at the withdrawing event of the work it stands for. -/
theorem delivery_moots_only_at_withdrawal (l : Limits) (s : State) (e : Event) :
    ∀ x ∈ (step l s e).2, x.kind = EffectMoot → MootAt s e (step l s e).2 x.moot :=
  fun x hx hk => mootAt_lift (step_effects_from_row l s e) (((step_new l s e).1 x hx).2.2.1 hk)

/-- Every `notice_carried` of the step reports the event's show and names the obligation of the
notice `s` held under that id. -/
theorem step_carried (l : Limits) (s : State) (e : Event) :
    ∀ x ∈ (step l s e).2, x.kind = EffectNoticeCarried →
      e.kind = EventNoticeShown ∧ x.noticeCarried.notice = e.noticeShown.notice ∧
      x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch ∧
      ∃ n, s.notices.find? (·.id == e.noticeShown.notice) = some n ∧ CarriedNames s n x.noticeCarried := by
  intro x hx hk
  obtain ⟨-, hn, -, -, -⟩ := rowKeep_expire l s e
  obtain ⟨h1, h2, h3, h4, n, hfind, hc⟩ := ((step_new l s e).1 x hx).2.2.2.1 hk
  exact ⟨h1, h2, h3, h4, n, by rw [← hfind, hn]; rfl, carriedNames_lift hc⟩

theorem delivery_carried_only_at_show : CarriedOnlyAtShow step := by
  intro l s e _ x hx hk
  obtain ⟨h1, h2, h3, h4, n, hn, hc⟩ := step_carried l s e x hx hk
  exact ⟨h1, h2, h3, h4, n, List.mem_of_find?_eq_some hn, by simpa using List.find?_some hn, hc⟩

theorem delivery_work_point_keeps : WorkPointKeeps step := by
  intro l s e _ hk
  have hnc : ∀ x ∈ (step l s e).2, x.kind ≠ EffectClose ∧ x.kind ≠ EffectMoot := by
    intro x hx
    have ha := (step_new l s e).1 x hx
    refine ⟨fun hc => ?_, fun hm => ?_⟩
    · obtain ⟨-, -, h | h | h⟩ := (ha.2.1 hc).1 <;> rw [hk] at h <;> exact absurd h (by decide)
    · rcases ha.2.2.1 hm with ⟨-, h, -⟩ | ⟨-, h, -⟩ | ⟨-, h, -⟩ | ⟨-, h, -⟩ <;> rw [hk] at h <;>
        exact absurd h (by decide)
  refine ⟨hnc, fun o ho => ?_⟩
  rcases (step_new l s e).2.2 o ho with ⟨o', ho', hkey⟩ | ⟨x, hx, h | h | h⟩
  · simp only [oKey, Prod.mk.injEq] at hkey
    exact ⟨o', ho', hkey.1, hkey.2.1, hkey.2.2⟩
  · exact absurd h.1 (hnc x hx).1
  · exact absurd h.1 (hnc x hx).2
  · have hc := ((step_new l s e).1 x hx).2.2.2.1 h.1
    rw [hk] at hc
    exact absurd hc.1 (by decide)

/-- info: 'Delivery.delivery_opens_shaped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_opens_shaped
/-- info: 'Delivery.delivery_closes_only_at_outcome' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_closes_only_at_outcome
/-- info: 'Delivery.delivery_moots_only_at_withdrawal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_moots_only_at_withdrawal
/-- info: 'Delivery.delivery_carried_only_at_show' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_carried_only_at_show
/-- info: 'Delivery.delivery_work_point_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_work_point_keeps

end Delivery
